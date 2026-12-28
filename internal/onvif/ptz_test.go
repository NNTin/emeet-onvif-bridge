package onvif

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// fastPTZ makes continuous moves quick enough for tests.
var fastPTZ = PTZOptions{
	PanSpeed: 600, TiltSpeed: 600, ZoomSpeed: 200,
	Settle: time.Millisecond, Tick: 5 * time.Millisecond,
}

func newPTZBridge(t *testing.T) *testBridge {
	return newTestBridge(t, func(o *Options) { o.PTZ = fastPTZ })
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

const profile = `<tptz:ProfileToken>profile_1</tptz:ProfileToken>`

func TestMapping(t *testing.T) {
	g := toGeneric(pixyd.Position{Pan: 150, Tilt: -45, Zoom: 125})
	if g.X != 1 || g.Y != -0.5 || g.Z != 0.5 {
		t.Errorf("toGeneric: %+v", g)
	}
	for _, c := range []struct {
		y    float64
		want int
	}{{1, 90}, {0, 0}, {-0.5, -45}, {tiltYMinRounded, pixyd.TiltSafeMin}, {-1, pixyd.TiltSafeMin}} {
		if got := tiltFromGeneric(c.y); got != c.want {
			t.Errorf("tiltFromGeneric(%v) = %d, want %d", c.y, got, c.want)
		}
	}
	if got := panFromGeneric(-1); got != -150 {
		t.Errorf("panFromGeneric(-1) = %d", got)
	}
	if got := zoomFromGeneric(1); got != 150 {
		t.Errorf("zoomFromGeneric(1) = %d", got)
	}
	// Relative moves clamp at the ends, and never below the safe tilt.
	got := relativeTarget(pixyd.Position{Pan: 140, Tilt: -80, Zoom: 145}, 0.5, -0.5, 0.5)
	if got != (pixyd.Position{Pan: 150, Tilt: pixyd.TiltSafeMin, Zoom: 150}) {
		t.Errorf("relativeTarget: %+v", got)
	}
	if got := safePosition(pixyd.Position{Tilt: -90, Zoom: 90}); got.Tilt != pixyd.TiltSafeMin || got.Zoom != 100 {
		t.Errorf("safePosition: %+v", got)
	}
}

func TestDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"PT1S": time.Second, "PT0.5S": 500 * time.Millisecond, "PT1M": time.Minute, "PT1H2M3S": time.Hour + 2*time.Minute + 3*time.Second,
	} {
		if got, err := parseDuration(in); err != nil || got != want {
			t.Errorf("parseDuration(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "P", "PT", "1S", "P1D", "PT-1S"} {
		if _, err := parseDuration(in); err == nil {
			t.Errorf("parseDuration(%q) accepted", in)
		}
	}
	if got := xsDuration(10 * time.Second); got != "PT10S" {
		t.Errorf("xsDuration = %s", got)
	}
}

// inOrder checks that the parts appear in this order.
func inOrder(t *testing.T, body string, parts ...string) {
	t.Helper()
	at := 0
	for _, p := range parts {
		i := strings.Index(body[at:], p)
		if i < 0 {
			t.Errorf("%q missing or out of order:\n%s", p, body)
			return
		}
		at += i + len(p)
	}
}

func TestPTZConfigurationInProfile(t *testing.T) {
	b := newPTZBridge(t)
	body := b.call(MediaPath, `<trt:GetProfiles/>`).ok(t)
	inOrder(t, body,
		"<tt:VideoEncoderConfiguration", `<tt:PTZConfiguration token="ptz_config_1">`,
		"<tt:NodeToken>ptz_node_1</tt:NodeToken>",
		"<tt:DefaultAbsolutePantTiltPositionSpace>"+SpacePanTiltPosition,
		"<tt:DefaultAbsoluteZoomPositionSpace>"+SpaceZoomPosition,
		"<tt:DefaultRelativePanTiltTranslationSpace>"+SpacePanTiltTranslation,
		"<tt:DefaultRelativeZoomTranslationSpace>"+SpaceZoomTranslation,
		"<tt:DefaultContinuousPanTiltVelocitySpace>"+SpacePanTiltVelocity,
		"<tt:DefaultContinuousZoomVelocitySpace>"+SpaceZoomVelocity,
		"<tt:DefaultPTZSpeed>", "<tt:DefaultPTZTimeout>PT10S</tt:DefaultPTZTimeout>",
		"<tt:PanTiltLimits>", "<tt:Min>-0.9333</tt:Min>", "<tt:ZoomLimits>",
	)
	conf := b.call(PTZPath, `<tptz:GetConfigurations/>`).ok(t)
	contains(t, conf, `<tptz:PTZConfiguration token="ptz_config_1">`)
	b.call(PTZPath, `<tptz:GetConfiguration><tptz:PTZConfigurationToken>x</tptz:PTZConfigurationToken></tptz:GetConfiguration>`).
		fault(t, 400, "ter:NoConfig")
}

func TestPTZDescriptions(t *testing.T) {
	b := newPTZBridge(t)
	contains(t, b.call(PTZPath, `<tptz:GetServiceCapabilities/>`).ok(t), `MoveStatus="true"`, `StatusPosition="true"`)
	nodes := b.call(PTZPath, `<tptz:GetNodes/>`).ok(t)
	inOrder(t, nodes, `<tptz:PTZNode token="ptz_node_1" FixedHomePosition="true">`, "<tt:Name>", "<tt:SupportedPTZSpaces>",
		"<tt:AbsolutePanTiltPositionSpace>", "<tt:AbsoluteZoomPositionSpace>",
		"<tt:RelativePanTiltTranslationSpace>", "<tt:RelativeZoomTranslationSpace>",
		"<tt:ContinuousPanTiltVelocitySpace>", "<tt:ContinuousZoomVelocitySpace>",
		"<tt:PanTiltSpeedSpace>", "<tt:ZoomSpeedSpace>",
		"<tt:MaximumNumberOfPresets>16</tt:MaximumNumberOfPresets>", "<tt:HomeSupported>true</tt:HomeSupported>")
	contains(t, b.call(PTZPath, `<tptz:GetNode><tptz:NodeToken>ptz_node_1</tptz:NodeToken></tptz:GetNode>`).ok(t), "<tptz:PTZNode")
	b.call(PTZPath, `<tptz:GetNode><tptz:NodeToken>x</tptz:NodeToken></tptz:GetNode>`).fault(t, 400, "ter:NoEntity")
	opts := b.call(PTZPath, `<tptz:GetConfigurationOptions><tptz:ConfigurationToken>ptz_config_1</tptz:ConfigurationToken></tptz:GetConfigurationOptions>`).ok(t)
	inOrder(t, opts, "<tt:Spaces>", "<tt:ContinuousPanTiltVelocitySpace>", "</tt:Spaces>", "<tt:PTZTimeout><tt:Min>PT1S</tt:Min><tt:Max>PT60S</tt:Max>")
	contains(t, b.call(DevicePath, `<tds:GetScopes/>`).ok(t), "onvif://www.onvif.org/type/ptz")
	contains(t, b.call(DevicePath, `<tds:GetServices><tds:IncludeCapability>true</tds:IncludeCapability></tds:GetServices>`).ok(t),
		"http://"+b.host+PTZPath)
}

func TestNoPTZWithoutCamera(t *testing.T) {
	b := newTestBridge(t, func(o *Options) { o.Pixyd = nil })
	if body := b.call(MediaPath, `<trt:GetProfiles/>`).ok(t); strings.Contains(body, "PTZConfiguration") {
		t.Error("PTZ configuration without a camera")
	}
	if body := b.call(DevicePath, `<tds:GetCapabilities/>`).ok(t); strings.Contains(body, "<tt:PTZ>") {
		t.Error("PTZ capability without a camera")
	}
}

func TestGetStatus(t *testing.T) {
	b := newPTZBridge(t)
	b.pixyd.SetPosition(75, 45, 110)
	inOrder(t, b.call(PTZPath, `<tptz:GetStatus>`+profile+`</tptz:GetStatus>`).ok(t),
		"<tptz:PTZStatus><tt:Position>",
		`<tt:PanTilt x="0.5" y="0.5" space="`+SpacePanTiltPosition+`"/>`,
		`<tt:Zoom x="0.2" space="`+SpaceZoomPosition+`"/>`,
		"<tt:MoveStatus><tt:PanTilt>IDLE</tt:PanTilt><tt:Zoom>IDLE</tt:Zoom></tt:MoveStatus>",
		"<tt:UtcTime>")
	b.call(PTZPath, `<tptz:GetStatus><tptz:ProfileToken>x</tptz:ProfileToken></tptz:GetStatus>`).fault(t, 400, "ter:NoProfile")
}

func TestAbsoluteMove(t *testing.T) {
	b := newPTZBridge(t)
	// Frigate's absolute zoom: only Zoom.
	b.call(PTZPath, `<tptz:AbsoluteMove>`+profile+`<tptz:Position><tt:Zoom x="0.5"/></tptz:Position></tptz:AbsoluteMove>`).ok(t)
	b.call(PTZPath, `<tptz:AbsoluteMove>`+profile+`<tptz:Position><tt:PanTilt x="-1" y="-0.9333" space="`+SpacePanTiltPosition+`"/></tptz:Position></tptz:AbsoluteMove>`).ok(t)
	if got := strings.Join(b.pixyd.Moves(), ","); got != "zoom 125,pan -150,tilt -84" {
		t.Errorf("moves %s", got)
	}
	// Below the safe tilt, out of range and in a foreign space: refused.
	for _, pos := range []string{
		`<tt:PanTilt x="0" y="-0.95"/>`, `<tt:PanTilt x="1.5" y="0"/>`, `<tt:Zoom x="-0.1"/>`, `<tt:PanTilt x="nan" y="0"/>`,
		`<tt:PanTilt x="0" y="0" space="http://www.onvif.org/ver10/tptz/PanTiltSpaces/SphericalPositionSpaceDegrees"/>`,
	} {
		b.call(PTZPath, `<tptz:AbsoluteMove>`+profile+`<tptz:Position>`+pos+`</tptz:Position></tptz:AbsoluteMove>`).fault(t, 400, "ter:InvalidPosition")
	}
	if n := len(b.pixyd.Moves()); n != 3 {
		t.Errorf("refused moves reached the camera: %v", b.pixyd.Moves())
	}
	contains(t, b.call(PTZPath, `<tptz:GetStatus>`+profile+`</tptz:GetStatus>`).ok(t), "<tt:PanTilt>MOVING</tt:PanTilt>")
}

func TestRelativeMove(t *testing.T) {
	b := newPTZBridge(t)
	b.pixyd.SetPosition(0, -60, 100)
	b.call(PTZPath, `<tptz:RelativeMove>`+profile+`<tptz:Translation><tt:PanTilt x="0.1" y="-1"/><tt:Zoom x="0.2"/></tptz:Translation></tptz:RelativeMove>`).ok(t)
	if got := strings.Join(b.pixyd.Moves(), ","); got != "pan 15,tilt -84,zoom 110" {
		t.Errorf("moves %s", got)
	}
	b.call(PTZPath, `<tptz:RelativeMove>`+profile+`<tptz:Translation><tt:PanTilt x="2" y="0"/></tptz:Translation></tptz:RelativeMove>`).
		fault(t, 400, "ter:InvalidTranslation")
}

func TestContinuousMoveAndStop(t *testing.T) {
	b := newPTZBridge(t)
	// Frigate's UI: ContinuousMove at 0.5, then Stop.
	b.call(PTZPath, `<tptz:ContinuousMove>`+profile+`<tptz:Velocity><tt:PanTilt x="0.5" y="0" space="`+SpacePanTiltVelocity+`"/></tptz:Velocity></tptz:ContinuousMove>`).ok(t)
	waitFor(t, "pan moves", func() bool { pan, _, _ := b.pixyd.Position(); return pan >= 10 })
	contains(t, b.call(PTZPath, `<tptz:GetStatus>`+profile+`</tptz:GetStatus>`).ok(t), "<tt:PanTilt>MOVING</tt:PanTilt>", "<tt:Zoom>IDLE</tt:Zoom>")
	b.call(PTZPath, `<tptz:Stop>`+profile+`<tptz:PanTilt>true</tptz:PanTilt><tptz:Zoom>true</tptz:Zoom></tptz:Stop>`).ok(t)
	waitFor(t, "idle", func() bool {
		return strings.Contains(b.call(PTZPath, `<tptz:GetStatus>`+profile+`</tptz:GetStatus>`).ok(t), "<tt:PanTilt>IDLE</tt:PanTilt>")
	})
	n := len(b.pixyd.Moves())
	time.Sleep(50 * time.Millisecond)
	if len(b.pixyd.Moves()) != n {
		t.Error("moves continued after Stop")
	}
	for _, m := range b.pixyd.Moves() {
		if !strings.HasPrefix(m, "pan ") {
			t.Errorf("unexpected move %s", m)
		}
	}
}

func TestContinuousMoveEndsAtLimitAndTimeout(t *testing.T) {
	b := newPTZBridge(t)
	b.pixyd.SetPosition(0, -70, 100)
	// Tilt down stops at the safe limit by itself.
	b.call(PTZPath, `<tptz:ContinuousMove>`+profile+`<tptz:Velocity><tt:PanTilt x="0" y="-1"/></tptz:Velocity></tptz:ContinuousMove>`).ok(t)
	waitFor(t, "tilt limit", func() bool { _, tilt, _ := b.pixyd.Position(); return tilt == pixyd.TiltSafeMin })
	time.Sleep(30 * time.Millisecond)
	for _, m := range b.pixyd.Moves() {
		var v int
		if _, err := fmt.Sscanf(m, "tilt %d", &v); err == nil && v < pixyd.TiltSafeMin {
			t.Fatalf("tilt below the safe minimum: %s", m)
		}
	}
	// A timeout ends a move without Stop.
	b.call(PTZPath, `<tptz:ContinuousMove>`+profile+`<tptz:Velocity><tt:Zoom x="0.1"/></tptz:Velocity><tptz:Timeout>PT0.05S</tptz:Timeout></tptz:ContinuousMove>`).ok(t)
	waitFor(t, "zoom starts", func() bool { _, _, z := b.pixyd.Position(); return z > 100 })
	time.Sleep(100 * time.Millisecond)
	_, _, z1 := b.pixyd.Position()
	time.Sleep(50 * time.Millisecond)
	if _, _, z2 := b.pixyd.Position(); z2 != z1 || z1 >= 150 {
		t.Errorf("zoom still moving after the timeout: %d -> %d", z1, z2)
	}
	b.call(PTZPath, `<tptz:ContinuousMove>`+profile+`<tptz:Velocity><tt:Zoom x="0.1"/></tptz:Velocity><tptz:Timeout>soon</tptz:Timeout></tptz:ContinuousMove>`).
		fault(t, 400, "ter:TimeoutNotSupported")
	b.call(PTZPath, `<tptz:ContinuousMove>`+profile+`<tptz:Velocity><tt:Zoom x="1.5"/></tptz:Velocity></tptz:ContinuousMove>`).
		fault(t, 400, "ter:InvalidVelocity")
}

func TestPTZRefusedUnlessIdle(t *testing.T) {
	moves := map[string]string{
		"ContinuousMove":   `<tptz:ContinuousMove>` + profile + `<tptz:Velocity><tt:PanTilt x="0.5" y="0"/></tptz:Velocity></tptz:ContinuousMove>`,
		"AbsoluteMove":     `<tptz:AbsoluteMove>` + profile + `<tptz:Position><tt:Zoom x="0.5"/></tptz:Position></tptz:AbsoluteMove>`,
		"RelativeMove":     `<tptz:RelativeMove>` + profile + `<tptz:Translation><tt:PanTilt x="0.1" y="0"/></tptz:Translation></tptz:RelativeMove>`,
		"GotoPreset":       `<tptz:GotoPreset>` + profile + `<tptz:PresetToken>door</tptz:PresetToken></tptz:GotoPreset>`,
		"GotoHomePosition": `<tptz:GotoHomePosition>` + profile + `</tptz:GotoHomePosition>`,
	}
	for _, state := range []string{"privacy", "tracking", "offline", "gesture"} {
		t.Run(state, func(t *testing.T) {
			b := newPTZBridge(t)
			b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetName>door</tptz:PresetName></tptz:SetPreset>`).ok(t)
			switch state {
			case "offline":
				b.pixyd.SetOnline(false)
			case "gesture":
				b.pixyd.SetGesture(true)
			default:
				b.pixyd.SetMode(state)
			}
			for name, body := range moves {
				r := b.call(PTZPath, body)
				r.fault(t, 500, "ter:NotPossible")
				if !strings.Contains(r.body, state) {
					t.Errorf("%s: the reason does not name %s: %s", name, state, r.body)
				}
			}
			time.Sleep(20 * time.Millisecond)
			if m := b.pixyd.Moves(); len(m) != 0 {
				t.Errorf("moves reached the camera: %v", m)
			}
			// Reading and Stop still work.
			b.call(PTZPath, `<tptz:GetStatus>`+profile+`</tptz:GetStatus>`).ok(t)
			b.call(PTZPath, `<tptz:Stop>`+profile+`</tptz:Stop>`).ok(t)
		})
	}
}

func TestContinuousMoveStopsOnPrivacy(t *testing.T) {
	for _, mode := range []string{"privacy", "tracking", "gesture"} {
		t.Run(mode, func(t *testing.T) {
			b := newPTZBridge(t)
			b.call(PTZPath, `<tptz:ContinuousMove>`+profile+`<tptz:Velocity><tt:PanTilt x="0.1" y="0"/></tptz:Velocity></tptz:ContinuousMove>`).ok(t)
			waitFor(t, "pan moves", func() bool { return len(b.pixyd.Moves()) > 0 })
			// The camera switches mode (or gesture control comes on) during
			// a step: no step may follow.
			switched := make(chan struct{})
			var once sync.Once
			b.pixyd.OnMove(func() {
				if mode == "gesture" {
					b.pixyd.SetGestureLocked(true)
				} else {
					b.pixyd.SetModeLocked(mode)
				}
				once.Do(func() { close(switched) })
			})
			<-switched
			n := len(b.pixyd.Moves())
			time.Sleep(50 * time.Millisecond) // 10 ticks
			if m := b.pixyd.Moves(); len(m) != n {
				t.Errorf("steps after the switch to %s: %v", mode, m[n:])
			}
			contains(t, b.call(PTZPath, `<tptz:GetStatus>`+profile+`</tptz:GetStatus>`).ok(t), "<tt:PanTilt>IDLE</tt:PanTilt>")
		})
	}
}

// A ContinuousMove re-reads the position from emeet-pixyd instead of
// trusting the bridge's own state: the head may have been moved outside the
// bridge (gesture, the camera's tracking, a preset stored in the camera, a
// reconnect). TestContinuousRereadsWhileRunning covers a running move.
func TestContinuousMoveRereadsPosition(t *testing.T) {
	b := newPTZBridge(t)
	b.pixyd.SetPosition(-20, 0, 100)
	slowPan := `<tptz:ContinuousMove>` + profile + `<tptz:Velocity><tt:PanTilt x="0.05" y="0"/></tptz:Velocity></tptz:ContinuousMove>`
	b.call(PTZPath, slowPan).ok(t)
	waitFor(t, "pan moves", func() bool { pan, _, _ := b.pixyd.Position(); return pan > -20 })
	// Something else moves the head while the bridge's move runs.
	b.call(PTZPath, `<tptz:Stop>`+profile+`</tptz:Stop>`).ok(t)
	time.Sleep(20 * time.Millisecond)
	b.pixyd.SetPosition(100, 30, 100)
	n := len(b.pixyd.Moves())
	b.call(PTZPath, slowPan).ok(t)
	waitFor(t, "the next step", func() bool { return len(b.pixyd.Moves()) > n })
	// The first step continues from 100, not from the bridge's last pan.
	var pan int
	if _, err := fmt.Sscanf(b.pixyd.Moves()[n], "pan %d", &pan); err != nil || pan < 100 || pan > 105 {
		t.Errorf("first step after the outside move: %q, want a pan just above 100", b.pixyd.Moves()[n])
	}

	b.call(PTZPath, `<tptz:Stop>`+profile+`</tptz:Stop>`).ok(t)
}

func TestAbsoluteZoomSendsOnlyZoom(t *testing.T) {
	b := newPTZBridge(t)
	// Tilt outside the safe range (moved outside the bridge): an absolute
	// zoom must not clamp and re-send it, and a pan-only relative move
	// must not touch tilt.
	b.pixyd.SetPosition(10, -88, 100)
	b.call(PTZPath, `<tptz:AbsoluteMove>`+profile+`<tptz:Position><tt:Zoom x="0.5"/></tptz:Position></tptz:AbsoluteMove>`).ok(t)
	b.call(PTZPath, `<tptz:RelativeMove>`+profile+`<tptz:Translation><tt:PanTilt x="0.1" y="0"/></tptz:Translation></tptz:RelativeMove>`).ok(t)
	if got := strings.Join(b.pixyd.Moves(), ","); got != "zoom 125,pan 25" {
		t.Errorf("moves %s", got)
	}
}

func TestPresets(t *testing.T) {
	b := newPTZBridge(t)
	b.pixyd.SetPosition(-75, 45, 125)
	contains(t, b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetName>door</tptz:PresetName></tptz:SetPreset>`).ok(t),
		"<tptz:PresetToken>door</tptz:PresetToken>")
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetName>door</tptz:PresetName></tptz:SetPreset>`).fault(t, 400, "ter:PresetExist")
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetName>two words</tptz:PresetName></tptz:SetPreset>`).fault(t, 400, "ter:InvalidPresetName")
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetToken>nope</tptz:PresetToken></tptz:SetPreset>`).fault(t, 400, "ter:NoToken")
	// Overwrite by token, and a generated name.
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetToken>door</tptz:PresetToken></tptz:SetPreset>`).ok(t)
	contains(t, b.call(PTZPath, `<tptz:SetPreset>`+profile+`</tptz:SetPreset>`).ok(t), "<tptz:PresetToken>preset1</tptz:PresetToken>")

	inOrder(t, b.call(PTZPath, `<tptz:GetPresets>`+profile+`</tptz:GetPresets>`).ok(t),
		`<tptz:Preset token="door"><tt:Name>door</tt:Name><tt:PTZPosition>`,
		`<tt:PanTilt x="-0.5" y="0.5"`, `<tt:Zoom x="0.5"`,
		`<tptz:Preset token="preset1">`)

	b.pixyd.SetPosition(0, 0, 100)
	b.call(PTZPath, `<tptz:GotoPreset>`+profile+`<tptz:PresetToken>door</tptz:PresetToken></tptz:GotoPreset>`).ok(t)
	if pan, tilt, zoom := b.pixyd.Position(); pan != -75 || tilt != 45 || zoom != 125 {
		t.Errorf("after GotoPreset: %d %d %d", pan, tilt, zoom)
	}
	contains(t, b.call(PTZPath, `<tptz:GetStatus>`+profile+`</tptz:GetStatus>`).ok(t), "<tt:PanTilt>MOVING</tt:PanTilt>")
	b.call(PTZPath, `<tptz:GotoPreset>`+profile+`<tptz:PresetToken>nope</tptz:PresetToken></tptz:GotoPreset>`).fault(t, 400, "ter:NoToken")

	b.call(PTZPath, `<tptz:RemovePreset>`+profile+`<tptz:PresetToken>door</tptz:PresetToken></tptz:RemovePreset>`).ok(t)
	b.call(PTZPath, `<tptz:RemovePreset>`+profile+`<tptz:PresetToken>door</tptz:PresetToken></tptz:RemovePreset>`).fault(t, 400, "ter:NoToken")
	if body := b.call(PTZPath, `<tptz:GetPresets>`+profile+`</tptz:GetPresets>`).ok(t); strings.Contains(body, `token="door"`) {
		t.Error("removed preset still listed")
	}
}

