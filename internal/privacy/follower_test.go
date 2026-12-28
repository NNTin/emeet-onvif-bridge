package privacy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/fakepixyd"
	"github.com/NNTin/emeet-onvif-bridge/internal/frigate"
	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// fakeSwitch is Frigate's switch; err, when set, is returned instead.
type fakeSwitch struct {
	on  bool
	err error
}

func (s *fakeSwitch) CameraEnabled(context.Context) (bool, error) { return s.on, s.err }

type rig struct {
	t     *testing.T
	sw    *fakeSwitch
	pixyd *fakepixyd.Daemon
	down  atomic.Bool // pixyd unreachable
	now   time.Time
	f     *Follower
}

const (
	interval = 3 * time.Second
	onDelay  = 5 * time.Second
	grace    = 30 * time.Second
)

func newRig(t *testing.T, on bool, mode string) *rig {
	t.Helper()
	r := &rig{t: t, sw: &fakeSwitch{on: on}, pixyd: fakepixyd.New(nil), now: time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC)}
	r.pixyd.SetMode(mode)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.down.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		r.pixyd.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	client, err := pixyd.New(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.f = New(r.sw, client, Options{Interval: interval, OnDelay: onDelay, Grace: grace, Now: func() time.Time { return r.now }})
	return r
}

// tick advances the clock by d and runs one poll.
func (r *rig) tick(d time.Duration) {
	r.now = r.now.Add(d)
	r.f.step(context.Background())
}

func (r *rig) wantMode(mode string) {
	r.t.Helper()
	if got := r.pixyd.Mode(); got != mode {
		r.t.Fatalf("pixyd mode %s, want %s (commands %v)", got, mode, r.pixyd.ModeCommands())
	}
}

func (r *rig) wantCommands(cmds ...string) {
	r.t.Helper()
	if got := r.pixyd.ModeCommands(); !slices.Equal(got, cmds) && !(len(got) == 0 && len(cmds) == 0) {
		r.t.Fatalf("mode commands %v, want %v", got, cmds)
	}
}

func TestStartupOffCoversTheLens(t *testing.T) {
	r := newRig(t, false, "idle")
	r.tick(0)
	r.wantMode("privacy")
	r.tick(interval)
	r.wantCommands("privacy")
}

// A bridge restart while the camera is on and open causes no privacy blip.
func TestStartupOnAndOpenSendsNothing(t *testing.T) {
	r := newRig(t, true, "idle")
	for range 5 {
		r.tick(interval)
	}
	r.wantCommands()
}

func TestStartupOnLeavesPrivacyAfterTheDelay(t *testing.T) {
	r := newRig(t, true, "privacy")
	r.tick(0)
	r.wantMode("privacy")
	r.tick(interval)
	r.wantMode("privacy") // 3 s < 5 s
	r.tick(interval)
	r.wantMode("idle")
	r.wantCommands("idle")
}

// Startup with Frigate unreadable: privacy at once, whatever pixyd's mode.
func TestStartupWithoutFrigateIsPrivacy(t *testing.T) {
	r := newRig(t, true, "idle")
	r.sw.err = errors.New("connection refused")
	r.tick(0)
	r.wantMode("privacy")
}

func TestSwitchOffAndOn(t *testing.T) {
	r := newRig(t, true, "idle")
	r.tick(0)
	r.sw.on = false
	r.tick(interval)
	r.wantMode("privacy") // immediately
	r.sw.on = true
	r.tick(interval)
	r.wantMode("privacy") // debounced: on for 0 s
	r.tick(interval)
	r.wantMode("privacy") // on for 3 s < 5 s
	r.tick(interval)
	r.wantMode("idle") // on for 6 s
	r.wantCommands("privacy", "idle")
}

// Flapping faster than OnDelay never opens the lens.
func TestFlappingNeverOpens(t *testing.T) {
	r := newRig(t, false, "privacy")
	r.tick(0)
	for i := range 10 {
		r.sw.on = i%2 == 0
		r.tick(interval)
		r.wantMode("privacy")
	}
	r.wantCommands()
}

