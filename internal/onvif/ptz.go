package onvif

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/soap"
	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// PTZPath is the PTZ service endpoint.
const PTZPath = "/onvif/ptz_service"

// maxPTZTimeout caps the Timeout of a continuous move.
const maxPTZTimeout = 60 * time.Second

// Tokens of the PTZ node and configuration.
const (
	PTZNodeToken   = "ptz_node_1"
	PTZConfigToken = "ptz_config_1"
)

// Camera is what the PTZ service needs from emeet-pixyd; *pixyd.Client
// implements it.
type Camera interface {
	StatusSource
	Position(ctx context.Context) (pixyd.Position, error)
	SetPan(ctx context.Context, pan int) (pixyd.MoveResult, error)
	SetTilt(ctx context.Context, tilt int) (pixyd.MoveResult, error)
	SetZoom(ctx context.Context, zoom int) (pixyd.MoveResult, error)
	Center(ctx context.Context) (pixyd.MoveResult, error)
	Presets(ctx context.Context) ([]pixyd.Preset, int, error)
	SavePreset(ctx context.Context, name string) (pixyd.MoveResult, error)
	LoadPreset(ctx context.Context, name string) (pixyd.MoveResult, error)
	DeletePreset(ctx context.Context, name string) (pixyd.MoveResult, error)
	EnableGesture(ctx context.Context) (pixyd.MoveResult, error)
	DisableGesture(ctx context.Context) (pixyd.MoveResult, error)
	Sync(ctx context.Context) (pixyd.MoveResult, error)
}

type ptzService struct {
	srv     *Server
	cam     Camera
	mover   *mover
	gesture GesturePresets
	// shadowed records pixyd presets hidden by a gesture preset of the
	// same name, so that the warning is logged once per name.
	shadowed sync.Map
}

func (s *Server) registerPTZ(cam Camera) {
	p := &ptzService{srv: s, cam: cam, gesture: s.opts.GesturePresets}
	p.mover = newMover(cam, s.opts.PTZ, s.log, s.now, p.guard)
	s.ptz = p
	s.services = append(s.services, service{
		namespace:           soap.NsTPTZ,
		path:                PTZPath,
		category:            "PTZ",
		capability:          func(c *call) soap.Node { return soap.El("tt:PTZ", soap.Text("tt:XAddr", c.serviceURL(PTZPath))) },
		serviceCapabilities: func(*call) soap.Node { return ptzServiceCapabilities() },
	})
	s.profileExtras = append(s.profileExtras, func() soap.Node { return p.configuration("tt:PTZConfiguration") })

	ns := soap.NsTPTZ
	s.handle(ns, "GetServiceCapabilities", false, func(*call) (soap.Node, error) {
		return soap.El("tptz:GetServiceCapabilitiesResponse", ptzServiceCapabilities()), nil
	})
	s.handle(ns, "GetNodes", false, func(*call) (soap.Node, error) {
		return soap.El("tptz:GetNodesResponse", p.node("tptz:PTZNode")), nil
	})
	s.handle(ns, "GetNode", false, p.getNode)
	s.handle(ns, "GetConfigurations", false, func(*call) (soap.Node, error) {
		return soap.El("tptz:GetConfigurationsResponse", p.configuration("tptz:PTZConfiguration")), nil
	})
	s.handle(ns, "GetConfiguration", false, p.getConfiguration)
	s.handle(ns, "GetConfigurationOptions", false, p.getConfigurationOptions)
	s.handle(ns, "GetStatus", false, p.getStatus)
	s.handle(ns, "ContinuousMove", false, p.continuousMove)
	s.handle(ns, "RelativeMove", false, p.relativeMove)
	s.handle(ns, "AbsoluteMove", false, p.absoluteMove)
	s.handle(ns, "Stop", false, p.stopMove)
	s.handle(ns, "GetPresets", false, p.getPresets)
	s.handle(ns, "SetPreset", false, p.setPreset)
	s.handle(ns, "GotoPreset", false, p.gotoPreset)
	s.handle(ns, "RemovePreset", false, p.removePreset)
	s.handle(ns, "GotoHomePosition", false, p.gotoHome)
	s.handle(ns, "SetHomePosition", false, func(*call) (soap.Node, error) {
		return soap.Node{}, &soap.Fault{Receiver: true, Subcodes: []string{"ter:Action", "ter:CannotOverwriteHome"},
			Reason: "the home position is fixed: the camera's center"}
	})
}

