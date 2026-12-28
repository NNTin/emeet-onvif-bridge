package frigate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Token renewal.
const (
	// maxRefreshMargin renews a token at most this long before it expires;
	// a token with a short lifetime is renewed after four fifths of it.
	maxRefreshMargin = time.Minute
	// defaultLifetime is assumed when the endpoint sends no expires_in.
	defaultLifetime = 5 * time.Minute
	// minBackoff and maxBackoff bound the wait after a failed fetch.
	minBackoff = time.Second
	maxBackoff = time.Minute
)

// grant adds the client's credentials to a client-credentials token request.
type grant interface {
	form() (url.Values, error)
	// hint suggests the likely cause of a refused request (HTTP 400).
	hint() string
}

// tokenSource gets JWTs with the OAuth2 client-credentials grant and keeps
// the current one in memory. The grant authenticates the client: a signed
// JWT (assertionGrant, private_key_jwt) or authentik's service-account
// username and app password (passwordGrant).
//
// A token is renewed before it expires (refreshAt). While a renewal fails,
// the current token is used until it expires, and fetches are spaced out
// with exponential backoff; without a valid token, requests fail, so the
// privacy follower sees Frigate as unreadable.
type tokenSource struct {
	url, clientID string
	scope         string // empty: no scope parameter
	grant         grant
	hc            *http.Client
	now           func() time.Time

	mu        sync.Mutex
	token     string
	expires   time.Time
	refreshAt time.Time
	nextTry   time.Time // no fetch before this after a failure
	backoff   time.Duration
	lastErr   error
	// unproven is set when renew fetched a token and cleared once Frigate
	// accepts one: a refusal of an unproven token means fresh tokens are
	// refused too (the provider does not grant Frigate to the client), so
	// further renewals back off (refusedBackoff, reset only by an
	// accepted token) instead of fetching a token every poll.
	unproven       bool
	refusedBackoff time.Duration
}

func newTokenSource(tokenURL, clientID, scope string, g grant, hc *http.Client, now func() time.Time) *tokenSource {
	return &tokenSource{url: tokenURL, clientID: clientID, scope: scope, grant: g, hc: hc, now: now}
}

func (s *tokenSource) apply(ctx context.Context, req *http.Request) error {
	token, err := s.get(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// renew drops the current token after Frigate refused it, and reports
// whether a new one could be fetched.
func (s *tokenSource) renew(ctx context.Context) bool {
	s.mu.Lock()
	s.token, s.expires, s.refreshAt = "", time.Time{}, time.Time{}
	if s.unproven {
		// A token fetched for this was refused as well: back off.
		if s.refusedBackoff == 0 {
			s.refusedBackoff = minBackoff
		} else {
			s.refusedBackoff = min(2*s.refusedBackoff, maxBackoff)
		}
		s.nextTry = s.now().Add(s.refusedBackoff)
		s.lastErr = fmt.Errorf("%w: frigate refuses new tokens too", ErrAuth)
		s.mu.Unlock()
		return false
	}
	// A token that worked before and is refused now (revoked, the
	// provider restarted) is worth one fetch at once.
	s.nextTry = time.Time{}
	s.unproven = true
	s.mu.Unlock()
	_, err := s.get(ctx)
	return err == nil
}

// accepted is called when Frigate accepted the credentials.
func (s *tokenSource) accepted() {
	s.mu.Lock()
	s.unproven, s.refusedBackoff = false, 0
	s.mu.Unlock()
}

// get returns a valid token, fetching a new one when it is due.
func (s *tokenSource) get(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	valid := s.token != "" && now.Before(s.expires)
	if valid && now.Before(s.refreshAt) {
		return s.token, nil
	}
	if now.Before(s.nextTry) {
		if valid {
			return s.token, nil
		}
		return "", s.lastErr
	}
	token, lifetime, err := s.fetch(ctx)
	if err != nil {
		if s.backoff == 0 {
			s.backoff = minBackoff
		} else {
			s.backoff = min(2*s.backoff, maxBackoff)
		}
		s.nextTry = now.Add(s.backoff)
		s.lastErr = err
		if valid {
			// Keep using the current token until it expires.
			return s.token, nil
		}
		return "", err
	}
	margin := min(maxRefreshMargin, lifetime/5)
	s.token, s.expires, s.refreshAt = token, now.Add(lifetime), now.Add(lifetime-margin)
	s.backoff, s.nextTry, s.lastErr = 0, time.Time{}, nil
	return s.token, nil
}

// fetch asks the token endpoint for a new token. Errors never contain a
// password, key, assertion or token.
func (s *tokenSource) fetch(ctx context.Context) (string, time.Duration, error) {
	form, err := s.grant.form()
	if err != nil {
		return "", 0, err
	}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", s.clientID)
	if s.scope != "" {
		form.Set("scope", s.scope)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := s.hc.Do(req)
	if err != nil {
		// The URL holds no secret; the form is in the body.
		return "", 0, fmt.Errorf("token endpoint: %w", err)
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken string          `json:"access_token"`
		TokenType   string          `json:"token_type"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
		Error       string          `json:"error"`
		Description string          `json:"error_description"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body)
	if resp.StatusCode != http.StatusOK {
		e := fmt.Errorf("token endpoint: HTTP %d", resp.StatusCode)
		if body.Error != "" {
			// OAuth2 error codes and descriptions are not secret.
			e = fmt.Errorf("token endpoint: HTTP %d: %s %s", resp.StatusCode, body.Error, body.Description)
		}
		if resp.StatusCode == http.StatusBadRequest {
			e = fmt.Errorf("%v (%s)", e, s.grant.hint())
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
			e = fmt.Errorf("%w: %v", ErrAuth, e)
		}
		return "", 0, e
	}
	if decodeErr != nil {
		return "", 0, fmt.Errorf("token endpoint: %w", decodeErr)
	}
	if body.AccessToken == "" {
		return "", 0, errors.New("token endpoint: no access_token in the answer")
	}
	if t := strings.ToLower(body.TokenType); t != "" && t != "bearer" {
		return "", 0, fmt.Errorf("token endpoint: token type %q, want Bearer", body.TokenType)
	}
	lifetime := defaultLifetime
	if len(body.ExpiresIn) > 0 {
		var secs float64
		// expires_in is a number; some servers send it as a string.
		if json.Unmarshal(body.ExpiresIn, &secs) != nil {
			var str string
			if json.Unmarshal(body.ExpiresIn, &str) == nil {
				fmt.Sscan(str, &secs)
			}
		}
		if secs > 0 {
			lifetime = time.Duration(secs * float64(time.Second))
		}
	}
	return body.AccessToken, lifetime, nil
}