func TestFrigateUnreachable(t *testing.T) {
	r := newRig(t, true, "idle")
	r.tick(0)
	r.sw.err = errors.New("timeout")
	for elapsed := interval; elapsed < grace; elapsed += interval {
		r.tick(interval)
		r.wantMode("idle") // the last answer is trusted for Grace
	}
	r.tick(interval)
	r.wantMode("privacy")
	// Frigate is back and says on: the lens opens again after the delay.
	r.sw.err = nil
	r.tick(interval)
	r.tick(interval)
	r.wantMode("privacy")
	r.tick(interval)
	r.wantMode("idle")
}

func TestNoSuchCameraIsPrivacy(t *testing.T) {
	r := newRig(t, true, "idle")
	r.tick(0)
	r.sw.err = fmt.Errorf("%w: %q", frigate.ErrNoCamera, "pixy")
	r.tick(interval)
	r.wantMode("privacy")
}

// The lens opened outside the bridge while the camera is off in Frigate is
// covered again on the next poll.
func TestOffIsEnforced(t *testing.T) {
	r := newRig(t, false, "idle")
	r.tick(0)
	r.wantMode("privacy")
	r.pixyd.SetMode("tracking")
	r.tick(interval)
	r.wantMode("privacy")
}

// Privacy set outside the bridge while the camera is on is respected until
// the switch is turned off and on again.
func TestLocalPrivacyRespectedWhileOn(t *testing.T) {
	r := newRig(t, true, "idle")
	r.tick(0)
	r.pixyd.SetMode("privacy")
	for range 5 {
		r.tick(interval)
		r.wantMode("privacy")
	}
	r.sw.on = false
	r.tick(interval)
	r.sw.on = true
	for range 3 {
		r.tick(interval)
	}
	r.wantMode("idle")
}

func TestTrackingLeftAloneWhileOn(t *testing.T) {
	r := newRig(t, true, "tracking")
	for range 4 {
		r.tick(interval)
	}
	r.wantMode("tracking")
	r.wantCommands()
}

// pixyd restarting (unreachable, then back in privacy) while the camera is
// on: the lens is opened again.
func TestPixydRestart(t *testing.T) {
	r := newRig(t, true, "idle")
	r.tick(0)
	r.down.Store(true)
	r.tick(interval)
	r.tick(interval)
	r.pixyd.SetMode("privacy") // the restarted daemon's mode
	r.down.Store(false)
	r.tick(interval)
	r.wantMode("idle")
}

// While the camera is unplugged, pixyd refuses mode writes; the follower
// writes once the camera is back.
func TestCameraUnplugged(t *testing.T) {
	r := newRig(t, true, "idle")
	r.tick(0)
	r.pixyd.SetOnline(false)
	r.sw.on = false
	r.tick(interval)
	r.wantMode("idle") // pixyd keeps its intent while offline
	r.pixyd.SetOnline(true)
	r.tick(interval)
	r.wantMode("privacy")

	// The other way round: switched on while unplugged.
	r.pixyd.SetOnline(false)
	r.sw.on = true
	r.tick(interval)
	r.tick(interval)
	r.wantMode("privacy")
	r.pixyd.SetOnline(true)
	r.tick(interval)
	r.wantMode("idle")
}

func TestRunStopsWithTheContext(t *testing.T) {
	r := newRig(t, false, "idle")
	r.f.opts.Interval = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.f.Run(ctx); close(done) }()
	deadline := time.Now().Add(3 * time.Second)
	for r.pixyd.Mode() != "privacy" {
		if time.Now().After(deadline) {
			t.Fatal("Run did not cover the lens")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop")
	}
}