func ptzServiceCapabilities() soap.Node {
	return soap.El("tptz:Capabilities").
		Attr("EFlip", "false").Attr("Reverse", "false").Attr("GetCompatibleConfigurations", "false").
		Attr("MoveStatus", "true").Attr("StatusPosition", "true")
}

// --- descriptions -----------------------------------------------------------

func rangeNode(name string, lo, hi float64) soap.Node {
	return soap.El(name, soap.Float("tt:Min", lo), soap.Float("tt:Max", hi))
}

func space2D(name, uri string, xlo, xhi, ylo, yhi float64) soap.Node {
	return soap.El(name, soap.Text("tt:URI", uri), rangeNode("tt:XRange", xlo, xhi), rangeNode("tt:YRange", ylo, yhi))
}

func space1D(name, uri string, lo, hi float64) soap.Node {
	return soap.El(name, soap.Text("tt:URI", uri), rangeNode("tt:XRange", lo, hi))
}

// tiltYMinRounded is tiltYMin rounded down to four decimals, so a client
// sending the published minimum stays within the safe range.
var tiltYMinRounded = math.Ceil(tiltYMin*1e4) / 1e4

// spaces renders the supported PTZ spaces (tt:PTZSpaces content).
func spaces(name string) soap.Node {
	return soap.El(name,
		space2D("tt:AbsolutePanTiltPositionSpace", SpacePanTiltPosition, -1, 1, tiltYMinRounded, 1),
		space1D("tt:AbsoluteZoomPositionSpace", SpaceZoomPosition, 0, 1),
		space2D("tt:RelativePanTiltTranslationSpace", SpacePanTiltTranslation, -1, 1, -1, 1),
		space1D("tt:RelativeZoomTranslationSpace", SpaceZoomTranslation, -1, 1),
		space2D("tt:ContinuousPanTiltVelocitySpace", SpacePanTiltVelocity, -1, 1, -1, 1),
		space1D("tt:ContinuousZoomVelocitySpace", SpaceZoomVelocity, -1, 1),
		space1D("tt:PanTiltSpeedSpace", SpacePanTiltSpeed, 0, 1),
		space1D("tt:ZoomSpeedSpace", SpaceZoomSpeed, 0, 1),
	)
}

func (p *ptzService) configuration(name string) soap.Node {
	return soap.El(name,
		soap.Text("tt:Name", "PIXY PTZ"),
		soap.Int("tt:UseCount", 1),
		soap.Text("tt:NodeToken", PTZNodeToken),
		soap.Text("tt:DefaultAbsolutePantTiltPositionSpace", SpacePanTiltPosition),
		soap.Text("tt:DefaultAbsoluteZoomPositionSpace", SpaceZoomPosition),
		soap.Text("tt:DefaultRelativePanTiltTranslationSpace", SpacePanTiltTranslation),
		soap.Text("tt:DefaultRelativeZoomTranslationSpace", SpaceZoomTranslation),
		soap.Text("tt:DefaultContinuousPanTiltVelocitySpace", SpacePanTiltVelocity),
		soap.Text("tt:DefaultContinuousZoomVelocitySpace", SpaceZoomVelocity),
		soap.El("tt:DefaultPTZSpeed",
			soap.El("tt:PanTilt").Attr("x", "1").Attr("y", "1").Attr("space", SpacePanTiltSpeed),
			soap.El("tt:Zoom").Attr("x", "1").Attr("space", SpaceZoomSpeed),
		),
		soap.Text("tt:DefaultPTZTimeout", xsDuration(p.mover.opts.DefaultTimeout)),
		soap.El("tt:PanTiltLimits", space2D("tt:Range", SpacePanTiltPosition, -1, 1, tiltYMinRounded, 1)),
		soap.El("tt:ZoomLimits", space1D("tt:Range", SpaceZoomPosition, 0, 1)),
	).Attr("token", PTZConfigToken)
}

