package onvif

import (
	"context"
	"errors"

	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/soap"
	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// Default gesture preset names.
const (
	DefaultGestureOnPreset  = "gesture-on"
	DefaultGestureOffPreset = "gesture-off"
)

// GesturePresets are two pseudo-presets that switch the camera's
// hand-gesture control, so that a client with only a preset menu (Frigate)
// can switch it. GetPresets lists them after emeet-pixyd's presets, with
// the name as the token and no position; GotoPreset on them calls pixyd's
// gesture-on or gesture-off instead of moving; SetPreset and RemovePreset
// refuse them. A pixyd preset with the same name is hidden (and a warning
// logged): the configured names win.
//
// Safety: gesture-off is always allowed (it only takes control away from
// hand gestures); it fails only while the camera is offline. gesture-on is
// refused unless pixyd reports the camera online and out of privacy mode:
// what the firmware's gestures do in privacy mode is not documented, and
// one could open the lens. While gesture control is on, the PTZ guard
// refuses moves, as before.
type GesturePresets struct {
	Enabled bool
	On, Off string // preset names (and tokens)
}

func (g GesturePresets) validate() error {
	if !g.Enabled {
		return nil
	}
	if err := pixyd.ValidPresetName(g.On); err != nil {
		return errors.New("onvif: gesture-on preset name: " + err.Error())
	}
	if err := pixyd.ValidPresetName(g.Off); err != nil {
		return errors.New("onvif: gesture-off preset name: " + err.Error())
	}
	if g.On == g.Off {
		return errors.New("onvif: the gesture-on and gesture-off presets need different names")
	}
	return nil
}

// is reports whether name is one of the gesture presets.
func (g GesturePresets) is(name string) bool {
	return g.Enabled && name != "" && (name == g.On || name == g.Off)
}

// names returns the gesture presets in listing order (none when disabled).
func (g GesturePresets) names() []string {
	if !g.Enabled {
		return nil
	}
	return []string{g.On, g.Off}
}

func gesturePresetNode(name string) soap.Node {
	// PTZPosition is optional in tt:PTZPreset; a switch has none.
	return soap.El("tptz:Preset", soap.Text("tt:Name", name)).Attr("token", name)
}

func errGesturePreset(name, what string) error {
	return errNotPossible(name + " switches gesture control; it is not a camera preset and cannot be " + what)
}

func (p *ptzService) warnShadowed(name string) {
	if _, seen := p.shadowed.LoadOrStore(name, true); !seen {
		p.srv.log.Warn("onvif: emeet-pixyd has a preset named like a gesture preset; it is hidden from ONVIF clients (rename it or choose other gesture preset names)",
			"preset", name)
	}
}

// switchGesture turns hand-gesture control on or off.
func (p *ptzService) switchGesture(ctx context.Context, on bool) (soap.Node, error) {
	if on {
		st, err := p.srv.opts.Pixyd.Status(ctx)
		switch {
		case err != nil:
			p.srv.log.Warn("onvif: emeet-pixyd status unavailable, refusing gesture-on", "error", err)
			return soap.Node{}, errNotPossible("emeet-pixyd is not reachable")
		case !st.Online || !st.Controllable:
			return soap.Node{}, errNotPossible("the camera is offline")
		case st.Mode == pixyd.ModePrivacy:
			return soap.Node{}, errNotPossible("the camera is in privacy mode; gesture control stays off")
		}
	}
	call, what := p.cam.DisableGesture, "off"
	if on {
		call, what = p.cam.EnableGesture, "on"
	}
	if _, err := call(ctx); err != nil {
		if pixyd.HasCode(err, "device.not_found") {
			return soap.Node{}, errNotPossible("the camera is offline")
		}
		return soap.Node{}, &soap.Fault{Receiver: true, Subcodes: []string{"ter:Action"}, Reason: "gesture control was not switched " + what + ": " + err.Error()}
	}
	p.srv.log.Info("onvif: gesture control switched through a preset", "gesture", what)
	return soap.El("tptz:GotoPresetResponse"), nil
}
