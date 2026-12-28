package onvif

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/wsse"
)

func newGestureBridge(t *testing.T, mutate func(*Options)) *testBridge {
	return newTestBridge(t, func(o *Options) {
		o.PTZ = fastPTZ
		o.GesturePresets = GesturePresets{Enabled: true, On: DefaultGestureOnPreset, Off: DefaultGestureOffPreset}
		if mutate != nil {
			mutate(o)
		}
	})
}

func gotoPresetReq(token string) string {
	return `<tptz:GotoPreset>` + profile + `<tptz:PresetToken>` + token + `</tptz:PresetToken></tptz:GotoPreset>`
}

func (b *testBridge) gestureCommands() string { return strings.Join(b.pixyd.GestureCommands(), ",") }

func TestGesturePresetsOffByDefault(t *testing.T) {
	b := newPTZBridge(t)
	if body := b.call(PTZPath, `<tptz:GetPresets>`+profile+`</tptz:GetPresets>`).ok(t); strings.Contains(body, "gesture") {
		t.Errorf("gesture presets listed while off: %s", body)
	}
	b.call(PTZPath, gotoPresetReq("gesture-on")).fault(t, 400, "ter:NoToken")
	if got := b.gestureCommands(); got != "" {
		t.Errorf("gesture commands %s", got)
	}
}

