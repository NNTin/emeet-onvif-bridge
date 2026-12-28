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
// and it is reported as an authentication error. After an authentication
// error the client renews its credentials (a new login or token) and tries
// once more.
//
// Secrets (private keys, passwords, app passwords, tokens) are read from
// files, kept in memory only, and never put into errors or logs.
package frigate

import (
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
	"time"
)

// ErrNoCamera is returned when Frigate answers but has no camera of that
// name: a definite "not on".
var ErrNoCamera = errors.New("frigate has no such camera")

// ErrAuth is returned when Frigate (or a proxy in front of it, or the token
// endpoint) refuses the credentials.
var ErrAuth = errors.New("frigate refused the credentials")

// errRefused marks an ErrAuth that Frigate (or its proxy) answered, as
// opposed to one from the token endpoint: only that one is worth renewing
// the credentials for.
var errRefused = errors.New("refused by frigate")

// Authentication modes.
const (
	// AuthNone sends no credentials (Frigate's internal, unauthenticated
	// port).
	AuthNone = "none"
	// AuthTokenFile sends the token in TokenFile as "Authorization: Bearer",
	// read before every request, so another process may rotate it.
	AuthTokenFile = "token-file"
	// AuthFrigateLogin logs in with Frigate's own authentication
	// (POST /api/login with User and the password in PasswordFile), which
	// sets a JWT cookie.
	AuthFrigateLogin = "frigate-login"
	// AuthClientAssertion gets a JWT from an OAuth2 token endpoint
	// (TokenURL) with the client-credentials grant, authenticating with a
	// JWT signed by the ES256 key in KeyFile (private_key_jwt, RFC 7523):
	// client_id=ClientID, client_assertion_type=ClientAssertionType and the
	// assertion (Claims, KeyID, a few minutes valid, a fresh jti). The
	// access token is handled as in AuthClientCredentials. This is the
	// recommended mode: no shared secret leaves the host.
	AuthClientAssertion = "client-assertion"
	// AuthClientCredentials gets a JWT from an OAuth2 token endpoint
	// (TokenURL) with the client-credentials grant, as authentik offers for
	// service accounts: client_id=ClientID, username=User and the app
	// password in PasswordFile. The JWT is kept in memory, renewed before it
	// expires and sent as "Authorization: Bearer".
	AuthClientCredentials = "client-credentials"
	// AuthBasic sends User and the password in PasswordFile as HTTP Basic
	// authentication, for a proxy that accepts it (authentik's outpost can,
	// with an app password).
	AuthBasic = "basic"
)

// DefaultScope is the OAuth2 scope the bridge asks for by default.
const DefaultScope = "openid profile"

// Modes lists the authentication modes.
var Modes = []string{AuthNone, AuthClientAssertion, AuthTokenFile, AuthFrigateLogin, AuthClientCredentials, AuthBasic}

// Auth configures authentication.
type Auth struct {
	Mode         string // one of Modes; empty is AuthNone
	TokenFile    string // AuthTokenFile
	User         string // AuthFrigateLogin, AuthClientCredentials, AuthBasic
	PasswordFile string // the password or app password of User
	TokenURL     string // AuthClientAssertion, AuthClientCredentials
	ClientID     string // AuthClientAssertion, AuthClientCredentials
	KeyFile      string // AuthClientAssertion: PEM P-256 private key
	KeyID        string // AuthClientAssertion: kid; empty is the RFC 7638 thumbprint
	Claims       Claims // AuthClientAssertion: iss, sub, aud overrides
	// Scope is sent with the token request (AuthClientAssertion,
	// AuthClientCredentials); empty sends none. DefaultScope lets Frigate
	// see the account's name and groups, not just its default role.
	Scope string

	now func() time.Time // tests
}

// maxConfigBytes bounds Frigate's configuration answer.
const maxConfigBytes = 16 << 20

// authorizer adds credentials to requests.
type authorizer interface {
	// apply adds the credentials to a request to Frigate.
	apply(ctx context.Context, req *http.Request) error
	// renew is called after Frigate refused the credentials; it reports
	// whether one more try may succeed.
	renew(ctx context.Context) bool
}

// Client reads a camera's switch.
type Client struct {
	base   *url.URL
	camera string
	hc     *http.Client
	auth   authorizer
}

// New returns a client for the Frigate at baseURL (for example
// "https://frigate.example") and the camera named camera. A nil hc uses a
// client with a 10 s timeout.
func New(baseURL, camera string, auth Auth, hc *http.Client) (*Client, error) {
	u, err := httpURL(baseURL)
	if err != nil {
		return nil, fmt.Errorf("frigate URL: %w", err)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	if camera == "" {
		return nil, errors.New("frigate camera name is empty")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	jar, _ := cookiejar.New(nil)
	c := *hc
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cl := &Client{base: u, camera: camera, hc: &c}
	if auth.now == nil {
		auth.now = time.Now
	}
	if cl.auth, err = newAuthorizer(auth, cl); err != nil {
		return nil, err
	}
	return cl, nil
}

func httpURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%q: want http(s)://host[:port][/path]", s)
	}
	return u, nil
}

