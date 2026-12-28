// Package pixyd is the bridge's client for the emeet-pixyd HTTP JSON API.
//
// It wraps the client generated from the pinned provider contract
// (package pixydapi) with the small, typed surface the bridge needs: daemon
// status, the camera position, absolute moves, presets, privacy on and off
// (EnablePrivacy, Idle), gesture control on and off (EnableGesture,
// DisableGesture) and the read-back after it (Sync), and the live-view
// request go2rtc sends (OpenStream). Every request it can send is covered by
// the consumer contract tests in pact_test.go.
//
// Safety: the client enforces only the request-level limits: the device
// ranges, TiltSafeMin (the firmware's tilt-down privacy trap) and preset-name
// rules. It does not know whether a move is allowed right now. Refusing PTZ
// while the daemon reports privacy or tracking mode or gesture control is
// the job of the ONVIF PTZ service (internal/onvif/ptz.go), which reads
// Status before every move.
package pixyd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd/pixydapi"
)

// Limits of the camera's absolute position, as published by emeet-pixyd.
const (
	PanMin  = -150 // degrees
	PanMax  = 150  // degrees
	TiltMin = -90  // degrees, positive tilts up; the device range
	TiltMax = 90   // degrees

	// TiltSafeMin is the lowest tilt the bridge ever sends. At -85 degrees
	// and below the firmware's tilt-down privacy trap covers the lens and can
	// drop the next mode write, so SetTilt refuses those positions although
	// the device accepts them. TiltMin stays the range positions are decoded
	// in.
	TiltSafeMin = -84 // degrees

	ZoomMin = 100 // percent, the wide end
	ZoomMax = 150 // percent

	// MaxPresetNameLen is the longest preset name emeet-pixyd accepts.
	MaxPresetNameLen = 32
)

// Mode is the camera mode the daemon intends (not an optical reading).
type Mode string

// Camera modes reported by emeet-pixyd.
const (
	ModeIdle     Mode = "idle"
	ModeTracking Mode = "tracking"
	ModePrivacy  Mode = "privacy"
)

// Position is an absolute camera position.
type Position struct {
	Pan  int // degrees, -150..150
	Tilt int // degrees, -90..90
	Zoom int // percent, 100..150
}

// Status is the part of the daemon status the bridge uses.
type Status struct {
	Mode         Mode
	Online       bool // the video node exists
	Controllable bool // the HID node exists
	Model        string
	Device       string
	Version      string
	TrackMode    string
	Degraded     bool
	// Gesture is true while hand-gesture control is on: a gesture can move
	// the head without the bridge.
	Gesture bool
}

// Health is the daemon's liveness answer.
type Health struct {
	OK       bool // false while the camera is offline (HTTP 503)
	Mode     Mode
	Version  string
	Degraded bool
}

// Preset is a saved camera position.
type Preset struct {
	Name     string
	Position Position
}

// MoveResult is the daemon's answer to a command.
type MoveResult struct {
	Message string
	Status  Status
	// Position is the camera position after the command; valid only when
	// HasPosition is true (the daemon reports it for commands that move).
	Position    Position
	HasPosition bool
}

// ErrInvalidArgument is returned, before anything is sent, for a position
// outside the camera's limits or an invalid preset name.
var ErrInvalidArgument = errors.New("invalid argument")

// Error is an error answer from emeet-pixyd (RFC 9457 problem details).
type Error struct {
	HTTPStatus int
	Code       string // e.g. "device.not_found", "preset.not_found"; may be empty
	Title      string
	Detail     string
}

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "emeet-pixyd: HTTP %d", e.HTTPStatus)
	if e.Detail != "" {
		b.WriteString(": " + e.Detail)
	} else if e.Title != "" {
		b.WriteString(": " + e.Title)
	}
	if e.Code != "" {
		b.WriteString(" [" + e.Code + "]")
	}
	return b.String()
}

// HasCode reports whether err is an emeet-pixyd error with the given code.
func HasCode(err error, code string) bool {
	var pe *Error
	return errors.As(err, &pe) && pe.Code == code
}

// Client talks to one emeet-pixyd daemon.
type Client struct {
	base *url.URL
	hc   *http.Client
	api  *pixydapi.ClientWithResponses
}

// DefaultTimeout bounds a single request when New is given no HTTP client.
const DefaultTimeout = 10 * time.Second

// New returns a client for the daemon at baseURL (for example
// "http://127.0.0.1:8090"). A nil hc uses a client with DefaultTimeout.
func New(baseURL string, hc *http.Client) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("pixyd base URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("pixyd base URL %q: want http(s)://host[:port]", baseURL)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	if hc == nil {
		hc = &http.Client{Timeout: DefaultTimeout}
	}
	api, err := pixydapi.NewClientWithResponses(u.String(), pixydapi.WithHTTPClient(hc))
	if err != nil {
		return nil, err
	}
	return &Client{base: u, hc: hc, api: api}, nil
}

