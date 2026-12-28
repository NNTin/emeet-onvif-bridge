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

// tokenSource gets JWTs with the OAuth2 client-credentials grant, as
// authentik offers it for service accounts (client_id, username and an app
// password as the password), and keeps the current one in memory.
//
// A token is renewed before it expires (refreshAt). While a renewal fails,
// the current token is used until it expires, and fetches are spaced out
// with exponential backoff; without a valid token, requests fail, so the
// privacy follower sees Frigate as unreadable.
type tokenSource struct {
	url, clientID, user, passwordFile string
	hc                                *http.Client
	now                               func() time.Time

	mu        sync.Mutex
	token     string
	expires   time.Time
	refreshAt time.Time
	nextTry   time.Time // no fetch before this after a failure
	backoff   time.Duration
	lastErr   error
}

func newTokenSource(tokenURL, clientID, user, passwordFile string, hc *http.Client, now func() time.Time) *tokenSource {
	return &tokenSource{url: tokenURL, clientID: clientID, user: user, passwordFile: passwordFile, hc: hc, now: now}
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
	s.nextTry = time.Time{} // a refused token is worth one fetch at once
	s.mu.Unlock()
	_, err := s.get(ctx)
	return err == nil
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

// fetch asks the token endpoint for a new token. Errors never contain the
// password or a token.
func (s *tokenSource) fetch(ctx context.Context) (string, time.Duration, error) {
	password, err := readSecret(s.passwordFile)
	if err != nil {
		return "", 0, fmt.Errorf("frigate app password: %w", err)
	}
	form := url.Values{
		"grant_type": {"client_credentials"},
		"client_id":  {s.clientID},
		"username":   {s.user},
		"password":   {password},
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
