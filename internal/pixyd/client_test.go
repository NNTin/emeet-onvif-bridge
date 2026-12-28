package pixyd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

const statusJSON = `{"camera":"idle","device":"/dev/video0","model":"PIXY","online":true,` +
	`"controllable":true,"inCall":false,"auto":"off","audio":"live","gesture":false,` +
	`"version":"dev","degraded":false,"trackMode":"none"}`

// fakeDaemon answers like emeet-pixyd and records the requests it gets.
type fakeDaemon struct {
	mu       sync.Mutex
	requests []string
	bodies   []string
	handler  func(w http.ResponseWriter, r *http.Request)
}

func newFake(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*fakeDaemon, *Client) {
	t.Helper()
	f := &fakeDaemon{handler: handler}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		f.bodies = append(f.bodies, string(body))
		f.mu.Unlock()
		f.handler(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func writeJSON(w http.ResponseWriter, status int, contentType, body string) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func TestNewRejectsBadURL(t *testing.T) {
	for _, u := range []string{"", "127.0.0.1:8090", "ftp://host", "http://"} {
		if _, err := New(u, nil); err == nil {
			t.Errorf("New(%q) accepted", u)
		}
	}
}

func TestStatus(t *testing.T) {
	f, c := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, "application/json", statusJSON)
	})
	s, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := Status{Mode: ModeIdle, Online: true, Controllable: true, Model: "PIXY", Device: "/dev/video0", Version: "dev", TrackMode: "none"}
	if s != want {
		t.Errorf("Status = %+v, want %+v", s, want)
	}
	if got := f.requests; len(got) != 1 || got[0] != "GET /api/status" {
		t.Errorf("requests = %v", got)
	}
}

func TestHealthOfflineIsNotAnError(t *testing.T) {
	_, c := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 503, "application/json", `{"status":"offline","camera":"privacy","version":"dev","degraded":false}`)
	})
	h, err := c.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if h.OK || h.Mode != ModePrivacy {
		t.Errorf("Health = %+v", h)
	}
}

func TestSetPanSendsAbsoluteBody(t *testing.T) {
	f, c := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, "application/json", `{"message":"pan: 20","ptz":{"pan":20,"tilt":0,"zoom":100},"status":`+statusJSON+`}`)
	})
	res, err := c.SetPan(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasPosition || res.Position != (Position{Pan: 20, Zoom: 100}) {
		t.Errorf("result = %+v", res)
	}
	if f.requests[0] != "POST /api/ptz/pan" {
		t.Errorf("request = %s", f.requests[0])
	}
	var body map[string]int
	if err := json.Unmarshal([]byte(f.bodies[0]), &body); err != nil || len(body) != 1 || body["pan"] != 20 {
		t.Errorf("body = %s", f.bodies[0])
	}
}

func TestOutOfRangeNeverReachesDaemon(t *testing.T) {
	f, c := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("request sent")
	})
	ctx := context.Background()
	calls := map[string]func() error{
		"pan -151":  func() error { _, err := c.SetPan(ctx, -151); return err },
		"pan 151":   func() error { _, err := c.SetPan(ctx, 151); return err },
		"tilt -91":  func() error { _, err := c.SetTilt(ctx, -91); return err },
		"tilt -90":  func() error { _, err := c.SetTilt(ctx, -90); return err },
		"tilt -85":  func() error { _, err := c.SetTilt(ctx, -85); return err },
		"tilt 91":   func() error { _, err := c.SetTilt(ctx, 91); return err },
		"zoom 99":   func() error { _, err := c.SetZoom(ctx, 99); return err },
		"zoom 151":  func() error { _, err := c.SetZoom(ctx, 151); return err },
		"preset ''": func() error { _, err := c.LoadPreset(ctx, ""); return err },
		"preset sp": func() error { _, err := c.SavePreset(ctx, "a b"); return err },
		"preset /":  func() error { _, err := c.DeletePreset(ctx, "a/b"); return err },
		"preset 33": func() error { _, err := c.SavePreset(ctx, strings.Repeat("x", 33)); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s: err = %v, want ErrInvalidArgument", name, err)
		}
	}
	if len(f.requests) != 0 {
		t.Errorf("requests = %v", f.requests)
	}
}