func TestGotoPresetRefusesUnsafeTilt(t *testing.T) {
	b := newPTZBridge(t)
	// A preset saved outside the bridge, inside the tilt-down privacy trap.
	b.pixyd.SetPosition(0, -88, 100)
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetName>low</tptz:PresetName></tptz:SetPreset>`).ok(t)
	b.pixyd.SetPosition(0, 0, 100)
	b.call(PTZPath, `<tptz:GotoPreset>`+profile+`<tptz:PresetToken>low</tptz:PresetToken></tptz:GotoPreset>`).fault(t, 500, "ter:NotPossible")
	if m := b.pixyd.Moves(); len(m) != 0 {
		t.Errorf("moves reached the camera: %v", m)
	}
}

func TestContinuousTimeoutCapped(t *testing.T) {
	b := newPTZBridge(t)
	b.call(PTZPath, `<tptz:ContinuousMove>`+profile+`<tptz:Velocity><tt:PanTilt x="0" y="0"/></tptz:Velocity><tptz:Timeout>PT5H</tptz:Timeout></tptz:ContinuousMove>`).ok(t)
	b.srv.ptz.mover.mu.Lock()
	left := time.Until(b.srv.ptz.mover.deadline)
	b.srv.ptz.mover.mu.Unlock()
	if left > maxPTZTimeout {
		t.Errorf("deadline in %v", left)
	}
}

func TestTooManyPresets(t *testing.T) {
	b := newPTZBridge(t)
	for i := 0; i < 15; i++ {
		b.call(PTZPath, `<tptz:SetPreset>`+profile+`</tptz:SetPreset>`).ok(t)
	}
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetName>last</tptz:PresetName></tptz:SetPreset>`).ok(t)
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetName>more</tptz:PresetName></tptz:SetPreset>`).fault(t, 500, "ter:TooManyPresets")
	// Overwriting still works at the limit.
	b.call(PTZPath, `<tptz:SetPreset>`+profile+`<tptz:PresetToken>last</tptz:PresetToken></tptz:SetPreset>`).ok(t)
}

func TestHomePosition(t *testing.T) {
	b := newPTZBridge(t)
	b.pixyd.SetPosition(30, 20, 120)
	b.call(PTZPath, `<tptz:GotoHomePosition>`+profile+`</tptz:GotoHomePosition>`).ok(t)
	if pan, tilt, zoom := b.pixyd.Position(); pan != 0 || tilt != 0 || zoom != 100 {
		t.Errorf("after GotoHomePosition: %d %d %d", pan, tilt, zoom)
	}
	b.call(PTZPath, `<tptz:SetHomePosition>`+profile+`</tptz:SetHomePosition>`).fault(t, 500, "ter:CannotOverwriteHome")
}
