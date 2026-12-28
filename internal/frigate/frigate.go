// Package frigate reads one camera's on/off switch from Frigate's HTTP API.
//
// Frigate (0.18) keeps the switch as the runtime value of
// cameras.<name>.enabled: the UI's toggle (and MQTT's <name>/enabled/set)
// changes it in the configuration object the API serves, so GET /api/config
// reports the live state. The endpoint needs an authenticated user; any role
// will do, so give the bridge a viewer account of its own.
//
// The client only reads. It never follows redirects: a redirect is what an
// authenticating proxy (authentik) answers a missing or expired token with,
// and it is reported as an authentication error.
package frigate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// ErrNoCamera is returned when Frigate answers but has no camera of that
// name: a definite "not on".
var ErrNoCamera = errors.New("frigate has no such camera")

// ErrAuth is returned when Frigate (or a proxy in front of it) refuses the
// credentials.
var ErrAuth = errors.New("frigate refused the credentials")

// Auth selects how the client authenticates. At most one of TokenFile and
// User may be set; neither means no authentication (Frigate's internal,
// unauthenticated port).
type Auth struct {
	// TokenFile holds a token sent as "Authorization: Bearer". It is read
	// before every request, so another process may rotate it.
	TokenFile string
	// User and PasswordFile log in with Frigate's own authentication
	// (POST /api/login), which sets a JWT cookie; the client logs in again
	// when Frigate answers 401.
	User         string
	PasswordFile string
}

// maxConfigBytes bounds Frigate's configuration answer.
const maxConfigBytes = 16 << 20

// Client reads a camera's switch.
type Client struct {
	base   *url.URL
	camera string
	auth   Auth
	hc     *http.Client

	mu       sync.Mutex
	loggedIn bool
}

// New returns a client for the Frigate at baseURL (for example
// "https://frigate.example:8971") and the camera named camera. A nil hc uses
// a client with a 10 s timeout.
func New(baseURL, camera string, auth Auth, hc *http.Client) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("frigate URL %q: want http(s)://host[:port]", baseURL)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	if camera == "" {
		return nil, errors.New("frigate camera name is empty")
	}
	if auth.TokenFile != "" && auth.User != "" {
		return nil, errors.New("frigate: use either a token file or a user, not both")
	}
	if auth.User != "" && auth.PasswordFile == "" {
		return nil, errors.New("frigate: a user needs a password file")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	jar, _ := cookiejar.New(nil)
	c := *hc
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: u, camera: camera, auth: auth, hc: &c}, nil
}

// Camera returns the camera name the client reads.
func (c *Client) Camera() string { return c.camera }

// CameraEnabled reports whether the camera is switched on in Frigate.
func (c *Client) CameraEnabled(ctx context.Context) (bool, error) {
	if c.auth.User != "" {
		c.mu.Lock()
		loggedIn := c.loggedIn
		c.mu.Unlock()
		if !loggedIn {
			if err := c.login(ctx); err != nil {
				return false, err
			}
		}
	}
	on, err := c.readEnabled(ctx)
	if errors.Is(err, ErrAuth) && c.auth.User != "" {
		// The session expired: log in once more.
		if err := c.login(ctx); err != nil {
			return false, err
		}
		on, err = c.readEnabled(ctx)
	}
	return on, err
}

func (c *Client) readEnabled(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.String()+"/api/config", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	if c.auth.TokenFile != "" {
		token, err := readSecret(c.auth.TokenFile)
		if err != nil {
			return false, fmt.Errorf("frigate token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return false, fmt.Errorf("%w (HTTP %d)", ErrAuth, resp.StatusCode)
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return false, fmt.Errorf("%w (HTTP %d redirect, likely to a login page)", ErrAuth, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return false, fmt.Errorf("frigate GET /api/config: HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Cameras map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"cameras"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxConfigBytes)).Decode(&doc); err != nil {
		return false, fmt.Errorf("frigate /api/config: %w", err)
	}
	if doc.Cameras == nil {
		return false, errors.New("frigate /api/config: no cameras object")
	}
	cam, ok := doc.Cameras[c.camera]
	if !ok {
		return false, fmt.Errorf("%w: %q", ErrNoCamera, c.camera)
	}
	if cam.Enabled == nil {
		// Frigate always serializes enabled (default true); an answer
		// without it is not Frigate's configuration.
		return false, fmt.Errorf("frigate /api/config: camera %q has no enabled field", c.camera)
	}
	return *cam.Enabled, nil
}

func (c *Client) login(ctx context.Context) error {
	password, err := readSecret(c.auth.PasswordFile)
	if err != nil {
		return fmt.Errorf("frigate password: %w", err)
	}
	body, _ := json.Marshal(map[string]string{"user": c.auth.User, "password": password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base.String()+"/api/login", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loggedIn = resp.StatusCode == http.StatusOK
	if !c.loggedIn {
		return fmt.Errorf("%w: login as %s: HTTP %d", ErrAuth, c.auth.User, resp.StatusCode)
	}
	return nil
}

// readSecret reads a token or password file; surrounding whitespace is
// ignored.
func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return s, nil
}
