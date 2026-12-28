package frigate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAuth is an authentik-like token endpoint and a proxy in front of a
// Frigate /api/config: requests without a valid token get the 302 to the
// login page, like authentik's forward auth.
type fakeAuth struct {
	t         *testing.T
	clientID  string
	user      string
	password  string
	lifetime  int // expires_in in seconds
	failToken atomic.Bool
	basicOK   bool
	refuseAll bool // Frigate refuses every token (guarded by mu)

	mu      sync.Mutex
	issued  int
	valid   map[string]bool
	grants  []string
	bodies  []string // token request bodies, to check what is sent
	headers []string // Authorization headers Frigate saw
}

func (f *fakeAuth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/application/o/token/":
		r.ParseForm()
		f.bodies = append(f.bodies, r.PostForm.Encode())
		f.grants = append(f.grants, r.PostForm.Get("grant_type"))
		if f.failToken.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != f.clientID ||
			r.PostForm.Get("username") != f.user || r.PostForm.Get("password") != f.password {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "bad credentials"})
			return
		}
		f.issued++
		tok := "jwt-" + strings.Repeat("x", f.issued)
		f.valid[tok] = true
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": f.lifetime})
	case "/api/config":
		h := r.Header.Get("Authorization")
		f.headers = append(f.headers, h)
		ok := !f.refuseAll && strings.HasPrefix(h, "Bearer ") && f.valid[strings.TrimPrefix(h, "Bearer ")]
		if f.basicOK {
			want := "Basic " + base64.StdEncoding.EncodeToString([]byte(f.user+":"+f.password))
			ok = ok || h == want
		}
		if !ok {
			http.Redirect(w, r, "https://auth.example/flows/login", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"cameras": map[string]any{"pixy": map[string]any{"enabled": true}}})
	default:
		http.NotFound(w, r)
	}
}

// revoke makes every issued token invalid (authentik restarted, the token
// was revoked).
func (f *fakeAuth) revoke() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valid = map[string]bool{}
}

