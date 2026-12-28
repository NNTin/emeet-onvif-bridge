package config

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaults(t *testing.T) {
	c, err := Parse("t", nil, env(nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.PixydURL != DefaultPixydURL || c.Listen != DefaultListen || c.LogLevel != slog.LevelInfo {
		t.Errorf("config = %+v", c)
	}
	if c.VideoWidth != 640 || c.VideoHeight != 360 || c.VideoFrameRate != 20 {
		t.Errorf("video %dx%d at %d fps, want 640x360 at 20", c.VideoWidth, c.VideoHeight, c.VideoFrameRate)
	}
}

func TestEnvAndFlagPrecedence(t *testing.T) {
	e := env(map[string]string{
		"EMEET_ONVIF_BRIDGE_PIXYD_URL": "http://127.0.0.1:18090",
		"EMEET_ONVIF_BRIDGE_LISTEN":    "127.0.0.1:9000",
		"EMEET_ONVIF_BRIDGE_LOG_LEVEL": "debug",
	})
	c, err := Parse("t", []string{"-listen", "0.0.0.0:8000"}, e, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.PixydURL != "http://127.0.0.1:18090" || c.Listen != "0.0.0.0:8000" || c.LogLevel != slog.LevelDebug {
		t.Errorf("config = %+v", c)
	}
}

func TestInvalid(t *testing.T) {
	for _, args := range [][]string{
		{"-listen", "8000"},
		{"-log-level", "loud"},
		{"-pixyd-url", ""},
		{"extra"},
	} {
		if _, err := Parse("t", args, env(nil), io.Discard); err == nil {
			t.Errorf("Parse(%v) accepted", args)
		}
	}
}

func TestValidation(t *testing.T) {
	for _, args := range [][]string{
		{"-advertise-host", "camera.local"},
		{"-rtsp-host", "camera.local"},
		{"-advertise-port", "70000"},
		{"-rtsp-port", "0"},
		{"-video-width", "0"},
		{"-pan-speed", "0"},
		{"-tilt-speed", "-5"},
		{"-zoom-speed", "NaN"},
		{"-snapshot-source", "127.0.0.1:1984/api/frame.jpeg"},
		{"-snapshot-source", "file:///etc/passwd"},
		{"-rtsp-path", "/"},
	} {
		if _, err := Parse("t", args, env(nil), io.Discard); err == nil {
			t.Errorf("Parse(%v) accepted", args)
		}
	}
	for _, key := range []string{"EMEET_ONVIF_BRIDGE_RTSP_PORT", "EMEET_ONVIF_BRIDGE_PAN_SPEED"} {
		if _, err := Parse("t", nil, env(map[string]string{key: "x"}), io.Discard); err == nil {
			t.Errorf("accepted a non-numeric %s", key)
		}
	}
	if c, err := Parse("t", []string{"-tilt-speed", "30.5"}, env(map[string]string{"EMEET_ONVIF_BRIDGE_PAN_SPEED": "90"}), io.Discard); err != nil ||
		c.PanSpeed != 90 || c.TiltSpeed != 30.5 || c.ZoomSpeed != DefaultZoomSpeed {
		t.Errorf("speeds: %+v, %v", c, err)
	}
	c, err := Parse("t", []string{"-advertise-host", "192.0.2.10", "-rtsp-port", "554"},
		env(map[string]string{"EMEET_ONVIF_BRIDGE_RTSP_HOST": "192.0.2.20"}), io.Discard)
	if err != nil || c.AdvertiseHost != "192.0.2.10" || c.RTSPHost != "192.0.2.20" || c.RTSPPort != 554 || c.Username != DefaultUsername {
		t.Errorf("config = %+v, err %v", c, err)
	}
}

func TestPassword(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "pw")
	if err := os.WriteFile(file, []byte("  s3cret \r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pw, err := (Config{PasswordFile: file}).Password(env(nil)); err != nil || pw != "s3cret" {
		t.Errorf("password file: %q, %v", pw, err)
	}
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, CredentialName), []byte("from-systemd"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pw, err := (Config{}).Password(env(map[string]string{"CREDENTIALS_DIRECTORY": creds})); err != nil || pw != "from-systemd" {
		t.Errorf("credentials directory: %q, %v", pw, err)
	}
	if _, err := (Config{}).Password(env(nil)); err == nil {
		t.Error("no password source accepted")
	}
	empty := filepath.Join(dir, "empty")
	os.WriteFile(empty, []byte("\n"), 0o600)
	if _, err := (Config{PasswordFile: empty}).Password(env(nil)); err == nil {
		t.Error("empty password accepted")
	}
}

func TestSnapshotSource(t *testing.T) {
	for args, want := range map[string]string{
		"":                                     "http://127.0.0.1:1984/api/frame.jpeg?src=pixy",
		"-rtsp-path=/cam/":                     "http://127.0.0.1:1984/api/frame.jpeg?src=cam",
		"-snapshot-source=off":                 "",
		"-snapshot-source=http://[::1]:8090/x": "http://[::1]:8090/x",
	} {
		var a []string
		if args != "" {
			a = []string{args}
		}
		c, err := Parse("t", a, env(nil), io.Discard)
		if err != nil || c.SnapshotSource != want {
			t.Errorf("%q: snapshot source %q, %v; want %q", args, c.SnapshotSource, err, want)
		}
	}
}

func TestFrigate(t *testing.T) {
	c, err := Parse("t", nil, env(nil), io.Discard)
	if err != nil || c.FrigateURL != "" || c.FrigateCamera != DefaultFrigateCamera || c.FrigateOnDelay != DefaultFrigateOnDelay {
		t.Fatalf("defaults: %+v, %v", c, err)
	}
	c, err = Parse("t", []string{"-frigate-url", "https://frigate.example:8971", "-frigate-auth", "frigate-login", "-frigate-user", "bridge", "-frigate-password-file", "/run/pw"},
		env(map[string]string{"EMEET_ONVIF_BRIDGE_FRIGATE_POLL": "2s", "EMEET_ONVIF_BRIDGE_FRIGATE_ON_DELAY": "0s"}), io.Discard)
	if err != nil || c.FrigatePoll != 2*time.Second || c.FrigateOnDelay != 0 || c.FrigateUser != "bridge" {
		t.Errorf("frigate: %+v, %v", c, err)
	}
	for _, args := range [][]string{
		{"-frigate-url", "frigate.example"},
		{"-frigate-url", "http://f", "-frigate-camera", ""},
		{"-frigate-url", "http://f", "-frigate-auth", "magic"},
		{"-frigate-url", "http://f", "-frigate-auth", "token-file"},
		{"-frigate-url", "http://f", "-frigate-auth", "frigate-login", "-frigate-user", "u"},
		{"-frigate-url", "http://f", "-frigate-auth", "basic", "-frigate-password-file", "/p"},
		{"-frigate-url", "http://f", "-frigate-auth", "client-credentials", "-frigate-user", "u", "-frigate-password-file", "/p", "-frigate-token-url", "https://auth.example/application/o/token/"},
		{"-frigate-url", "http://f", "-frigate-auth", "client-credentials", "-frigate-user", "u", "-frigate-password-file", "/p", "-frigate-client-id", "c"},
		{"-frigate-url", "http://f", "-frigate-poll", "10ms"},
		{"-frigate-url", "http://f", "-frigate-poll", "10s", "-frigate-grace", "5s"},
		{"-frigate-url", "http://f", "-frigate-on-delay", "-1s"},
	} {
		if _, err := Parse("t", args, env(nil), io.Discard); err == nil {
			t.Errorf("Parse(%v) accepted", args)
		}
	}
	if _, err := Parse("t", nil, env(map[string]string{"EMEET_ONVIF_BRIDGE_FRIGATE_GRACE": "soon"}), io.Discard); err == nil {
		t.Error("accepted a non-duration FRIGATE_GRACE")
	}
}

func TestFrigateClientCredentials(t *testing.T) {
	c, err := Parse("t", []string{"-frigate-url", "https://frigate.example"}, env(map[string]string{
		"EMEET_ONVIF_BRIDGE_FRIGATE_AUTH":          "client-credentials",
		"EMEET_ONVIF_BRIDGE_FRIGATE_USER":          "frigate-pixy-bridge",
		"EMEET_ONVIF_BRIDGE_FRIGATE_PASSWORD_FILE": "/run/credentials/x/frigate-app-password",
		"EMEET_ONVIF_BRIDGE_FRIGATE_TOKEN_URL":     "https://auth.example/application/o/token/",
		"EMEET_ONVIF_BRIDGE_FRIGATE_CLIENT_ID":     "frigate-client",
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	a := c.FrigateAuth()
	if a.Mode != "client-credentials" || a.User != "frigate-pixy-bridge" || a.ClientID != "frigate-client" ||
		a.TokenURL != "https://auth.example/application/o/token/" || a.PasswordFile == "" {
		t.Errorf("auth = %+v", a)
	}
}

func TestFrigateClientAssertion(t *testing.T) {
	c, err := Parse("t", []string{"-frigate-url", "https://frigate.example", "-frigate-auth", "client-assertion",
		"-frigate-key-file", "/run/credentials/x/frigate-key", "-frigate-jwt-audience", "https://auth.example/application/o/frigate/",
	}, env(map[string]string{
		"EMEET_ONVIF_BRIDGE_FRIGATE_TOKEN_URL":   "https://auth.example/application/o/token/",
		"EMEET_ONVIF_BRIDGE_FRIGATE_CLIENT_ID":   "frigate-client",
		"EMEET_ONVIF_BRIDGE_FRIGATE_KEY_ID":      "pi-1",
		"EMEET_ONVIF_BRIDGE_FRIGATE_JWT_ISSUER":  "pixy-bridge",
		"EMEET_ONVIF_BRIDGE_FRIGATE_JWT_SUBJECT": "frigate-pixy-bridge",
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	a := c.FrigateAuth()
	if a.Scope != "openid profile" {
		t.Errorf("default scope %q", a.Scope)
	}
	if a.Mode != "client-assertion" || a.KeyFile != "/run/credentials/x/frigate-key" || a.KeyID != "pi-1" ||
		a.Claims.Issuer != "pixy-bridge" || a.Claims.Subject != "frigate-pixy-bridge" ||
		a.Claims.Audience != "https://auth.example/application/o/frigate/" || a.ClientID != "frigate-client" {
		t.Errorf("auth = %+v", a)
	}
	if _, err := Parse("t", []string{"-frigate-url", "https://frigate.example", "-frigate-auth", "client-assertion",
		"-frigate-token-url", "https://auth.example/t/", "-frigate-client-id", "c"}, env(nil), io.Discard); err == nil {
		t.Error("client-assertion without a key file accepted")
	}
}

// Credentials configured as before -frigate-auth existed fail instead of
// being ignored (which would keep the camera in privacy).
func TestFrigateCredentialsNeedMode(t *testing.T) {
	for _, args := range [][]string{
		{"-frigate-token-file", "/run/credentials/x/frigate-token"},
		{"-frigate-user", "u", "-frigate-password-file", "/run/credentials/x/frigate-password"},
		{"-frigate-key-file", "/run/credentials/x/frigate-key"},
	} {
		_, err := Parse("t", append([]string{"-frigate-url", "https://frigate.example"}, args...), env(nil), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "auth mode") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	if _, err := Parse("t", []string{"-frigate-url", "https://frigate.example"}, env(nil), io.Discard); err != nil {
		t.Errorf("no credentials, mode none: %v", err)
	}
}

func TestFrigateScope(t *testing.T) {
	for _, scope := range []string{"openid", ""} {
		c, err := Parse("t", []string{"-frigate-url", "https://frigate.example", "-frigate-auth", "client-assertion",
			"-frigate-token-url", "https://auth.example/t/", "-frigate-client-id", "c", "-frigate-key-file", "/k",
			"-frigate-scope", scope}, env(nil), io.Discard)
		if err != nil || c.FrigateAuth().Scope != scope {
			t.Errorf("-frigate-scope %q: %q, %v", scope, c.FrigateAuth().Scope, err)
		}
	}
}

func TestGesturePresets(t *testing.T) {
	c, err := Parse("t", nil, env(nil), io.Discard)
	if err != nil || c.GesturePresets || c.GestureOnPreset != "gesture-on" || c.GestureOffPreset != "gesture-off" {
		t.Fatalf("defaults: %v %q %q, %v", c.GesturePresets, c.GestureOnPreset, c.GestureOffPreset, err)
	}
	c, err = Parse("t", []string{"-gesture-off-preset", "hands-off"}, env(map[string]string{"EMEET_ONVIF_BRIDGE_GESTURE_PRESETS": "true"}), io.Discard)
	if err != nil || !c.GesturePresets || c.GestureOffPreset != "hands-off" {
		t.Fatalf("env and flag: %+v, %v", c, err)
	}
	for _, args := range [][]string{
		{"-gesture-presets", "-gesture-on-preset", "same", "-gesture-off-preset", "same"},
		{"-gesture-presets", "-gesture-on-preset", "two words"},
		{"-gesture-presets", "-gesture-off-preset", ""},
	} {
		if _, err := Parse("t", args, env(nil), io.Discard); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if _, err := Parse("t", nil, env(map[string]string{"EMEET_ONVIF_BRIDGE_GESTURE_PRESETS": "maybe"}), io.Discard); err == nil {
		t.Error("GESTURE_PRESETS=maybe accepted")
	}
	// Invalid names are fine while the presets are off.
	if _, err := Parse("t", []string{"-gesture-on-preset", "two words"}, env(nil), io.Discard); err != nil {
		t.Errorf("names validated while off: %v", err)
	}
}
