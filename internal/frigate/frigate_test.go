package frigate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// fakeFrigate serves /api/config with one camera "pixy" and, when user is
// set, Frigate's login with a session cookie.
type fakeFrigate struct {
	enabled  atomic.Bool
	token    string // accepted bearer token; empty: no bearer check
	user     string // accepted user for /api/login; empty: no login
	password string
	session  atomic.Value // current session cookie value
	logins   atomic.Int32
	redirect bool // answer like an authenticating proxy
}

func (f *fakeFrigate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case f.redirect:
		http.Redirect(w, r, "https://auth.example/login", http.StatusFound)
	case r.Method == http.MethodPost && r.URL.Path == "/api/login":
		var body struct{ User, Password string }
		json.NewDecoder(r.Body).Decode(&body)
		if body.User != f.user || body.Password != f.password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		n := f.logins.Add(1)
		v := "jwt-" + string(rune('0'+n))
		f.session.Store(v)
		http.SetCookie(w, &http.Cookie{Name: "frigate_token", Value: v, Path: "/", HttpOnly: true})
	case r.Method == http.MethodGet && r.URL.Path == "/api/config":
		if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if f.user != "" {
			c, err := r.Cookie("frigate_token")
			if err != nil || c.Value != f.session.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"mqtt":    map[string]any{"enabled": false},
			"cameras": map[string]any{"pixy": map[string]any{"enabled": f.enabled.Load(), "ffmpeg": map[string]any{}}},
		})
	default:
		http.NotFound(w, r)
	}
}

func serve(t *testing.T, f *fakeFrigate) string {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL
}

func secret(t *testing.T, value string) string {
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte(value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCameraEnabled(t *testing.T) {
	f := &fakeFrigate{}
	c, err := New(serve(t, f)+"/", "pixy", Auth{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false, true} {
		f.enabled.Store(want)
		if got, err := c.CameraEnabled(context.Background()); err != nil || got != want {
			t.Errorf("CameraEnabled = %v, %v; want %v", got, err, want)
		}
	}
}

func TestNoSuchCamera(t *testing.T) {
	c, _ := New(serve(t, &fakeFrigate{}), "door", Auth{}, nil)
	if _, err := c.CameraEnabled(context.Background()); !errors.Is(err, ErrNoCamera) {
		t.Errorf("err = %v, want ErrNoCamera", err)
	}
}

func TestBearerTokenFileIsReread(t *testing.T) {
	f := &fakeFrigate{token: "first"}
	f.enabled.Store(true)
	tokenFile := secret(t, "first")
	c, _ := New(serve(t, f), "pixy", Auth{Mode: AuthTokenFile, TokenFile: tokenFile}, nil)
	if on, err := c.CameraEnabled(context.Background()); err != nil || !on {
		t.Fatalf("CameraEnabled = %v, %v", on, err)
	}
	// The token is rotated by another process.
	f.token = "second"
	if _, err := c.CameraEnabled(context.Background()); !errors.Is(err, ErrAuth) {
		t.Fatalf("stale token: err = %v, want ErrAuth", err)
	}
	os.WriteFile(tokenFile, []byte("second\n"), 0o600)
	if on, err := c.CameraEnabled(context.Background()); err != nil || !on {
		t.Errorf("after rotation: %v, %v", on, err)
	}
}

func TestLoginAndRelogin(t *testing.T) {
	f := &fakeFrigate{user: "onvif-bridge", password: "pw"}
	f.enabled.Store(true)
	c, _ := New(serve(t, f), "pixy", Auth{Mode: AuthFrigateLogin, User: "onvif-bridge", PasswordFile: secret(t, "pw")}, nil)
	for range 3 {
		if on, err := c.CameraEnabled(context.Background()); err != nil || !on {
			t.Fatalf("CameraEnabled = %v, %v", on, err)
		}
	}
	if n := f.logins.Load(); n != 1 {
		t.Errorf("%d logins, want 1 (the session is reused)", n)
	}
	// The session expires: the client logs in again once.
	f.session.Store("expired")
	if on, err := c.CameraEnabled(context.Background()); err != nil || !on {
		t.Fatalf("after expiry: %v, %v", on, err)
	}
	if n := f.logins.Load(); n != 2 {
		t.Errorf("%d logins, want 2", n)
	}
}

func TestWrongPassword(t *testing.T) {
	f := &fakeFrigate{user: "onvif-bridge", password: "pw"}
	c, _ := New(serve(t, f), "pixy", Auth{Mode: AuthFrigateLogin, User: "onvif-bridge", PasswordFile: secret(t, "wrong")}, nil)
	if _, err := c.CameraEnabled(context.Background()); !errors.Is(err, ErrAuth) {
		t.Errorf("err = %v, want ErrAuth", err)
	}
}

// An authenticating proxy redirects to its login page; that is not followed.
func TestRedirectIsAnAuthError(t *testing.T) {
	c, _ := New(serve(t, &fakeFrigate{redirect: true}), "pixy", Auth{}, nil)
	if _, err := c.CameraEnabled(context.Background()); !errors.Is(err, ErrAuth) {
		t.Errorf("err = %v, want ErrAuth", err)
	}
}

func TestNewValidates(t *testing.T) {
	for name, tc := range map[string]struct {
		url, camera string
		auth        Auth
	}{
		"bad URL":                    {"ftp://x", "pixy", Auth{}},
		"no camera":                  {"http://x", "", Auth{}},
		"unknown mode":               {"http://x", "pixy", Auth{Mode: "magic"}},
		"token-file without file":    {"http://x", "pixy", Auth{Mode: AuthTokenFile}},
		"login without password":     {"http://x", "pixy", Auth{Mode: AuthFrigateLogin, User: "u"}},
		"basic without user":         {"http://x", "pixy", Auth{Mode: AuthBasic, PasswordFile: "/p"}},
		"client-credentials no id":   {"http://x", "pixy", Auth{Mode: AuthClientCredentials, User: "u", PasswordFile: "/p", TokenURL: "https://auth.example/token/"}},
		"client-credentials bad url": {"http://x", "pixy", Auth{Mode: AuthClientCredentials, User: "u", PasswordFile: "/p", ClientID: "c", TokenURL: "auth.example"}},
		// As configured before the mode setting (#24): not silently ignored.
		"token file, no mode":    {"http://x", "pixy", Auth{TokenFile: "/t"}},
		"user, mode none":        {"http://x", "pixy", Auth{Mode: AuthNone, User: "u", PasswordFile: "/p"}},
		"key file, no mode":      {"http://x", "pixy", Auth{KeyFile: "/k"}},
		"audience only, no mode": {"http://x", "pixy", Auth{Claims: Claims{Audience: "a"}}},
	} {
		if _, err := New(tc.url, tc.camera, tc.auth, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