func TestGesturePresetsListed(t *testing.T) {
	b := newGestureBridge(t, nil)
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetName>door</tptz:PresetName></tptz:SetPreset>`).ok(t)
	body := b.call(PTZPath, `<tptz:GetPresets>`+profile+`</tptz:GetPresets>`).ok(t)
	inOrder(t, body,
		`<tptz:Preset token="door"><tt:Name>door</tt:Name><tt:PTZPosition>`,
		`<tptz:Preset token="gesture-on"><tt:Name>gesture-on</tt:Name></tptz:Preset>`,
		`<tptz:Preset token="gesture-off"><tt:Name>gesture-off</tt:Name></tptz:Preset>`)
}

// GotoPreset on the pseudo-presets switches gesture control and moves
// nothing; while it is on, the PTZ guard refuses moves.
func TestGesturePresetsSwitch(t *testing.T) {
	b := newGestureBridge(t, nil)
	b.call(PTZPath, gotoPresetReq("gesture-on")).ok(t)
	if !b.pixyd.Gesture() {
		t.Fatal("gesture control not on")
	}
	b.call(PTZPath, `<tptz:RelativeMove>`+profile+`<tptz:Translation><tt:PanTilt x="0.1" y="0"/></tptz:Translation></tptz:RelativeMove>`).
		fault(t, 500, "ter:NotPossible")
	b.call(PTZPath, `<tptz:GotoHomePosition>`+profile+`</tptz:GotoHomePosition>`).fault(t, 500, "ter:NotPossible")
	// Switching it on again is harmless.
	b.call(PTZPath, gotoPresetReq("gesture-on")).ok(t)
	b.call(PTZPath, gotoPresetReq("gesture-off")).ok(t)
	if b.pixyd.Gesture() {
		t.Fatal("gesture control still on")
	}
	if got := b.gestureCommands(); got != "gesture-on,gesture-on,gesture-off" {
		t.Errorf("gesture commands %s", got)
	}
	if m := b.pixyd.Moves(); len(m) != 0 {
		t.Errorf("moves before gesture-off: %v", m)
	}
	// GotoHomePosition works as before once gesture control is off.
	b.pixyd.SetPosition(40, 10, 120)
	b.call(PTZPath, `<tptz:GotoHomePosition>`+profile+`</tptz:GotoHomePosition>`).ok(t)
	if pan, tilt, zoom := b.pixyd.Position(); pan != 0 || tilt != 0 || zoom != 100 {
		t.Errorf("home: %d %d %d", pan, tilt, zoom)
	}
}

// gesture-on is refused in privacy mode (what a gesture does there is not
// documented); gesture-off is always allowed while the camera is online.
func TestGesturePresetsSafety(t *testing.T) {
	b := newGestureBridge(t, nil)
	b.pixyd.SetMode("privacy")
	b.call(PTZPath, gotoPresetReq("gesture-on")).fault(t, 500, "ter:NotPossible")
	if got := b.gestureCommands(); got != "" {
		t.Fatalf("gesture-on reached pixyd in privacy: %s", got)
	}
	b.pixyd.SetGesture(true) // switched on before privacy, e.g. from pixyd's UI
	b.call(PTZPath, gotoPresetReq("gesture-off")).ok(t)
	if b.pixyd.Gesture() {
		t.Error("gesture-off refused in privacy")
	}
	if b.pixyd.Mode() != "privacy" {
		t.Errorf("mode changed to %s", b.pixyd.Mode())
	}

	b.pixyd.SetMode("tracking")
	b.call(PTZPath, gotoPresetReq("gesture-on")).ok(t)

	b.pixyd.SetOnline(false)
	b.call(PTZPath, gotoPresetReq("gesture-on")).fault(t, 500, "ter:NotPossible")
	b.call(PTZPath, gotoPresetReq("gesture-off")).fault(t, 500, "ter:NotPossible")
}

func TestGesturePresetsCannotBeSavedOrRemoved(t *testing.T) {
	b := newGestureBridge(t, func(o *Options) { o.GesturePresets.On = "preset1" })
	for _, req := range []string{
		`<tptz:SetPreset>` + profile + `<tptz:PresetName>preset1</tptz:PresetName></tptz:SetPreset>`,
		`<tptz:SetPreset>` + profile + `<tptz:PresetToken>gesture-off</tptz:PresetToken></tptz:SetPreset>`,
		`<tptz:RemovePreset>` + profile + `<tptz:PresetToken>gesture-off</tptz:PresetToken></tptz:RemovePreset>`,
	} {
		b.call(PTZPath, req).fault(t, 500, "ter:NotPossible")
	}
	// A generated name skips the gesture presets' names.
	contains(t, b.call(PTZPath, `<tptz:SetPreset>`+profile+`</tptz:SetPreset>`).ok(t), "<tptz:PresetToken>preset2</tptz:PresetToken>")
}

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *logBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// A pixyd preset with a gesture preset's name is hidden, with a warning
// logged once; GotoPreset on the name switches gesture control.
func TestGesturePresetShadowsPixydPreset(t *testing.T) {
	var logs logBuffer
	b := newGestureBridge(t, func(o *Options) { o.Log = slog.New(slog.NewTextHandler(&logs, nil)) })
	b.pixyd.SetPosition(30, 0, 100)
	if _, err := b.srv.opts.Pixyd.SavePreset(context.Background(), "gesture-on"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		body := b.call(PTZPath, `<tptz:GetPresets>`+profile+`</tptz:GetPresets>`).ok(t)
		if n := strings.Count(body, `token="gesture-on"`); n != 1 || strings.Contains(body, "PTZPosition") {
			t.Fatalf("gesture-on listed %d times: %s", n, body)
		}
	}
	if n := strings.Count(logs.String(), "hidden from ONVIF clients"); n != 1 {
		t.Errorf("%d warnings, want 1: %s", n, logs.String())
	}
	b.pixyd.SetPosition(0, 0, 100)
	b.call(PTZPath, gotoPresetReq("gesture-on")).ok(t)
	if pan, _, _ := b.pixyd.Position(); pan != 0 || b.gestureCommands() != "gesture-on" {
		t.Errorf("pan %d, gesture commands %s", pan, b.gestureCommands())
	}
}

func TestGesturePresetsValidated(t *testing.T) {
	creds := wsse.Credentials{Username: testUser, Password: testPassword}
	for name, g := range map[string]GesturePresets{
		"same names":   {Enabled: true, On: "g", Off: "g"},
		"empty name":   {Enabled: true, On: "", Off: "g"},
		"invalid name": {Enabled: true, On: "two words", Off: "g"},
	} {
		_, err := New(Options{Credentials: creds, GesturePresets: g})
		if err == nil || !strings.Contains(err.Error(), "gesture") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := New(Options{Credentials: creds, GesturePresets: GesturePresets{On: "g", Off: "g"}}); err != nil {
		t.Errorf("disabled presets validated: %v", err)
	}
}

// The firmware can ignore pixyd's gesture write (seen with gesture-off on a
// real PIXY). The bridge re-syncs after each write and reports a fault when
// the camera did not take the setting.
func TestGesturePresetNotAccepted(t *testing.T) {
	var logs logBuffer
	b := newGestureBridge(t, func(o *Options) { o.Log = slog.New(slog.NewTextHandler(&logs, nil)) })
	b.call(PTZPath, gotoPresetReq("gesture-on")).ok(t)
	if n := b.pixyd.Syncs(); n != 1 {
		t.Errorf("%d syncs after gesture-on, want 1", n)
	}

	b.pixyd.SetIgnoreGestureWrites(true)
	r := b.call(PTZPath, gotoPresetReq("gesture-off"))
	r.fault(t, 500, "ter:NotPossible")
	contains(t, r.body, "camera did not accept gesture-off")
	contains(t, logs.String(), "the camera did not accept gesture-off")
	// pixyd now believes the camera: gesture control is on, moves are refused.
	if !b.pixyd.Gesture() {
		t.Error("pixyd believes gesture control is off after sync")
	}
	b.call(PTZPath, `<tptz:RelativeMove>`+profile+`<tptz:Translation><tt:PanTilt x="0.1" y="0"/></tptz:Translation></tptz:RelativeMove>`).
		fault(t, 500, "ter:NotPossible")

	// The camera takes writes again: gesture-off works.
	b.pixyd.SetIgnoreGestureWrites(false)
	b.call(PTZPath, gotoPresetReq("gesture-off")).ok(t)
	if b.pixyd.Gesture() {
		t.Error("gesture control still on")
	}

	// An ignored gesture-on is reported the same way.
	b.pixyd.SetIgnoreGestureWrites(true)
	r = b.call(PTZPath, gotoPresetReq("gesture-on"))
	r.fault(t, 500, "ter:NotPossible")
	contains(t, r.body, "camera did not accept gesture-on")
	if b.pixyd.Gesture() {
		t.Error("pixyd believes gesture control is on")
	}
}
