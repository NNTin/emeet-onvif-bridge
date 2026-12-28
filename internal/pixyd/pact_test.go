//go:build pact

// Consumer contract tests: the bridge (consumer) against emeet-pixyd
// (provider). Each test drives the real Client against a Pact mock server
// and records the interaction in contracts/pacts/. The pact file is checked
// against the provider's OpenAPI description in CI (see contracts/README.md).
//
// Run with: go test -tags pact ./internal/pixyd/ (needs cgo and libpact_ffi).
package pixyd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/pact-foundation/pact-go/v2/consumer"
	"github.com/pact-foundation/pact-go/v2/matchers"
)

const (
	consumerName = "emeet-onvif-bridge"
	providerName = "emeet-pixyd"
	pactDir      = "../../contracts/pacts"
)

// Provider states.
const (
	stateIdle        = "the camera is online and idle"
	stateOffline     = "the camera is offline"
	statePresetDoor  = "the camera is online and a preset named door exists"
	stateNoPresetXyz = "the camera is online and no preset named xyz exists"
	statePrivacy     = "the camera is online and in privacy mode"
	stateStreamInUse = "the camera is online and another client is streaming"
)

func TestMain(m *testing.M) {
	// Start from an empty pact so that removed interactions disappear.
	os.Remove(filepath.Join(pactDir, consumerName+"-"+providerName+".json"))
	os.Exit(m.Run())
}

func newPact(t *testing.T) *consumer.V3HTTPMockProvider {
	t.Helper()
	p, err := consumer.NewV3Pact(consumer.MockHTTPProviderConfig{
		Consumer: consumerName,
		Provider: providerName,
		PactDir:  pactDir,
		LogDir:   t.TempDir(),
		Host:     "127.0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func clientFor(cfg consumer.MockServerConfig) (*Client, error) {
	return New(fmt.Sprintf("http://%s:%d", cfg.Host, cfg.Port), nil)
}

// obj is a JSON object whose values may be Pact matchers.
type obj = map[string]any

var jsonType = matchers.S("application/json")

func jsonResponse(body any) consumer.V3ResponseBuilderFunc {
	return func(b *consumer.V3ResponseBuilder) {
		b.Header("Content-Type", matchers.Term("application/json", `^application/json`)).JSONBody(body)
	}
}

func problemResponse(status int, code, detail string) consumer.V3ResponseBuilderFunc {
	return func(b *consumer.V3ResponseBuilder) {
		b.Header("Content-Type", matchers.Term("application/problem+json", `^application/problem\+json`)).
			JSONBody(obj{
				"title":  matchers.Like("Error"),
				"status": matchers.Integer(status),
				"detail": matchers.Like(detail),
				"code":   matchers.S(code),
			})
	}
}

func jsonRequest(body any) consumer.V3RequestBuilderFunc {
	return func(b *consumer.V3RequestBuilder) {
		b.Header("Content-Type", jsonType).JSONBody(body)
	}
}

func position(pan, tilt, zoom int) obj {
	return obj{
		"pan":  matchers.Integer(pan),
		"tilt": matchers.Integer(tilt),
		"zoom": matchers.Integer(zoom),
	}
}

// statusBody holds the Status fields the bridge reads, plus the remaining
// required ones.
func statusBody(mode Mode, online bool) obj {
	return obj{
		"camera":       matchers.Term(string(mode), `^(idle|tracking|privacy)$`),
		"device":       matchers.Like("/dev/video0"),
		"model":        matchers.Like("PIXY"),
		"online":       matchers.Like(online),
		"controllable": matchers.Like(online),
		"inCall":       matchers.Like(false),
		"auto":         matchers.Term("off", `^(off|full|tracking-only|privacy-only)$`),
		"audio":        matchers.Term("live", `^(nc|live|original)$`),
		"gesture":      matchers.Like(false),
		"version":      matchers.Like("dev"),
		"degraded":     matchers.Like(false),
		"trackMode":    matchers.Term("none", `^(none|face|halfbody|fullbody)$`),
	}
}

func actionBody(message string, ptz obj) obj {
	return actionBodyMode(message, ModeIdle, ptz)
}

func actionBodyMode(message string, mode Mode, ptz obj) obj {
	m := obj{
		"message": matchers.Like(message),
		"status":  statusBody(mode, true),
	}
	if ptz != nil {
		m["ptz"] = ptz
	}
	return m
}

func expect(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPactStatus(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateIdle).
		UponReceiving("a request for the daemon status").
		WithRequest("GET", "/api/status").
		WillRespondWith(200, jsonResponse(statusBody(ModeIdle, true)))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		s, err := c.Status(context.Background())
		if err != nil {
			return err
		}
		if s.Mode != ModeIdle || !s.Online || !s.Controllable {
			return fmt.Errorf("status = %+v", s)
		}
		return nil
	}))
}