func newAuthorizer(a Auth, c *Client) (authorizer, error) {
	needUser := func() error {
		if a.User == "" || a.PasswordFile == "" {
			return fmt.Errorf("frigate auth %s needs a user and a password file", a.Mode)
		}
		return nil
	}
	switch a.Mode {
	case "", AuthNone:
		// Credentials without a mode are a configuration mistake (before
		// the mode setting, a token file or user chose the mode): sending
		// nothing would keep the camera in privacy for good.
		if a.TokenFile != "" || a.User != "" || a.PasswordFile != "" || a.TokenURL != "" || a.ClientID != "" ||
			a.KeyFile != "" || a.KeyID != "" || a.Claims != (Claims{}) {
			return nil, fmt.Errorf("frigate credentials are set but the auth mode is %s: choose one of %s", AuthNone, strings.Join(Modes[1:], ", "))
		}
		return noAuth{}, nil
	case AuthTokenFile:
		if a.TokenFile == "" {
			return nil, errors.New("frigate auth token-file needs a token file")
		}
		return tokenFile{a.TokenFile}, nil
	case AuthFrigateLogin:
		if err := needUser(); err != nil {
			return nil, err
		}
		return &frigateLogin{c: c, user: a.User, passwordFile: a.PasswordFile}, nil
	case AuthBasic:
		if err := needUser(); err != nil {
			return nil, err
		}
		return basic{a.User, a.PasswordFile}, nil
	case AuthClientCredentials, AuthClientAssertion:
		if a.ClientID == "" {
			return nil, fmt.Errorf("frigate auth %s needs a client id", a.Mode)
		}
		u, err := httpURL(a.TokenURL)
		if err != nil {
			return nil, fmt.Errorf("frigate token URL: %w", err)
		}
		var g grant
		if a.Mode == AuthClientAssertion {
			if a.KeyFile == "" {
				return nil, errors.New("frigate auth client-assertion needs a key file")
			}
			g = newAssertionGrant(a.KeyFile, a.KeyID, a.ClientID, u.String(), a.Claims, a.now)
		} else {
			if err := needUser(); err != nil {
				return nil, err
			}
			g = passwordGrant{a.User, a.PasswordFile}
		}
		return newTokenSource(u.String(), a.ClientID, a.Scope, g, c.hc, a.now), nil
	default:
		return nil, fmt.Errorf("frigate auth %q: want one of %s", a.Mode, strings.Join(Modes, ", "))
	}
}

// Camera returns the camera name the client reads.
func (c *Client) Camera() string { return c.camera }

// CameraEnabled reports whether the camera is switched on in Frigate.
func (c *Client) CameraEnabled(ctx context.Context) (bool, error) {
	on, err := c.readEnabled(ctx)
	if errors.Is(err, errRefused) && c.auth.renew(ctx) {
		on, err = c.readEnabled(ctx)
	}
	if a, ok := c.auth.(interface{ accepted() }); ok && (err == nil || errors.Is(err, ErrNoCamera)) {
		a.accepted()
	}
	return on, err
}

func (c *Client) readEnabled(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.String()+"/api/config", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	if err := c.auth.apply(ctx, req); err != nil {
		return false, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return false, fmt.Errorf("%w (%w: HTTP %d)", ErrAuth, errRefused, resp.StatusCode)
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return false, fmt.Errorf("%w (%w: HTTP %d redirect, likely to a login page)", ErrAuth, errRefused, resp.StatusCode)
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

type noAuth struct{}

func (noAuth) apply(context.Context, *http.Request) error { return nil }
func (noAuth) renew(context.Context) bool                 { return false }

type tokenFile struct{ path string }

func (t tokenFile) apply(_ context.Context, req *http.Request) error {
	token, err := readSecret(t.path)
	if err != nil {
		return fmt.Errorf("frigate token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// renew retries once: the file may have been rotated meanwhile.
func (tokenFile) renew(context.Context) bool { return true }

type basic struct{ user, passwordFile string }

func (b basic) apply(_ context.Context, req *http.Request) error {
	password, err := readSecret(b.passwordFile)
	if err != nil {
		return fmt.Errorf("frigate password: %w", err)
	}
	req.SetBasicAuth(b.user, password)
	return nil
}

// renew retries once: the password file is read for every request, so a
// rotation in between is picked up.
func (basic) renew(context.Context) bool { return true }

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