// End to end with the real Frigate client and a client-credentials token
// endpoint: when the token endpoint fails and the proxy refuses the token
// (302 to its login page), Frigate is unreadable, and after Grace the camera
// goes into privacy.
func TestTokenFailureLeadsToPrivacyAfterGrace(t *testing.T) {
	var tokenDown, revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/token/":
			if tokenDown.Load() {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"access_token":"jwt-1","token_type":"Bearer","expires_in":3600}`))
		case "/api/config":
			if revoked.Load() || req.Header.Get("Authorization") != "Bearer jwt-1" {
				http.Redirect(w, req, "https://auth.example/flows/login", http.StatusFound)
				return
			}
			w.Write([]byte(`{"cameras":{"pixy":{"enabled":true}}}`))
		}
	}))
	defer srv.Close()
	pw := t.TempDir() + "/app-password"
	if err := os.WriteFile(pw, []byte("app-pw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fc, err := frigate.New(srv.URL, "pixy", frigate.Auth{Mode: frigate.AuthClientCredentials, TokenURL: srv.URL + "/token/",
		ClientID: "c", User: "frigate-pixy-bridge", PasswordFile: pw}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, true, "idle")
	r.f.sw = fc
	r.tick(0)
	r.wantMode("idle")
	tokenDown.Store(true)
	revoked.Store(true)
	for elapsed := interval; elapsed < grace; elapsed += interval {
		r.tick(interval)
		r.wantMode("idle")
	}
	r.tick(interval)
	r.wantMode("privacy")
	// The token endpoint is back: a new token, the camera reads on again,
	// and the lens opens after the on-delay.
	tokenDown.Store(false)
	revoked.Store(false)
	time.Sleep(1100 * time.Millisecond) // the token fetch backoff runs on real time
	for range 3 {
		r.tick(interval)
	}
	r.wantMode("idle")
}

func (r *rig) gestureOffs() int {
	n := 0
	for _, c := range r.pixyd.GestureCommands() {
		if c == "gesture-off" {
			n++
		}
	}
	return n
}

// Privacy switches hand-gesture control off too, and reads it back.
func TestPrivacySwitchesGestureOff(t *testing.T) {
	r := newRig(t, true, "idle")
	r.pixyd.SetGesture(true)
	r.tick(0)
	r.tick(onDelay)
	if !r.pixyd.Gesture() || r.gestureOffs() != 0 {
		t.Fatal("gesture control touched while the camera is on in Frigate")
	}
	r.sw.on = false
	r.tick(interval)
	r.wantMode("privacy")
	if r.pixyd.Gesture() || r.gestureOffs() != 1 || r.pixyd.Syncs() != 1 {
		t.Fatalf("gesture %v, %d gesture-off, %d syncs", r.pixyd.Gesture(), r.gestureOffs(), r.pixyd.Syncs())
	}
	r.tick(interval)
	if r.gestureOffs() != 1 {
		t.Errorf("%d gesture-off while already off", r.gestureOffs())
	}
	// Switched on in pixyd's UI while in privacy: switched off again.
	r.pixyd.SetGesture(true)
	r.tick(interval)
	if r.pixyd.Gesture() || r.gestureOffs() != 2 {
		t.Errorf("gesture %v after %d gesture-off", r.pixyd.Gesture(), r.gestureOffs())
	}
}

// The real firmware ignores gesture-off: logged once, not retried every
// poll, retried after the switch went on and off again. Privacy holds.
func TestPrivacyGestureOffIgnored(t *testing.T) {
	var logs strings.Builder
	r := newRig(t, false, "idle")
	r.f.opts.Log = slog.New(slog.NewTextHandler(&logs, nil))
	r.pixyd.SetGesture(true)
	r.pixyd.SetIgnoreGestureWrites(true)
	for range 5 {
		r.tick(interval)
	}
	r.wantMode("privacy")
	if !r.pixyd.Gesture() || r.gestureOffs() != 1 {
		t.Fatalf("gesture %v, %d gesture-off, want one try", r.pixyd.Gesture(), r.gestureOffs())
	}
	if n := strings.Count(logs.String(), "did not accept gesture-off"); n != 1 {
		t.Errorf("%d warnings: %s", n, logs.String())
	}
	r.sw.on = true
	r.tick(interval)
	r.sw.on = false
	r.tick(interval)
	if r.gestureOffs() != 2 {
		t.Errorf("%d gesture-off after off-on-off, want 2", r.gestureOffs())
	}
}

func TestGestureLeftAloneWhileOffline(t *testing.T) {
	r := newRig(t, false, "privacy")
	r.pixyd.SetGesture(true)
	r.pixyd.SetOnline(false)
	r.tick(interval)
	r.tick(interval)
	if r.gestureOffs() != 0 {
		t.Errorf("%d gesture-off while offline", r.gestureOffs())
	}
	r.pixyd.SetOnline(true)
	r.tick(interval)
	if r.pixyd.Gesture() {
		t.Error("gesture control still on after the camera came back")
	}
}
