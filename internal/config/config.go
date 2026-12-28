// Package config holds the bridge's settings. Each setting is a command-line
// flag with an environment-variable default (EMEET_ONVIF_BRIDGE_<NAME>).
// The ONVIF password is only read from a file, never from a flag or the
// environment.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/frigate"
	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// EnvPrefix prefixes every environment variable the bridge reads.
const EnvPrefix = "EMEET_ONVIF_BRIDGE_"

// Defaults.
const (
	DefaultPixydURL = "http://127.0.0.1:8090"
	DefaultListen   = ":8000"
	DefaultUsername = "onvif"
	DefaultRTSPPort = 8554
	DefaultRTSPPath = "pixy"
	// DefaultGo2RTCAPI is go2rtc's API on loopback; the default snapshot
	// source is its frame endpoint for the RTSP stream.
	DefaultGo2RTCAPI = "http://127.0.0.1:1984"

	// Motor speeds (degrees or zoom percent per second), measured on a
	// wired PIXY; see docs/hardware.md.
	DefaultPanSpeed  = 50
	DefaultTiltSpeed = 50
	DefaultZoomSpeed = 100

	// DefaultFrigateCamera is the Frigate camera whose switch is followed.
	DefaultFrigateCamera = "pixy"
	// DefaultFrigateOnDelay matches privacy.DefaultOnDelay.
	DefaultFrigateOnDelay = 5 * time.Second
)

// CredentialName is the file the password is read from in systemd's
// $CREDENTIALS_DIRECTORY (LoadCredential=password:...) when no
// -password-file is given.
const CredentialName = "password"

// Config is the bridge configuration.
type Config struct {
	// PixydURL is the emeet-pixyd base URL. On another machine than the
	// daemon, point it at an SSH local forward.
	PixydURL string
	// Listen is the address the ONVIF HTTP server binds, host:port.
	Listen string
	// LogLevel is debug, info, warn or error.
	LogLevel slog.Level

	// Username is the ONVIF (and RTSP) user. Use a dedicated one: Frigate's
	// Add camera dialog puts it into URLs that end up in its log.
	Username string
	// PasswordFile holds the password. Empty: $CREDENTIALS_DIRECTORY/password.
	PasswordFile string

	// AdvertiseHost is the IP address put into ONVIF addresses. Empty: the
	// address each client connected to.
	AdvertiseHost string
	// AdvertisePort is the ONVIF port put into addresses (behind a port
	// mapping). Zero: the port each client connected to.
	AdvertisePort int

	// RTSPHost is the IP address of go2rtc in stream URIs. Empty: the
	// advertised host (go2rtc on the bridge's machine).
	RTSPHost string
	// RTSPPort and RTSPPath locate the go2rtc stream.
	RTSPPort int
	RTSPPath string

	// SnapshotSource is the URL a snapshot's JPEG frame is fetched from.
	// Empty after Parse: snapshots are off.
	SnapshotSource string

	// VideoWidth, VideoHeight and VideoFrameRate describe the stream in the
	// media profile. They are reported, not enforced.
	VideoWidth     int
	VideoHeight    int
	VideoFrameRate int

	// GesturePresets adds the pseudo-presets GestureOnPreset and
	// GestureOffPreset, which switch hand-gesture control (onvif.GesturePresets).
	GesturePresets   bool
	GestureOnPreset  string
	GestureOffPreset string

	// PanSpeed and TiltSpeed (degrees per second) and ZoomSpeed (zoom
	// percent per second) are the camera's motor speeds. A continuous move
	// at full velocity moves this fast; PTZ MoveStatus estimates the end of
	// a move from them.
	PanSpeed  float64
	TiltSpeed float64
	ZoomSpeed float64

	// Frigate's camera switch as the privacy switch (package privacy).
	// FrigateURL empty: off; pixyd's privacy mode is then left alone.
	FrigateURL    string
	FrigateCamera string
	// FrigateAuthMode is one of frigate.Modes; see FrigateAuth.
	FrigateAuthMode     string
	FrigateTokenFile    string // token-file: bearer token, re-read before every request
	FrigateUser         string // frigate-login, client-credentials, basic
	FrigatePasswordFile string // the user's password or app password
	FrigateTokenURL     string // client-assertion, client-credentials
	FrigateClientID     string // client-assertion, client-credentials
	FrigateKeyFile      string // client-assertion: PEM P-256 private key
	FrigateKeyID        string // client-assertion: kid (empty: RFC 7638 thumbprint)
	FrigateJWTIssuer    string // client-assertion: iss (empty: client id)
	FrigateJWTSubject   string // client-assertion: sub (empty: client id)
	FrigateJWTAudience  string // client-assertion: aud (empty: token URL)
	FrigateScope        string // client-assertion, client-credentials: OAuth2 scope (empty: none)
	FrigatePoll         time.Duration
	FrigateGrace        time.Duration
	FrigateOnDelay      time.Duration
}