// BaseURL returns the daemon URL the client talks to.
func (c *Client) BaseURL() string { return c.base.String() }

// Status returns the daemon status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	r, err := c.api.GetStatusWithResponse(ctx)
	if err != nil {
		return Status{}, err
	}
	if r.JSON200 == nil {
		return Status{}, problem(r.HTTPResponse, r.Body)
	}
	return statusFrom(*r.JSON200), nil
}

// Health returns the daemon's liveness answer. A camera that is offline is
// not an error: Health.OK is false.
func (c *Client) Health(ctx context.Context) (Health, error) {
	r, err := c.api.GetHealthWithResponse(ctx)
	if err != nil {
		return Health{}, err
	}
	h := r.JSON200
	if h == nil {
		h = r.JSON503
	}
	if h == nil {
		return Health{}, problem(r.HTTPResponse, r.Body)
	}
	return Health{
		OK:       h.Status == pixydapi.Ok,
		Mode:     Mode(h.Camera),
		Version:  h.Version,
		Degraded: h.Degraded,
	}, nil
}

// Position returns the camera position the daemon can vouch for: the
// commanded position right after a move, the hardware readback once it
// settled.
func (c *Client) Position(ctx context.Context) (Position, error) {
	r, err := c.api.GetPTZWithResponse(ctx)
	if err != nil {
		return Position{}, err
	}
	if r.JSON200 == nil {
		return Position{}, problem(r.HTTPResponse, r.Body)
	}
	return positionFrom(*r.JSON200), nil
}