// The ONVIF PTZ guard reads the status before every move and refuses PTZ
// when the camera is not online and controllable.
func TestPactStatusOffline(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateOffline).
		UponReceiving("a request for the daemon status while the camera is offline").
		WithRequest("GET", "/api/status").
		WillRespondWith(200, jsonResponse(statusBody(ModePrivacy, false)))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		s, err := c.Status(context.Background())
		if err != nil {
			return err
		}
		if s.Online || s.Controllable {
			return fmt.Errorf("status = %+v, want offline", s)
		}
		return nil
	}))
}

func TestPactHealth(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateIdle).
		UponReceiving("a health probe while the camera is online").
		WithRequest("GET", "/api/health").
		WillRespondWith(200, jsonResponse(obj{
			"status":   matchers.S("ok"),
			"camera":   matchers.Term("idle", `^(idle|tracking|privacy)$`),
			"version":  matchers.Like("dev"),
			"degraded": matchers.Like(false),
		}))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		h, err := c.Health(context.Background())
		if err != nil {
			return err
		}
		if !h.OK {
			return fmt.Errorf("health = %+v", h)
		}
		return nil
	}))
}

func TestPactHealthOffline(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateOffline).
		UponReceiving("a health probe while the camera is offline").
		WithRequest("GET", "/api/health").
		WillRespondWith(503, jsonResponse(obj{
			"status":   matchers.S("offline"),
			"camera":   matchers.Term("privacy", `^(idle|tracking|privacy)$`),
			"version":  matchers.Like("dev"),
			"degraded": matchers.Like(false),
		}))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		h, err := c.Health(context.Background())
		if err != nil {
			return err
		}
		if h.OK {
			return fmt.Errorf("health = %+v", h)
		}
		return nil
	}))
}

func TestPactPosition(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateIdle).
		UponReceiving("a request for the camera position").
		WithRequest("GET", "/api/ptz").
		WillRespondWith(200, jsonResponse(position(10, -5, 120)))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		pos, err := c.Position(context.Background())
		if err != nil {
			return err
		}
		if pos != (Position{10, -5, 120}) {
			return fmt.Errorf("position = %+v", pos)
		}
		return nil
	}))
}

func TestPactMoves(t *testing.T) {
	cases := []struct {
		axis  string
		value int
		ptz   obj
		call  func(*Client, context.Context, int) (MoveResult, error)
	}{
		{"pan", 20, position(20, 0, 100), (*Client).SetPan},
		{"tilt", -30, position(0, -30, 100), (*Client).SetTilt},
		{"zoom", 130, position(0, 0, 130), (*Client).SetZoom},
	}
	for _, tc := range cases {
		t.Run(tc.axis, func(t *testing.T) {
			p := newPact(t)
			p.AddInteraction().
				Given(stateIdle).
				UponReceiving("an absolute "+tc.axis+" move").
				WithRequest("POST", "/api/ptz/"+tc.axis, jsonRequest(map[string]int{tc.axis: tc.value})).
				WillRespondWith(200, jsonResponse(actionBody(tc.axis+" moved", tc.ptz)))
			expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
				c, err := clientFor(cfg)
				if err != nil {
					return err
				}
				res, err := tc.call(c, context.Background(), tc.value)
				if err != nil {
					return err
				}
				if !res.HasPosition {
					return fmt.Errorf("result has no position: %+v", res)
				}
				return nil
			}))
		})
	}
}

func TestPactMoveOffline(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateOffline).
		UponReceiving("a pan move while the camera is offline").
		WithRequest("POST", "/api/ptz/pan", jsonRequest(map[string]int{"pan": 20})).
		WillRespondWith(503, problemResponse(503, "device.not_found", "pan: device not found"))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		_, err = c.SetPan(context.Background(), 20)
		if !HasCode(err, "device.not_found") {
			return fmt.Errorf("err = %v, want device.not_found", err)
		}
		return nil
	}))
}

func TestPactCenter(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateIdle).
		UponReceiving("a request to center the camera").
		WithRequest("POST", "/api/center").
		WillRespondWith(200, jsonResponse(actionBody("centered", position(0, 0, 100))))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		_, err = c.Center(context.Background())
		return err
	}))
}

func TestPactPresetList(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(statePresetDoor).
		UponReceiving("a request for the saved presets").
		WithRequest("GET", "/api/preset").
		WillRespondWith(200, jsonResponse(obj{
			"limit": matchers.Integer(16),
			"presets": matchers.EachLike(obj{
				"name":     matchers.Like("door"),
				"position": position(-40, 5, 120),
			}, 1),
		}))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		ps, limit, err := c.Presets(context.Background())
		if err != nil {
			return err
		}
		if len(ps) != 1 || ps[0].Name != "door" || limit != 16 {
			return fmt.Errorf("presets = %+v, limit %d", ps, limit)
		}
		return nil
	}))
}