// Parse reads the configuration from args (without the program name) and
// the environment, looked up with getenv. Flags win over the environment.
func Parse(name string, args []string, getenv func(string) string, output io.Writer) (Config, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(output)
	env := func(key, def string) string {
		if v := getenv(EnvPrefix + key); v != "" {
			return v
		}
		return def
	}
	var envErr error
	envInt := func(key string, def int) int {
		v := getenv(EnvPrefix + key)
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil && envErr == nil {
			envErr = fmt.Errorf("%s%s=%q: not a number", EnvPrefix, key, v)
		}
		return n
	}
	envFloat := func(key string, def float64) float64 {
		v := getenv(EnvPrefix + key)
		if v == "" {
			return def
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil && envErr == nil {
			envErr = fmt.Errorf("%s%s=%q: not a number", EnvPrefix, key, v)
		}
		return n
	}
	str := func(p *string, flagName, key, def, usage string) {
		fs.StringVar(p, flagName, env(key, def), usage+" (env "+EnvPrefix+key+")")
	}
	num := func(p *int, flagName, key string, def int, usage string) {
		fs.IntVar(p, flagName, envInt(key, def), usage+" (env "+EnvPrefix+key+")")
	}
	float := func(p *float64, flagName, key string, def float64, usage string) {
		fs.Float64Var(p, flagName, envFloat(key, def), usage+" (env "+EnvPrefix+key+")")
	}
	boolean := func(p *bool, flagName, key string, def bool, usage string) {
		b := def
		if v := getenv(EnvPrefix + key); v != "" {
			var err error
			if b, err = strconv.ParseBool(v); err != nil && envErr == nil {
				envErr = fmt.Errorf("%s%s=%q: not a boolean", EnvPrefix, key, v)
			}
		}
		fs.BoolVar(p, flagName, b, usage+" (env "+EnvPrefix+key+")")
	}
	dur := func(p *time.Duration, flagName, key string, def time.Duration, usage string) {
		d := def
		if v := getenv(EnvPrefix + key); v != "" {
			var err error
			if d, err = time.ParseDuration(v); err != nil && envErr == nil {
				envErr = fmt.Errorf("%s%s=%q: not a duration", EnvPrefix, key, v)
			}
		}
		fs.DurationVar(p, flagName, d, usage+" (env "+EnvPrefix+key+")")
	}

	var c Config
	var level string
	str(&c.PixydURL, "pixyd-url", "PIXYD_URL", DefaultPixydURL, "emeet-pixyd base URL")
	str(&c.Listen, "listen", "LISTEN", DefaultListen, "ONVIF listen address host:port")
	str(&level, "log-level", "LOG_LEVEL", "info", "log level: debug, info, warn or error")
	str(&c.Username, "username", "USERNAME", DefaultUsername, "ONVIF and RTSP user name")
	str(&c.PasswordFile, "password-file", "PASSWORD_FILE", "", "file holding the ONVIF and RTSP password (default $CREDENTIALS_DIRECTORY/"+CredentialName+")")
	str(&c.AdvertiseHost, "advertise-host", "ADVERTISE_HOST", "", "IP address put into ONVIF addresses (default: the address the client connected to)")
	num(&c.AdvertisePort, "advertise-port", "ADVERTISE_PORT", 0, "ONVIF port put into addresses (default: the port the client connected to)")
	str(&c.RTSPHost, "rtsp-host", "RTSP_HOST", "", "IP address of the RTSP server (go2rtc) in stream URIs (default: the advertised host); go2rtc on another machine is unsupported for now")
	num(&c.RTSPPort, "rtsp-port", "RTSP_PORT", DefaultRTSPPort, "port of the RTSP server (go2rtc)")
	str(&c.RTSPPath, "rtsp-path", "RTSP_PATH", DefaultRTSPPath, "stream path on the RTSP server")
	str(&c.SnapshotSource, "snapshot-source", "SNAPSHOT_SOURCE", "",
		"URL of one JPEG frame for snapshots, or off (default: go2rtc's frame endpoint "+DefaultGo2RTCAPI+"/api/frame.jpeg?src=RTSP_PATH)")
	num(&c.VideoWidth, "video-width", "VIDEO_WIDTH", 640, "stream width reported in the media profile")
	num(&c.VideoHeight, "video-height", "VIDEO_HEIGHT", 360, "stream height reported in the media profile")
	boolean(&c.GesturePresets, "gesture-presets", "GESTURE_PRESETS", false,
		"list two pseudo-presets that switch the camera's hand-gesture control on and off (for Frigate's preset menu)")
	str(&c.GestureOnPreset, "gesture-on-preset", "GESTURE_ON_PRESET", "gesture-on", "-gesture-presets: name of the preset that switches gesture control on")
	str(&c.GestureOffPreset, "gesture-off-preset", "GESTURE_OFF_PRESET", "gesture-off", "-gesture-presets: name of the preset that switches gesture control off")
	num(&c.VideoFrameRate, "video-frame-rate", "VIDEO_FRAME_RATE", 20, "frame rate reported in the media profile (emeet-pixyd delivers about 20 new pictures/s)")
	float(&c.PanSpeed, "pan-speed", "PAN_SPEED", DefaultPanSpeed, "pan motor speed in degrees per second")
	float(&c.TiltSpeed, "tilt-speed", "TILT_SPEED", DefaultTiltSpeed, "tilt motor speed in degrees per second")
	float(&c.ZoomSpeed, "zoom-speed", "ZOOM_SPEED", DefaultZoomSpeed, "zoom speed in percent per second")
	str(&c.FrigateURL, "frigate-url", "FRIGATE_URL", "", "Frigate base URL; when set, the camera's on/off switch in Frigate is the privacy switch (default: off)")
	str(&c.FrigateCamera, "frigate-camera", "FRIGATE_CAMERA", DefaultFrigateCamera, "Frigate camera name whose switch is followed")
	str(&c.FrigateAuthMode, "frigate-auth", "FRIGATE_AUTH", frigate.AuthNone,
		"how to authenticate to Frigate: "+strings.Join(frigate.Modes, ", "))
	str(&c.FrigateTokenFile, "frigate-token-file", "FRIGATE_TOKEN_FILE", "", "token-file: file holding a bearer token for Frigate's API, re-read before every request")
	str(&c.FrigateUser, "frigate-user", "FRIGATE_USER", "", "frigate-login, client-credentials, basic: the user (any Frigate role; use a dedicated viewer)")
	str(&c.FrigatePasswordFile, "frigate-password-file", "FRIGATE_PASSWORD_FILE", "", "file holding the user's password (frigate-login) or app password (client-credentials, basic)")
	str(&c.FrigateTokenURL, "frigate-token-url", "FRIGATE_TOKEN_URL", "", "client-assertion, client-credentials: OAuth2 token endpoint, e.g. authentik's https://AUTH-HOST/application/o/token/")
	str(&c.FrigateClientID, "frigate-client-id", "FRIGATE_CLIENT_ID", "", "client-assertion, client-credentials: OAuth2 client id (of the provider in front of Frigate)")
	str(&c.FrigateKeyFile, "frigate-key-file", "FRIGATE_KEY_FILE", "", "client-assertion: PEM file with the ECDSA P-256 private key that signs the client assertions (ES256)")
	str(&c.FrigateKeyID, "frigate-key-id", "FRIGATE_KEY_ID", "", "client-assertion: kid of the key (default: its RFC 7638 thumbprint, as 'jwk' prints)")
	str(&c.FrigateJWTIssuer, "frigate-jwt-issuer", "FRIGATE_JWT_ISSUER", "", "client-assertion: iss claim (default: the client id)")
	str(&c.FrigateJWTSubject, "frigate-jwt-subject", "FRIGATE_JWT_SUBJECT", "", "client-assertion: sub claim (default: the client id)")
	str(&c.FrigateScope, "frigate-scope", "FRIGATE_SCOPE", frigate.DefaultScope, "client-assertion, client-credentials: OAuth2 scope of the token request, so Frigate sees the account's name and groups (empty: none)")
	str(&c.FrigateJWTAudience, "frigate-jwt-audience", "FRIGATE_JWT_AUDIENCE", "", "client-assertion: aud claim (default: the token URL)")
	dur(&c.FrigatePoll, "frigate-poll", "FRIGATE_POLL", 3*time.Second, "how often Frigate's switch is read")
	dur(&c.FrigateGrace, "frigate-grace", "FRIGATE_GRACE", 30*time.Second, "how long Frigate may be unreadable before the camera goes into privacy")
	dur(&c.FrigateOnDelay, "frigate-on-delay", "FRIGATE_ON_DELAY", DefaultFrigateOnDelay, "how long the switch must read on before the lens opens")
	if envErr != nil {
		return Config{}, envErr
	}
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if err := c.LogLevel.UnmarshalText([]byte(level)); err != nil {
		return Config{}, fmt.Errorf("-log-level: %w", err)
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return Config{}, fmt.Errorf("-listen %q: %w", c.Listen, err)
	}
	for _, sp := range []struct {
		name string
		v    float64
	}{{"-pan-speed", c.PanSpeed}, {"-tilt-speed", c.TiltSpeed}, {"-zoom-speed", c.ZoomSpeed}} {
		if !(sp.v > 0 && sp.v <= 1000) {
			return Config{}, fmt.Errorf("%s %v: must be above 0 and at most 1000", sp.name, sp.v)
		}
	}
	if c.PixydURL == "" {
		return Config{}, errors.New("-pixyd-url is empty")
	}
	if c.AdvertiseHost != "" && net.ParseIP(c.AdvertiseHost) == nil {
		return Config{}, fmt.Errorf("-advertise-host %q: must be an IP address (Frigate's pod has no DNS)", c.AdvertiseHost)
	}
	if c.RTSPHost != "" && net.ParseIP(c.RTSPHost) == nil {
		return Config{}, fmt.Errorf("-rtsp-host %q: must be an IP address (Frigate's pod has no DNS)", c.RTSPHost)
	}
	for _, p := range []struct {
		name string
		v    int
		zero bool
	}{
		{"-advertise-port", c.AdvertisePort, true},
		{"-rtsp-port", c.RTSPPort, false},
	} {
		if p.v < 0 || p.v > 65535 || (p.v == 0 && !p.zero) {
			return Config{}, fmt.Errorf("%s %d: not a port", p.name, p.v)
		}
	}
	if c.VideoWidth <= 0 || c.VideoHeight <= 0 || c.VideoFrameRate <= 0 {
		return Config{}, errors.New("-video-width, -video-height and -video-frame-rate must be positive")
	}
	if c.GesturePresets {
		for _, p := range []struct{ flag, name string }{{"-gesture-on-preset", c.GestureOnPreset}, {"-gesture-off-preset", c.GestureOffPreset}} {
			if err := pixyd.ValidPresetName(p.name); err != nil {
				return Config{}, fmt.Errorf("%s %q: %w", p.flag, p.name, err)
			}
		}
		if c.GestureOnPreset == c.GestureOffPreset {
			return Config{}, errors.New("-gesture-on-preset and -gesture-off-preset must differ")
		}
	}
	c.RTSPPath = strings.Trim(c.RTSPPath, "/")
	if c.RTSPPath == "" {
		return Config{}, errors.New("-rtsp-path is empty")
	}
	if c.FrigateURL != "" {
		u, err := url.Parse(c.FrigateURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Config{}, fmt.Errorf("-frigate-url %q: not an http(s) URL", c.FrigateURL)
		}
		// The client checks the camera name and the authentication settings
		// for the mode; it does not touch the network.
		if _, err := frigate.New(c.FrigateURL, c.FrigateCamera, c.FrigateAuth(), nil); err != nil {
			return Config{}, fmt.Errorf("-frigate-*: %w", err)
		}
		switch {
		case c.FrigatePoll < 500*time.Millisecond || c.FrigatePoll > time.Minute:
			return Config{}, fmt.Errorf("-frigate-poll %v: must be between 0.5s and 1m", c.FrigatePoll)
		case c.FrigateGrace < c.FrigatePoll:
			return Config{}, fmt.Errorf("-frigate-grace %v: must be at least -frigate-poll", c.FrigateGrace)
		case c.FrigateOnDelay < 0:
			return Config{}, fmt.Errorf("-frigate-on-delay %v: must not be negative", c.FrigateOnDelay)
		}
	}
	switch c.SnapshotSource {
	case "off":
		c.SnapshotSource = ""
	case "":
		c.SnapshotSource = DefaultGo2RTCAPI + "/api/frame.jpeg?src=" + url.QueryEscape(c.RTSPPath)
	default:
		u, err := url.Parse(c.SnapshotSource)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Config{}, fmt.Errorf("-snapshot-source %q: not an http(s) URL", c.SnapshotSource)
		}
	}
	return c, nil
}