// SetPan moves to an absolute pan position in degrees.
func (c *Client) SetPan(ctx context.Context, pan int) (MoveResult, error) {
	if pan < PanMin || pan > PanMax {
		return MoveResult{}, fmt.Errorf("%w: pan %d outside %d..%d", ErrInvalidArgument, pan, PanMin, PanMax)
	}
	r, err := c.api.SetPanWithResponse(ctx, pixydapi.SetPanJSONRequestBody{Pan: int64(pan)})
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// SetTilt moves to an absolute tilt position in degrees (positive is up).
// Positions below TiltSafeMin are refused before anything is sent.
func (c *Client) SetTilt(ctx context.Context, tilt int) (MoveResult, error) {
	if tilt < TiltSafeMin || tilt > TiltMax {
		return MoveResult{}, fmt.Errorf("%w: tilt %d outside the safe range %d..%d", ErrInvalidArgument, tilt, TiltSafeMin, TiltMax)
	}
	r, err := c.api.SetTiltWithResponse(ctx, pixydapi.SetTiltJSONRequestBody{Tilt: int64(tilt)})
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// SetZoom moves to an absolute zoom level in percent.
func (c *Client) SetZoom(ctx context.Context, zoom int) (MoveResult, error) {
	if zoom < ZoomMin || zoom > ZoomMax {
		return MoveResult{}, fmt.Errorf("%w: zoom %d outside %d..%d", ErrInvalidArgument, zoom, ZoomMin, ZoomMax)
	}
	r, err := c.api.SetZoomWithResponse(ctx, pixydapi.SetZoomJSONRequestBody{Zoom: int64(zoom)})
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// Center resets pan, tilt and zoom.
func (c *Client) Center(ctx context.Context) (MoveResult, error) {
	r, err := c.api.CenterCameraWithResponse(ctx)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// EnablePrivacy covers the lens (camera mode privacy). While privacy is the
// intent, pixyd refuses the stream and snapshots. Without a camera it fails
// with device.not_found and the intent does not change.
func (c *Client) EnablePrivacy(ctx context.Context) (MoveResult, error) {
	r, err := c.api.EnablePrivacyWithResponse(ctx)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// Idle leaves privacy (or tracking): the lens opens and the head stays
// still (camera mode idle). Without a camera it fails with
// device.not_found.
func (c *Client) Idle(ctx context.Context) (MoveResult, error) {
	r, err := c.api.StopTrackingWithResponse(ctx)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// EnableGesture lets the camera react to hand gestures (status gesture
// true). pixyd does not check the camera mode for it; whether it is allowed
// now is the caller's decision. Without a camera it fails with
// device.not_found.
func (c *Client) EnableGesture(ctx context.Context) (MoveResult, error) {
	r, err := c.api.EnableGestureWithResponse(ctx)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// DisableGesture stops the camera from reacting to hand gestures. Without
// a camera it fails with device.not_found.
func (c *Client) DisableGesture(ctx context.Context) (MoveResult, error) {
	r, err := c.api.DisableGestureWithResponse(ctx)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// Sync re-syncs the daemon with the hardware: it re-asserts the believed
// camera mode and adopts the audio mode and the gesture setting from the
// camera. After a gesture write, Status then tells whether the camera took
// it (the firmware can ignore the write). Without a camera it fails with
// device.not_found.
func (c *Client) Sync(ctx context.Context) (MoveResult, error) {
	r, err := c.api.SyncStateWithResponse(ctx)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// Presets returns the saved presets, sorted by name, and how many the daemon
// can store.
func (c *Client) Presets(ctx context.Context) ([]Preset, int, error) {
	r, err := c.api.GetPresetsWithResponse(ctx)
	if err != nil {
		return nil, 0, err
	}
	if r.JSON200 == nil {
		return nil, 0, problem(r.HTTPResponse, r.Body)
	}
	out := make([]Preset, 0, len(r.JSON200.Presets))
	for _, p := range r.JSON200.Presets {
		out = append(out, Preset{Name: p.Name, Position: positionFrom(p.Position)})
	}
	return out, int(r.JSON200.Limit), nil
}

// SavePreset saves the current position under name, replacing a preset of
// the same name.
func (c *Client) SavePreset(ctx context.Context, name string) (MoveResult, error) {
	if err := ValidPresetName(name); err != nil {
		return MoveResult{}, err
	}
	r, err := c.api.SavePresetWithResponse(ctx, name)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// LoadPreset moves the camera to a saved preset.
func (c *Client) LoadPreset(ctx context.Context, name string) (MoveResult, error) {
	if err := ValidPresetName(name); err != nil {
		return MoveResult{}, err
	}
	r, err := c.api.LoadPresetWithResponse(ctx, name)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// DeletePreset removes a saved preset.
func (c *Client) DeletePreset(ctx context.Context, name string) (MoveResult, error) {
	if err := ValidPresetName(name); err != nil {
		return MoveResult{}, err
	}
	r, err := c.api.DeletePresetWithResponse(ctx, name)
	if err != nil {
		return MoveResult{}, err
	}
	return actionResult(r.JSON200, r.HTTPResponse, r.Body)
}

// ValidPresetName checks a name against emeet-pixyd's rules: 1 to 32
// characters, no whitespace, path separators or control characters.
func ValidPresetName(name string) error {
	if name == "" || len([]rune(name)) > MaxPresetNameLen {
		return fmt.Errorf("%w: preset name must be 1 to %d characters", ErrInvalidArgument, MaxPresetNameLen)
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '/' || r == '\\' {
			return fmt.Errorf("%w: preset name %q contains whitespace, a control character or a path separator", ErrInvalidArgument, name)
		}
	}
	return nil
}

func actionResult(a *pixydapi.Action, resp *http.Response, body []byte) (MoveResult, error) {
	if a == nil {
		return MoveResult{}, problem(resp, body)
	}
	res := MoveResult{Message: a.Message, Status: statusFrom(a.Status)}
	if a.Ptz != nil {
		res.Position = positionFrom(*a.Ptz)
		res.HasPosition = true
	}
	return res, nil
}

func statusFrom(s pixydapi.Status) Status {
	return Status{
		Mode:         Mode(s.Camera),
		Online:       s.Online,
		Controllable: s.Controllable,
		Model:        s.Model,
		Device:       s.Device,
		Version:      s.Version,
		TrackMode:    string(s.TrackMode),
		Degraded:     s.Degraded,
		Gesture:      s.Gesture,
	}
}

func positionFrom(p pixydapi.PTZPosition) Position {
	return Position{Pan: int(p.Pan), Tilt: int(p.Tilt), Zoom: int(p.Zoom)}
}

// problem turns a non-success answer into an *Error, reading RFC 9457
// problem details when the body has them.
func problem(resp *http.Response, body []byte) error {
	e := &Error{}
	if resp != nil {
		e.HTTPStatus = resp.StatusCode
		e.Title = http.StatusText(resp.StatusCode)
	}
	var p pixydapi.Problem
	if json.Unmarshal(body, &p) == nil {
		if p.Title != "" {
			e.Title = p.Title
		}
		e.Detail = p.Detail
		if p.Code != nil {
			e.Code = *p.Code
		}
	}
	if e.HTTPStatus >= 200 && e.HTTPStatus < 300 {
		// A 2xx answer the generated client could not decode.
		e.Detail = "unexpected response body"
		e.Code = "bridge.unexpected_response"
	}
	return e
}