func TestPactPresetCommands(t *testing.T) {
	cases := []struct {
		verb string
		ptz  obj
		call func(*Client, context.Context, string) (MoveResult, error)
	}{
		{"save", nil, (*Client).SavePreset},
		{"load", position(-40, 5, 120), (*Client).LoadPreset},
		{"delete", nil, (*Client).DeletePreset},
	}
	for _, tc := range cases {
		t.Run(tc.verb, func(t *testing.T) {
			p := newPact(t)
			p.AddInteraction().
				Given(statePresetDoor).
				UponReceiving("a request to "+tc.verb+" the preset door").
				WithRequest("POST", "/api/preset/"+tc.verb+"/door").
				WillRespondWith(200, jsonResponse(actionBody("preset "+tc.verb+" door", tc.ptz)))
			expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
				c, err := clientFor(cfg)
				if err != nil {
					return err
				}
				_, err = tc.call(c, context.Background(), "door")
				return err
			}))
		})
	}
}

func TestPactPresetNotFound(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateNoPresetXyz).
		UponReceiving("a request to load a preset that does not exist").
		WithRequest("POST", "/api/preset/load/xyz").
		WillRespondWith(404, problemResponse(404, "preset.not_found", "preset load xyz: preset not found"))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		_, err = c.LoadPreset(context.Background(), "xyz")
		var pe *Error
		if !errors.As(err, &pe) || pe.HTTPStatus != 404 || pe.Code != "preset.not_found" {
			return fmt.Errorf("err = %v, want preset.not_found", err)
		}
		return nil
	}))
}

// go2rtc reads the live view from GET /api/stream; the bridge's OpenStream
// sends the same request. Only the status and the content type are part of
// the contract, not the frames.
func TestPactStream(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateIdle).
		UponReceiving("a request for the live view").
		WithRequest("GET", "/api/stream").
		WillRespondWith(200, func(b *consumer.V3ResponseBuilder) {
			// Pact compares Content-Type as a media type with its
			// parameters and fails a regex matcher on it even for an equal
			// value, so the value is exact: emeet-pixyd's boundary is
			// always "frame".
			b.Header("Content-Type", matchers.S("multipart/x-mixed-replace; boundary=frame"))
		})
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		s, err := c.OpenStream(context.Background())
		if err != nil {
			return err
		}
		return s.Body.Close()
	}))
}

// pixyd refuses the stream with 503 and a stream.* problem code. go2rtc
// retries later; the codes the provider spec does not list are covered by
// the unit tests (TestOpenStreamRefusals).
func TestPactStreamRefused(t *testing.T) {
	cases := []struct {
		state, description, code, detail string
	}{
		{stateOffline, "a request for the live view while the camera is offline", "stream.no_device", "no camera device"},
		{statePrivacy, "a request for the live view in privacy mode", "stream.privacy", "camera in privacy mode"},
		{stateStreamInUse, "a request for the live view while another client streams", "stream.in_use", "stream already in use"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			p := newPact(t)
			p.AddInteraction().
				Given(tc.state).
				UponReceiving(tc.description).
				WithRequest("GET", "/api/stream").
				WillRespondWith(503, problemResponse(503, tc.code, tc.detail))
			expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
				c, err := clientFor(cfg)
				if err != nil {
					return err
				}
				_, err = c.OpenStream(context.Background())
				var pe *Error
				if !errors.As(err, &pe) || pe.HTTPStatus != 503 || pe.Code != tc.code {
					return fmt.Errorf("err = %v, want %s", err, tc.code)
				}
				return nil
			}))
		})
	}
}

// Privacy follows Frigate's camera switch: off covers the lens, on leaves
// privacy for idle (lens open, head still).
func TestPactPrivacyCommands(t *testing.T) {
	cases := []struct {
		name, state, path string
		mode              Mode
		call              func(*Client, context.Context) (MoveResult, error)
	}{
		{"privacy", stateIdle, "/api/privacy", ModePrivacy, (*Client).EnablePrivacy},
		{"idle", statePrivacy, "/api/idle", ModeIdle, (*Client).Idle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPact(t)
			p.AddInteraction().
				Given(tc.state).
				UponReceiving("a request to switch the camera to "+tc.name).
				WithRequest("POST", tc.path).
				WillRespondWith(200, jsonResponse(actionBodyMode("camera: "+tc.name, tc.mode, nil)))
			expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
				c, err := clientFor(cfg)
				if err != nil {
					return err
				}
				res, err := tc.call(c, context.Background())
				if err != nil {
					return err
				}
				if res.Status.Mode != tc.mode {
					return fmt.Errorf("mode after %s = %s", tc.name, res.Status.Mode)
				}
				return nil
			}))
		})
	}
}