// Password reads the ONVIF password from PasswordFile, or from
// $CREDENTIALS_DIRECTORY/password when no file is configured. Surrounding
// whitespace (including the final line break) is ignored, the same way the
// ONVIF server ignores it around a received PasswordText.
func (c Config) Password(getenv func(string) string) (string, error) {
	path := c.PasswordFile
	if path == "" {
		dir := getenv("CREDENTIALS_DIRECTORY")
		if dir == "" {
			return "", errors.New("no password: set -password-file (or " + EnvPrefix + "PASSWORD_FILE), or run with systemd LoadCredential=" + CredentialName + ":...")
		}
		path = filepath.Join(dir, CredentialName)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	pw := strings.TrimSpace(string(b))
	if pw == "" {
		return "", fmt.Errorf("password file %s is empty", path)
	}
	return pw, nil
}

// FrigateAuth returns the Frigate authentication settings.
func (c Config) FrigateAuth() frigate.Auth {
	return frigate.Auth{
		Mode:         c.FrigateAuthMode,
		TokenFile:    c.FrigateTokenFile,
		User:         c.FrigateUser,
		PasswordFile: c.FrigatePasswordFile,
		TokenURL:     c.FrigateTokenURL,
		ClientID:     c.FrigateClientID,
		KeyFile:      c.FrigateKeyFile,
		KeyID:        c.FrigateKeyID,
		Scope:        c.FrigateScope,
		Claims: frigate.Claims{
			Issuer:   c.FrigateJWTIssuer,
			Subject:  c.FrigateJWTSubject,
			Audience: c.FrigateJWTAudience,
		},
	}
}