func TestTiltSafeMinIsSent(t *testing.T) {
	f, c := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, "application/json", `{"message":"tilt: -84","ptz":{"pan":0,"tilt":-84,"zoom":100},"status":`+statusJSON+`}`)
	})
	if _, err := c.SetTilt(context.Background(), TiltSafeMin); err != nil {
		t.Fatal(err)
	}
	if len(f.bodies) != 1 || f.bodies[0] != `{"tilt":-84}` {
		t.Errorf("bodies = %q", f.bodies)
	}
}

func TestProblemDetails(t *testing.T) {
	_, c := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 404, "application/problem+json",
			`{"title":"Not Found","status":404,"detail":"preset load desk: preset not found","code":"preset.not_found","family":"rejection"}`)
	})
	_, err := c.LoadPreset(context.Background(), "desk")
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want *Error", err)
	}
	if pe.HTTPStatus != 404 || pe.Code != "preset.not_found" || !HasCode(err, "preset.not_found") {
		t.Errorf("error = %+v", pe)
	}
	if !strings.Contains(err.Error(), "preset not found") {
		t.Errorf("message = %q", err.Error())
	}
}

func TestNonJSONErrorBody(t *testing.T) {
	_, c := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 502, "text/plain", "bad gateway")
	})
	_, err := c.Position(context.Background())
	var pe *Error
	if !errors.As(err, &pe) || pe.HTTPStatus != 502 || pe.Code != "" {
		t.Errorf("err = %#v", err)
	}
}

func TestPresets(t *testing.T) {
	_, c := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, "application/json", `{"limit":16,"presets":[{"name":"door","position":{"pan":-40,"tilt":5,"zoom":120}}]}`)
	})
	ps, limit, err := c.Presets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if limit != 16 || len(ps) != 1 || ps[0] != (Preset{"door", Position{-40, 5, 120}}) {
		t.Errorf("presets = %+v, limit %d", ps, limit)
	}
}

func pinnedSpec(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../../contracts/provider/emeet-pixyd.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPinnedSpecHasRequiredOperations(t *testing.T) {
	rep, err := CheckSpec(pinnedSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatal(rep)
	}
}

func TestCheckSpecReportsMissing(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(pinnedSpec(t), &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	delete(paths, "/api/center")
	delete(paths["/api/ptz/pan"].(map[string]any), "post")
	b, _ := json.Marshal(doc)
	rep, err := CheckSpec(b)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK() || len(rep.Missing) != 2 ||
		rep.Missing[0].String() != "POST /api/center" || rep.Missing[1].String() != "POST /api/ptz/pan" {
		t.Errorf("report = %+v", rep)
	}
}

func TestCompatibility(t *testing.T) {
	spec := pinnedSpec(t)
	_, c := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/openapi.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(spec)
	})
	rep, err := c.Compatibility(context.Background())
	if err != nil || !rep.OK() {
		t.Fatalf("report = %v, err = %v", rep, err)
	}
}

func TestCompatibilityOldDaemon(t *testing.T) {
	_, c := newFake(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	rep, err := c.Compatibility(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.SpecAvailable || rep.OK() || !strings.Contains(rep.String(), "v0.7.0") {
		t.Errorf("report = %+v", rep)
	}
}

func TestOpenStream(t *testing.T) {
	_, c := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
		io.WriteString(w, "--frame\r\nContent-Type: image/jpeg\r\n\r\n")
	})
	s, err := c.OpenStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Body.Close()
	if s.ContentType != "multipart/x-mixed-replace; boundary=frame" {
		t.Errorf("content type %q", s.ContentType)
	}
}

func TestOpenStreamWrongContentType(t *testing.T) {
	_, c := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, "text/html", "<html></html>")
	})
	if _, err := c.OpenStream(context.Background()); !HasCode(err, "bridge.unexpected_response") {
		t.Errorf("err = %v", err)
	}
}

// Every stream refusal is a 503 *Error with its code, also the codes the
// provider spec does not list (stream.no_first_frame, stream.retry_cooldown)
// and codes pixyd may add later.
func TestOpenStreamRefusals(t *testing.T) {
	for _, code := range append(slices.Clone(StreamRefusalCodes), "stream.something_new") {
		t.Run(code, func(t *testing.T) {
			_, c := newFake(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, 503, "application/problem+json",
					`{"title":"Service Unavailable","status":503,"detail":"no","code":"`+code+`","family":"transient"}`)
			})
			_, err := c.OpenStream(context.Background())
			var pe *Error
			if !errors.As(err, &pe) || pe.HTTPStatus != 503 || pe.Code != code {
				t.Errorf("err = %v, want a 503 with %s", err, code)
			}
		})
	}
}
