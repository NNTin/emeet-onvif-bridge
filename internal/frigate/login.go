package frigate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
)

// frigateLogin uses Frigate's own authentication: POST /api/login sets a
// JWT cookie, which the client's cookie jar sends from then on.
type frigateLogin struct {
	c            *Client
	user         string
	passwordFile string

	mu       sync.Mutex
	loggedIn bool
}

func (l *frigateLogin) apply(ctx context.Context, _ *http.Request) error {
	l.mu.Lock()
	loggedIn := l.loggedIn
	l.mu.Unlock()
	if loggedIn {
		return nil
	}
	return l.login(ctx)
}

// renew logs in again: the session expired.
func (l *frigateLogin) renew(ctx context.Context) bool { return l.login(ctx) == nil }

func (l *frigateLogin) login(ctx context.Context) error {
	password, err := readSecret(l.passwordFile)
	if err != nil {
		return fmt.Errorf("frigate password: %w", err)
	}
	body, _ := json.Marshal(map[string]string{"user": l.user, "password": password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.c.base.String()+"/api/login", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := l.c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loggedIn = resp.StatusCode == http.StatusOK
	if !l.loggedIn {
		return fmt.Errorf("%w: login as %s: HTTP %d", ErrAuth, l.user, resp.StatusCode)
	}
	return nil
}