func (p *ptzService) node(name string) soap.Node {
	return soap.El(name,
		soap.Text("tt:Name", "PIXY gimbal"),
		spaces("tt:SupportedPTZSpaces"),
		soap.Int("tt:MaximumNumberOfPresets", 16),
		soap.Bool("tt:HomeSupported", true),
	).Attr("token", PTZNodeToken).Attr("FixedHomePosition", "true")
}

func (p *ptzService) getNode(c *call) (soap.Node, error) {
	var req struct {
		NodeToken string `xml:"http://www.onvif.org/ver20/ptz/wsdl NodeToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.NodeToken); t != PTZNodeToken {
		return soap.Node{}, soap.InvalidArgVal("ter:NoEntity", "no PTZ node with token "+t)
	}
	return soap.El("tptz:GetNodeResponse", p.node("tptz:PTZNode")), nil
}

func (p *ptzService) getConfiguration(c *call) (soap.Node, error) {
	var req struct {
		Token string `xml:"http://www.onvif.org/ver20/ptz/wsdl PTZConfigurationToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.Token); t != PTZConfigToken {
		return soap.Node{}, noConfig(t)
	}
	return soap.El("tptz:GetConfigurationResponse", p.configuration("tptz:PTZConfiguration")), nil
}

func (p *ptzService) getConfigurationOptions(c *call) (soap.Node, error) {
	var req struct {
		Token string `xml:"http://www.onvif.org/ver20/ptz/wsdl ConfigurationToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.Token); t != PTZConfigToken {
		return soap.Node{}, noConfig(t)
	}
	return soap.El("tptz:GetConfigurationOptionsResponse",
		soap.El("tptz:PTZConfigurationOptions",
			spaces("tt:Spaces"),
			soap.El("tt:PTZTimeout", soap.Text("tt:Min", "PT1S"), soap.Text("tt:Max", xsDuration(maxPTZTimeout))),
		),
	), nil
}

// --- status -----------------------------------------------------------------

func (p *ptzService) getStatus(c *call) (soap.Node, error) {
	if err := c.profileToken(); err != nil {
		return soap.Node{}, err
	}
	ctx, cancel := context.WithTimeout(c.ctx, 3*time.Second)
	defer cancel()
	status := soap.El("tptz:PTZStatus")
	pos, posErr := p.cam.Position(ctx)
	if posErr == nil {
		g := toGeneric(pos)
		status = status.Add(soap.El("tt:Position",
			soap.El("tt:PanTilt").Attr("x", fmtF(g.X)).Attr("y", fmtF(g.Y)).Attr("space", SpacePanTiltPosition),
			soap.El("tt:Zoom").Attr("x", fmtF(g.Z)).Attr("space", SpaceZoomPosition),
		))
	}
	pt, z := p.mover.moving()
	status = status.Add(soap.El("tt:MoveStatus", soap.Text("tt:PanTilt", moveStatus(pt)), soap.Text("tt:Zoom", moveStatus(z))))
	if posErr != nil {
		status = status.Add(soap.Text("tt:Error", "position unavailable: "+posErr.Error()))
	}
	status = status.Add(soap.Text("tt:UtcTime", p.srv.now().UTC().Format(time.RFC3339)))
	return soap.El("tptz:GetStatusResponse", status), nil
}

func moveStatus(moving bool) string {
	if moving {
		return "MOVING"
	}
	return "IDLE"
}

func fmtF(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// --- guard ------------------------------------------------------------------

// errNotPossible is the fault for a move the camera's state forbids.
func errNotPossible(reason string) error {
	return &soap.Fault{Receiver: true, Subcodes: []string{"ter:Action", "ter:NotPossible"}, Reason: reason}
}

// guard refuses camera moves unless emeet-pixyd reports the camera online,
// controllable and idle: never in privacy mode (moving can uncover the lens),
// never while the firmware tracks (it owns the motors then) and never while
// gesture control is on (a hand gesture can move the head at any time). It
// runs before every move and before every continuous-move step.
func (p *ptzService) guard(ctx context.Context) error {
	st, err := p.srv.opts.Pixyd.Status(ctx)
	if err != nil {
		p.srv.log.Warn("onvif: emeet-pixyd status unavailable, refusing PTZ", "error", err)
		return errNotPossible("emeet-pixyd is not reachable")
	}
	switch {
	case !st.Online || !st.Controllable:
		return errNotPossible("the camera is offline")
	case st.Mode == pixyd.ModePrivacy:
		return errNotPossible("the camera is in privacy mode; PTZ is refused")
	case st.Mode == pixyd.ModeTracking:
		return errNotPossible("the camera is tracking; PTZ is refused")
	case st.Mode != pixyd.ModeIdle:
		return errNotPossible("the camera is in mode " + string(st.Mode) + "; PTZ is refused")
	case st.Gesture:
		return errNotPossible("gesture control is on; PTZ is refused")
	}
	return nil
}

// cameraError maps an emeet-pixyd failure to a fault.
func cameraError(err error) error {
	if errors.Is(err, pixyd.ErrInvalidArgument) {
		return soap.InvalidArgVal("ter:InvalidPosition", err.Error())
	}
	return &soap.Fault{Receiver: true, Subcodes: []string{"ter:Action"}, Reason: "the camera did not move: " + err.Error()}
}

// --- requests ---------------------------------------------------------------

type vector2D struct {
	X     string `xml:"x,attr"`
	Y     string `xml:"y,attr"`
	Space string `xml:"space,attr"`
}

type vector1D struct {
	X     string `xml:"x,attr"`
	Space string `xml:"space,attr"`
}

type ptzVector struct {
	PanTilt *vector2D `xml:"http://www.onvif.org/ver10/schema PanTilt"`
	Zoom    *vector1D `xml:"http://www.onvif.org/ver10/schema Zoom"`
}

// value parses a coordinate and checks it against a range; the fault
// carries the given subcode.
func value(s string, lo, hi float64, subcode, what string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || v < lo-1e-9 || v > hi+1e-9 {
		return 0, soap.InvalidArgVal(subcode, fmt.Sprintf("%s %q is outside %g..%g", what, s, lo, hi))
	}
	return clampF(v, lo, hi), nil
}

func checkSpace(got, want, subcode string) error {
	if got = strings.TrimSpace(got); got != "" && got != want {
		return soap.InvalidArgVal(subcode, "space "+got+" is not supported; use "+want)
	}
	return nil
}

// profileToken checks the request's ProfileToken.
func (c *call) profileToken() error {
	var req struct {
		Token string `xml:"ProfileToken"`
	}
	if err := c.decode(&req); err != nil {
		return err
	}
	if t := strings.TrimSpace(req.Token); t != ProfileToken {
		return noProfile(t)
	}
	return nil
}

var durationRe = regexp.MustCompile(`^P(?:T(?:(\d+(?:\.\d+)?)H)?(?:(\d+(?:\.\d+)?)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

// parseDuration reads a simple xs:duration (PTnHnMnS).
func parseDuration(s string) (time.Duration, error) {
	m := durationRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil || s == "P" || s == "PT" {
		return 0, fmt.Errorf("unsupported duration %q", s)
	}
	var d float64
	for i, unit := range []float64{3600, 60, 1} {
		if m[i+1] != "" {
			v, _ := strconv.ParseFloat(m[i+1], 64)
			d += v * unit
		}
	}
	return seconds(d), nil
}

func xsDuration(d time.Duration) string {
	return "PT" + strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + "S"
}

func (p *ptzService) continuousMove(c *call) (soap.Node, error) {
	var req struct {
		ProfileToken string    `xml:"http://www.onvif.org/ver20/ptz/wsdl ProfileToken"`
		Velocity     ptzVector `xml:"http://www.onvif.org/ver20/ptz/wsdl Velocity"`
		Timeout      string    `xml:"http://www.onvif.org/ver20/ptz/wsdl Timeout"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return soap.Node{}, noProfile(t)
	}
	var vel [3]float64
	if pt := req.Velocity.PanTilt; pt != nil {
		if err := checkSpace(pt.Space, SpacePanTiltVelocity, "ter:InvalidVelocity"); err != nil {
			return soap.Node{}, err
		}
		var err error
		if vel[axPan], err = value(pt.X, -1, 1, "ter:InvalidVelocity", "pan velocity"); err != nil {
			return soap.Node{}, err
		}
		if vel[axTilt], err = value(pt.Y, -1, 1, "ter:InvalidVelocity", "tilt velocity"); err != nil {
			return soap.Node{}, err
		}
	}
	if z := req.Velocity.Zoom; z != nil {
		if err := checkSpace(z.Space, SpaceZoomVelocity, "ter:InvalidVelocity"); err != nil {
			return soap.Node{}, err
		}
		var err error
		if vel[axZoom], err = value(z.X, -1, 1, "ter:InvalidVelocity", "zoom velocity"); err != nil {
			return soap.Node{}, err
		}
	}
	var timeout time.Duration
	if strings.TrimSpace(req.Timeout) != "" {
		d, err := parseDuration(req.Timeout)
		if err != nil {
			return soap.Node{}, soap.InvalidArgVal("ter:TimeoutNotSupported", err.Error())
		}
		timeout = min(d, maxPTZTimeout)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	if err := p.guard(ctx); err != nil {
		return soap.Node{}, err
	}
	if err := p.mover.continuous(ctx, vel, timeout); err != nil {
		return soap.Node{}, cameraError(err)
	}
	return soap.El("tptz:ContinuousMoveResponse"), nil
}

func (p *ptzService) stopMove(c *call) (soap.Node, error) {
	var req struct {
		ProfileToken string `xml:"http://www.onvif.org/ver20/ptz/wsdl ProfileToken"`
		PanTilt      string `xml:"http://www.onvif.org/ver20/ptz/wsdl PanTilt"`
		Zoom         string `xml:"http://www.onvif.org/ver20/ptz/wsdl Zoom"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return soap.Node{}, noProfile(t)
	}
	// Both default to true: a plain Stop stops everything.
	flag := func(s string) bool {
		s = strings.TrimSpace(s)
		return s == "" || s == "true" || s == "1"
	}
	p.mover.stop(flag(req.PanTilt), flag(req.Zoom))
	return soap.El("tptz:StopResponse"), nil
}

// moveTo runs a discrete move. plan computes the target from the current
// position, read once continuous moves are halted, and names the axes the
// request moves. Only those axes are sent, and only when they change: an
// axis the request does not name is never re-sent, not even clamped.
func (p *ptzService) moveTo(ctx context.Context, plan func(from pixyd.Position) (pixyd.Position, [3]bool)) error {
	defer p.mover.beginDiscrete()()
	from, err := p.cam.Position(ctx)
	if err != nil {
		return cameraError(err)
	}
	target, axes := plan(from)
	sets := [3]func(context.Context, int) (pixyd.MoveResult, error){p.cam.SetPan, p.cam.SetTilt, p.cam.SetZoom}
	have := [3]int{from.Pan, from.Tilt, from.Zoom}
	want := [3]int{target.Pan, target.Tilt, target.Zoom}
	for a := range sets {
		if !axes[a] || want[a] == have[a] {
			want[a] = have[a]
			continue
		}
		if _, err := sets[a](ctx, want[a]); err != nil {
			return cameraError(err)
		}
	}
	p.mover.noteMove(from, pixyd.Position{Pan: want[axPan], Tilt: want[axTilt], Zoom: want[axZoom]})
	return nil
}

func (p *ptzService) absoluteMove(c *call) (soap.Node, error) {
	var req struct {
		ProfileToken string    `xml:"http://www.onvif.org/ver20/ptz/wsdl ProfileToken"`
		Position     ptzVector `xml:"http://www.onvif.org/ver20/ptz/wsdl Position"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return soap.Node{}, noProfile(t)
	}
	var x, y, z *float64
	if pt := req.Position.PanTilt; pt != nil {
		if err := checkSpace(pt.Space, SpacePanTiltPosition, "ter:InvalidPosition"); err != nil {
			return soap.Node{}, err
		}
		vx, err := value(pt.X, -1, 1, "ter:InvalidPosition", "pan")
		if err != nil {
			return soap.Node{}, err
		}
		vy, err := value(pt.Y, tiltYMinRounded, 1, "ter:InvalidPosition", "tilt")
		if err != nil {
			return soap.Node{}, err
		}
		x, y = &vx, &vy
	}
	if zz := req.Position.Zoom; zz != nil {
		if err := checkSpace(zz.Space, SpaceZoomPosition, "ter:InvalidPosition"); err != nil {
			return soap.Node{}, err
		}
		vz, err := value(zz.X, 0, 1, "ter:InvalidPosition", "zoom")
		if err != nil {
			return soap.Node{}, err
		}
		z = &vz
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	if err := p.guard(ctx); err != nil {
		return soap.Node{}, err
	}
	plan := func(from pixyd.Position) (pixyd.Position, [3]bool) {
		target := from
		if x != nil {
			target.Pan, target.Tilt = panFromGeneric(*x), tiltFromGeneric(*y)
		}
		if z != nil {
			target.Zoom = zoomFromGeneric(*z)
		}
		return target, [3]bool{x != nil, x != nil, z != nil}
	}
	if err := p.moveTo(ctx, plan); err != nil {
		return soap.Node{}, err
	}
	return soap.El("tptz:AbsoluteMoveResponse"), nil
}

func (p *ptzService) relativeMove(c *call) (soap.Node, error) {
	var req struct {
		ProfileToken string    `xml:"http://www.onvif.org/ver20/ptz/wsdl ProfileToken"`
		Translation  ptzVector `xml:"http://www.onvif.org/ver20/ptz/wsdl Translation"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return soap.Node{}, noProfile(t)
	}
	var dx, dy, dz float64
	if pt := req.Translation.PanTilt; pt != nil {
		if err := checkSpace(pt.Space, SpacePanTiltTranslation, "ter:InvalidTranslation"); err != nil {
			return soap.Node{}, err
		}
		var err error
		if dx, err = value(pt.X, -1, 1, "ter:InvalidTranslation", "pan translation"); err != nil {
			return soap.Node{}, err
		}
		if dy, err = value(pt.Y, -1, 1, "ter:InvalidTranslation", "tilt translation"); err != nil {
			return soap.Node{}, err
		}
	}
	if z := req.Translation.Zoom; z != nil {
		if err := checkSpace(z.Space, SpaceZoomTranslation, "ter:InvalidTranslation"); err != nil {
			return soap.Node{}, err
		}
		var err error
		if dz, err = value(z.X, -1, 1, "ter:InvalidTranslation", "zoom translation"); err != nil {
			return soap.Node{}, err
		}
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	if err := p.guard(ctx); err != nil {
		return soap.Node{}, err
	}
	plan := func(from pixyd.Position) (pixyd.Position, [3]bool) {
		return relativeTarget(from, dx, dy, dz), [3]bool{dx != 0, dy != 0, dz != 0}
	}
	if err := p.moveTo(ctx, plan); err != nil {
		return soap.Node{}, err
	}
	return soap.El("tptz:RelativeMoveResponse"), nil
}

func (p *ptzService) gotoHome(c *call) (soap.Node, error) {
	if err := c.profileToken(); err != nil {
		return soap.Node{}, err
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	if err := p.guard(ctx); err != nil {
		return soap.Node{}, err
	}
	from, _ := p.cam.Position(ctx)
	defer p.mover.beginDiscrete()()
	if _, err := p.cam.Center(ctx); err != nil {
		return soap.Node{}, cameraError(err)
	}
	p.mover.noteMove(from, pixyd.Position{Zoom: pixyd.ZoomMin})
	return soap.El("tptz:GotoHomePositionResponse"), nil
}

// --- presets ----------------------------------------------------------------

// Presets are emeet-pixyd's presets; the preset token is its name.

func presetNode(pr pixyd.Preset) soap.Node {
	g := toGeneric(pr.Position)
	return soap.El("tptz:Preset",
		soap.Text("tt:Name", pr.Name),
		soap.El("tt:PTZPosition",
			soap.El("tt:PanTilt").Attr("x", fmtF(g.X)).Attr("y", fmtF(g.Y)).Attr("space", SpacePanTiltPosition),
			soap.El("tt:Zoom").Attr("x", fmtF(g.Z)).Attr("space", SpaceZoomPosition),
		),
	).Attr("token", pr.Name)
}

func (p *ptzService) getPresets(c *call) (soap.Node, error) {
	if err := c.profileToken(); err != nil {
		return soap.Node{}, err
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	presets, _, err := p.cam.Presets(ctx)
	if err != nil {
		return soap.Node{}, cameraError(err)
	}
	resp := soap.El("tptz:GetPresetsResponse")
	for _, pr := range presets {
		if p.gesture.is(pr.Name) {
			p.warnShadowed(pr.Name)
			continue
		}
		resp = resp.Add(presetNode(pr))
	}
	for _, name := range p.gesture.names() {
		resp = resp.Add(gesturePresetNode(name))
	}
	return resp, nil
}

func noToken(token string) error {
	return soap.InvalidArgVal("ter:NoToken", "no preset with token "+token)
}

func (p *ptzService) setPreset(c *call) (soap.Node, error) {
	var req struct {
		ProfileToken string `xml:"http://www.onvif.org/ver20/ptz/wsdl ProfileToken"`
		PresetName   string `xml:"http://www.onvif.org/ver20/ptz/wsdl PresetName"`
		PresetToken  string `xml:"http://www.onvif.org/ver20/ptz/wsdl PresetToken"`
	}
	if err := c.decode(&req); err != nil {
		return soap.Node{}, err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return soap.Node{}, noProfile(t)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	presets, limit, err := p.cam.Presets(ctx)
	if err != nil {
		return soap.Node{}, cameraError(err)
	}
	exists := map[string]bool{}
	for _, pr := range presets {
		exists[pr.Name] = true
	}
	token, name := strings.TrimSpace(req.PresetToken), strings.TrimSpace(req.PresetName)
	for _, n := range []string{token, name} {
		if p.gesture.is(n) {
			return soap.Node{}, errGesturePreset(n, "saved")
		}
	}
	for _, n := range p.gesture.names() {
		exists[n] = true // a generated name must not be a gesture preset
	}
	switch {
	case token != "":
		// Overwrite an existing preset; a name, if given, must be the same.
		if !exists[token] {
			return soap.Node{}, noToken(token)
		}
		if name != "" && name != token {
			return soap.Node{}, soap.InvalidArgVal("ter:InvalidPresetName", "presets cannot be renamed: the token is the name")
		}
		name = token
	case name != "":
		if exists[name] {
			return soap.Node{}, soap.InvalidArgVal("ter:PresetExist", "a preset named "+name+" exists; pass its token to overwrite it")
		}
	default:
		for i := 1; ; i++ {
			if n := "preset" + strconv.Itoa(i); !exists[n] {
				name = n
				break
			}
		}
	}
	if err := pixyd.ValidPresetName(name); err != nil {
		return soap.Node{}, soap.InvalidArgVal("ter:InvalidPresetName", err.Error())
	}
	if !exists[name] && limit > 0 && len(presets) >= limit {
		return soap.Node{}, &soap.Fault{Receiver: true, Subcodes: []string{"ter:Action", "ter:TooManyPresets"},
			Reason: fmt.Sprintf("the camera stores at most %d presets", limit)}
	}
	if _, err := p.cam.SavePreset(ctx, name); err != nil {
		return soap.Node{}, cameraError(err)
	}
	return soap.El("tptz:SetPresetResponse", soap.Text("tptz:PresetToken", name)), nil
}

func (p *ptzService) presetToken(c *call) (string, error) {
	var req struct {
		ProfileToken string `xml:"http://www.onvif.org/ver20/ptz/wsdl ProfileToken"`
		PresetToken  string `xml:"http://www.onvif.org/ver20/ptz/wsdl PresetToken"`
	}
	if err := c.decode(&req); err != nil {
		return "", err
	}
	if t := strings.TrimSpace(req.ProfileToken); t != ProfileToken {
		return "", noProfile(t)
	}
	token := strings.TrimSpace(req.PresetToken)
	if pixyd.ValidPresetName(token) != nil {
		return "", noToken(token)
	}
	return token, nil
}

func (p *ptzService) gotoPreset(c *call) (soap.Node, error) {
	token, err := p.presetToken(c)
	if err != nil {
		return soap.Node{}, err
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	if p.gesture.is(token) {
		// A switch, not a move: the PTZ guard does not apply.
		return p.switchGesture(ctx, token == p.gesture.On)
	}
	if err := p.guard(ctx); err != nil {
		return soap.Node{}, err
	}
	presets, _, err := p.cam.Presets(ctx)
	if err != nil {
		return soap.Node{}, cameraError(err)
	}
	found := false
	for _, pr := range presets {
		if pr.Name != token {
			continue
		}
		found = true
		// A preset saved outside the bridge may point into the firmware's
		// tilt-down privacy trap.
		if pr.Position.Tilt < pixyd.TiltSafeMin {
			return soap.Node{}, errNotPossible(fmt.Sprintf("preset %s has tilt %d°, below the safe minimum %d°", token, pr.Position.Tilt, pixyd.TiltSafeMin))
		}
	}
	if !found {
		return soap.Node{}, noToken(token)
	}
	from, _ := p.cam.Position(ctx)
	defer p.mover.beginDiscrete()()
	res, err := p.cam.LoadPreset(ctx, token)
	if pixyd.HasCode(err, "preset.not_found") {
		return soap.Node{}, noToken(token)
	}
	if err != nil {
		return soap.Node{}, cameraError(err)
	}
	if res.HasPosition {
		p.mover.noteMove(from, res.Position)
	}
	return soap.El("tptz:GotoPresetResponse"), nil
}

func (p *ptzService) removePreset(c *call) (soap.Node, error) {
	token, err := p.presetToken(c)
	if err != nil {
		return soap.Node{}, err
	}
	if p.gesture.is(token) {
		return soap.Node{}, errGesturePreset(token, "removed")
	}
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	if _, err := p.cam.DeletePreset(ctx, token); pixyd.HasCode(err, "preset.not_found") {
		return soap.Node{}, noToken(token)
	} else if err != nil {
		return soap.Node{}, cameraError(err)
	}
	return soap.El("tptz:RemovePresetResponse"), nil
}