func (f *fakeAuth) count() (issued, requests int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.issued, len(f.grants)
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newAuthRig(t *testing.T, lifetime int) (*fakeAuth, *Client, *clock) {
	t.Helper()
	f := &fakeAuth{t: t, clientID: "frigate-client", user: "frigate-pixy-bridge", password: "app-pw-1", lifetime: lifetime, valid: map[string]bool{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	clk := &clock{t: time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)}
	c, err := New(srv.URL, "pixy", Auth{
		Mode: AuthClientCredentials, TokenURL: srv.URL + "/application/o/token/", ClientID: "frigate-client",
		User: "frigate-pixy-bridge", PasswordFile: secret(t, "app-pw-1"), now: clk.now,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f, c, clk
}

func enabled(t *testing.T, c *Client) error {
	t.Helper()
	on, err := c.CameraEnabled(context.Background())
	if err == nil && !on {
		t.Fatal("camera reads off")
	}
	return err
}

func TestClientCredentialsGrant(t *testing.T) {
	f, c, _ := newAuthRig(t, 300)
	for range 3 {
		if err := enabled(t, c); err != nil {
			t.Fatal(err)
		}
	}
	if issued, _ := f.count(); issued != 1 {
		t.Errorf("%d tokens fetched, want 1 (kept in memory)", issued)
	}
	if got := f.bodies[0]; !strings.Contains(got, "grant_type=client_credentials") || !strings.Contains(got, "client_id=frigate-client") ||
		!strings.Contains(got, "username=frigate-pixy-bridge") || !strings.Contains(got, "password=app-pw-1") {
		t.Errorf("token request %q", got)
	}
	for _, h := range f.headers {
		if !strings.HasPrefix(h, "Bearer jwt-") {
			t.Errorf("Frigate got Authorization %q", h)
		}
	}
}

// The token is renewed before it expires: one minute early for a long
// lifetime, after four fifths of a short one.
func TestTokenRefreshedBeforeExpiry(t *testing.T) {
	f, c, clk := newAuthRig(t, 600)
	enabled(t, c)
	clk.add(8*time.Minute + 59*time.Second)
	enabled(t, c)
	if issued, _ := f.count(); issued != 1 {
		t.Fatalf("renewed too early: %d tokens", issued)
	}
	clk.add(2 * time.Second) // 1 min before expiry
	enabled(t, c)
	if issued, _ := f.count(); issued != 2 {
		t.Fatalf("not renewed 1 min before expiry: %d tokens", issued)
	}

	f2, c2, clk2 := newAuthRig(t, 60)
	enabled(t, c2)
	clk2.add(47 * time.Second)
	enabled(t, c2)
	clk2.add(2 * time.Second) // 49 s > 48 s = 4/5 of 60 s
	enabled(t, c2)
	if issued, _ := f2.count(); issued != 2 {
		t.Errorf("short lifetime: %d tokens, want 2", issued)
	}
}

// While renewal fails, the current token is used until it expires, and
// fetches back off; once it expired, requests fail (Frigate unreadable).
func TestRenewalFailureBacksOff(t *testing.T) {
	f, c, clk := newAuthRig(t, 300)
	enabled(t, c)
	f.failToken.Store(true)
	clk.add(4*time.Minute + 30*time.Second) // inside the refresh margin
	if err := enabled(t, c); err != nil {
		t.Fatalf("the still valid token was not used: %v", err)
	}
	_, req1 := f.count()
	if err := enabled(t, c); err != nil { // within the 1 s backoff: no fetch
		t.Fatal(err)
	}
	if _, req2 := f.count(); req2 != req1 {
		t.Errorf("fetched again inside the backoff (%d -> %d requests)", req1, req2)
	}
	clk.add(31 * time.Second) // expired
	if err := enabled(t, c); err == nil {
		t.Fatal("an expired token was used")
	}
	_, before := f.count()
	for range 5 {
		clk.add(500 * time.Millisecond)
		c.CameraEnabled(context.Background())
	}
	if _, after := f.count(); after-before > 3 {
		t.Errorf("%d fetches in 2.5 s with backoff", after-before)
	}
	// The endpoint is back: the next due fetch succeeds.
	f.failToken.Store(false)
	clk.add(maxBackoff)
	if err := enabled(t, c); err != nil {
		t.Errorf("after recovery: %v", err)
	}
}

// A token Frigate's proxy refuses (302 to the login page) is dropped and
// fetched once more.
func TestRefusedTokenIsRefetchedOnce(t *testing.T) {
	f, c, _ := newAuthRig(t, 300)
	enabled(t, c)
	f.revoke()
	if err := enabled(t, c); err != nil {
		t.Fatalf("not refetched after the redirect: %v", err)
	}
	if issued, _ := f.count(); issued != 2 {
		t.Errorf("%d tokens, want 2", issued)
	}
}

// When Frigate refuses fresh tokens too (the provider issues them, but the
// client may not use Frigate), renewals back off instead of fetching a
// token every poll, until Frigate accepts one again.
func TestRefusedFreshTokenBacksOff(t *testing.T) {
	f, c, clk := newAuthRig(t, 300)
	enabled(t, c)
	f.mu.Lock()
	f.refuseAll = true
	f.mu.Unlock()
	if err := enabled(t, c); !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if issued, _ := f.count(); issued != 2 {
		t.Fatalf("%d tokens, want 2 (one refetch)", issued)
	}
	// Polls every 3 s for a minute: fetches spaced out by the doubling
	// backoff, not one per poll.
	for range 20 {
		clk.add(3 * time.Second)
		if err := enabled(t, c); !errors.Is(err, ErrAuth) {
			t.Fatalf("err = %v, want ErrAuth", err)
		}
	}
	issued, _ := f.count()
	if issued > 8 {
		t.Errorf("%d tokens in a minute of refusals, want a backoff", issued)
	}
	// Frigate accepts tokens again: back to normal after the backoff.
	f.mu.Lock()
	f.refuseAll = false
	f.mu.Unlock()
	clk.add(maxBackoff)
	if err := enabled(t, c); err != nil {
		t.Fatal(err)
	}
	// And a later revocation is refetched at once again.
	f.revoke()
	if err := enabled(t, c); err != nil {
		t.Fatalf("not refetched at once after recovery: %v", err)
	}
}

func TestWrongAppPassword(t *testing.T) {
	f := &fakeAuth{clientID: "c", user: "u", password: "right", lifetime: 300, valid: map[string]bool{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, _ := New(srv.URL, "pixy", Auth{Mode: AuthClientCredentials, TokenURL: srv.URL + "/application/o/token/", ClientID: "c",
		User: "u", PasswordFile: secret(t, "wrong")}, nil)
	_, err := c.CameraEnabled(context.Background())
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if strings.Contains(err.Error(), "wrong") || strings.Contains(err.Error(), "right") {
		t.Errorf("the error shows a password: %v", err)
	}
	if !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("the error does not name the OAuth2 error: %v", err)
	}
}

func TestBasic(t *testing.T) {
	f := &fakeAuth{user: "frigate-pixy-bridge", password: "app-pw-1", basicOK: true, valid: map[string]bool{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c, err := New(srv.URL, "pixy", Auth{Mode: AuthBasic, User: "frigate-pixy-bridge", PasswordFile: secret(t, "app-pw-1")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := enabled(t, c); err != nil {
		t.Fatal(err)
	}
	f.basicOK = false // the outpost does not accept Basic
	if _, err := c.CameraEnabled(context.Background()); !errors.Is(err, ErrAuth) {
		t.Errorf("err = %v, want ErrAuth", err)
	}
}

func TestExpiresInAsString(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"access_token":"a","token_type":"bearer","expires_in":"120"}`))
	}))
	defer srv.Close()
	s := newTokenSource(srv.URL, "c", "", passwordGrant{"u", secret(t, "p")}, srv.Client(), time.Now)
	_, lifetime, err := s.fetch(context.Background())
	if err != nil || lifetime != 2*time.Minute {
		t.Errorf("lifetime %v, %v", lifetime, err)
	}
}

// A refusal by the token endpoint (wrong app password) is not retried at
// once: fetches stay spaced out by the backoff.
func TestTokenEndpointRefusalBacksOff(t *testing.T) {
	f := &fakeAuth{clientID: "c", user: "u", password: "right", lifetime: 300, valid: map[string]bool{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	clk := &clock{t: time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)}
	c, _ := New(srv.URL, "pixy", Auth{Mode: AuthClientCredentials, TokenURL: srv.URL + "/application/o/token/", ClientID: "c",
		User: "u", PasswordFile: secret(t, "wrong"), now: clk.now}, nil)
	for range 10 {
		c.CameraEnabled(context.Background())
		clk.add(100 * time.Millisecond)
	}
	if _, n := f.count(); n != 1 {
		t.Errorf("%d token requests in 1 s, want 1 (backoff)", n)
	}
}