// Without a camera the mode write fails; the privacy follower retries.
func TestPactPrivacyCommandsOffline(t *testing.T) {
	cases := []struct {
		name, path string
		call       func(*Client, context.Context) (MoveResult, error)
	}{
		{"privacy", "/api/privacy", (*Client).EnablePrivacy},
		{"idle", "/api/idle", (*Client).Idle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPact(t)
			p.AddInteraction().
				Given(stateOffline).
				UponReceiving("a request to switch the camera to "+tc.name+" while the camera is offline").
				WithRequest("POST", tc.path).
				WillRespondWith(503, problemResponse(503, "device.not_found", tc.name+": device not found"))
			expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
				c, err := clientFor(cfg)
				if err != nil {
					return err
				}
				_, err = tc.call(c, context.Background())
				if !HasCode(err, "device.not_found") {
					return fmt.Errorf("err = %v, want device.not_found", err)
				}
				return nil
			}))
		})
	}
}

// The optional gesture presets switch hand-gesture control on and off.
func TestPactGestureCommands(t *testing.T) {
	cases := []struct {
		name, path string
		gesture    bool
		call       func(*Client, context.Context) (MoveResult, error)
	}{
		{"on", "/api/gesture-on", true, (*Client).EnableGesture},
		{"off", "/api/gesture-off", false, (*Client).DisableGesture},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := actionBodyMode("gesture: "+tc.name, ModeIdle, nil)
			body["status"].(obj)["gesture"] = matchers.Like(tc.gesture)
			p := newPact(t)
			p.AddInteraction().
				Given(stateIdle).
				UponReceiving("a request to switch gesture control "+tc.name).
				WithRequest("POST", tc.path).
				WillRespondWith(200, jsonResponse(body))
			expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
				c, err := clientFor(cfg)
				if err != nil {
					return err
				}
				res, err := tc.call(c, context.Background())
				if err != nil {
					return err
				}
				if res.Status.Gesture != tc.gesture {
					return fmt.Errorf("gesture after %s = %v", tc.name, res.Status.Gesture)
				}
				return nil
			}))
		})
	}
}

// Without a camera the gesture write fails with device.not_found.
func TestPactGestureCommandsOffline(t *testing.T) {
	cases := []struct {
		name, path string
		call       func(*Client, context.Context) (MoveResult, error)
	}{
		{"on", "/api/gesture-on", (*Client).EnableGesture},
		{"off", "/api/gesture-off", (*Client).DisableGesture},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPact(t)
			p.AddInteraction().
				Given(stateOffline).
				UponReceiving("a request to switch gesture control "+tc.name+" while the camera is offline").
				WithRequest("POST", tc.path).
				WillRespondWith(503, problemResponse(503, "device.not_found", "gesture-"+tc.name+": device not found"))
			expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
				c, err := clientFor(cfg)
				if err != nil {
					return err
				}
				_, err = tc.call(c, context.Background())
				if !HasCode(err, "device.not_found") {
					return fmt.Errorf("err = %v, want device.not_found", err)
				}
				return nil
			}))
		})
	}
}

// After a gesture write the bridge re-syncs, so that the status shows the
// gesture setting the camera really has.
func TestPactSync(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateIdle).
		UponReceiving("a request to re-sync the daemon with the camera").
		WithRequest("POST", "/api/sync").
		WillRespondWith(200, jsonResponse(actionBodyMode("synced", ModeIdle, nil)))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		res, err := c.Sync(context.Background())
		if err != nil {
			return err
		}
		if res.Status.Mode != ModeIdle {
			return fmt.Errorf("mode after sync = %s", res.Status.Mode)
		}
		return nil
	}))
}

func TestPactSyncOffline(t *testing.T) {
	p := newPact(t)
	p.AddInteraction().
		Given(stateOffline).
		UponReceiving("a request to re-sync the daemon while the camera is offline").
		WithRequest("POST", "/api/sync").
		WillRespondWith(503, problemResponse(503, "device.not_found", "sync: device not found"))
	expect(t, p.ExecuteTest(t, func(cfg consumer.MockServerConfig) error {
		c, err := clientFor(cfg)
		if err != nil {
			return err
		}
		if _, err := c.Sync(context.Background()); !HasCode(err, "device.not_found") {
			return fmt.Errorf("err = %v, want device.not_found", err)
		}
		return nil
	}))
}
