package fakepixyd

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// The fake must satisfy the bridge's own client, the same way the real
// daemon does.
func TestClientAgainstFake(t *testing.T) {
	spec, err := os.ReadFile("../../contracts/provider/emeet-pixyd.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	d := New(spec)
	srv := httptest.NewServer(d)
	defer srv.Close()
	c, err := pixyd.New(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if rep, err := c.Compatibility(ctx); err != nil || !rep.OK() {
		t.Fatalf("compatibility: %v, %v", rep, err)
	}
	if s, err := c.Status(ctx); err != nil || s.Mode != pixyd.ModeIdle || !s.Online {
		t.Fatalf("status: %+v, %v", s, err)
	}
	if res, err := c.SetPan(ctx, 20); err != nil || !res.HasPosition || res.Position.Pan != 20 {
		t.Fatalf("pan: %+v, %v", res, err)
	}
	if _, err := c.SetTilt(ctx, -30); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetZoom(ctx, 130); err != nil {
		t.Fatal(err)
	}
	if pos, err := c.Position(ctx); err != nil || pos != (pixyd.Position{Pan: 20, Tilt: -30, Zoom: 130}) {
		t.Fatalf("position: %+v, %v", pos, err)
	}
	if _, err := c.SavePreset(ctx, "door"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Center(ctx); err != nil {
		t.Fatal(err)
	}
	if res, err := c.LoadPreset(ctx, "door"); err != nil || res.Position.Pan != 20 {
		t.Fatalf("load: %+v, %v", res, err)
	}
	if ps, limit, err := c.Presets(ctx); err != nil || len(ps) != 1 || limit != 16 {
		t.Fatalf("presets: %+v %d %v", ps, limit, err)
	}
	if _, err := c.DeletePreset(ctx, "door"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.LoadPreset(ctx, "door"); !pixyd.HasCode(err, "preset.not_found") {
		t.Fatalf("load deleted: %v", err)
	}
	if res, err := c.EnableGesture(ctx); err != nil || !res.Status.Gesture {
		t.Fatalf("gesture on: %+v, %v", res, err)
	}
	if res, err := c.DisableGesture(ctx); err != nil || res.Status.Gesture {
		t.Fatalf("gesture off: %+v, %v", res, err)
	}
	if got := d.GestureCommands(); len(got) != 2 || got[0] != "gesture-on" || got[1] != "gesture-off" {
		t.Errorf("gesture commands = %v", got)
	}
	// A camera that ignores the write: pixyd believes it until a sync.
	d.SetIgnoreGestureWrites(true)
	if res, err := c.EnableGesture(ctx); err != nil || !res.Status.Gesture {
		t.Fatalf("ignored gesture on: %+v, %v", res, err)
	}
	if res, err := c.Sync(ctx); err != nil || res.Status.Gesture {
		t.Fatalf("sync after an ignored write: %+v, %v", res, err)
	}
	d.SetIgnoreGestureWrites(false)

	d.SetOnline(false)
	if h, err := c.Health(ctx); err != nil || h.OK {
		t.Fatalf("health offline: %+v, %v", h, err)
	}
	if _, err := c.SetPan(ctx, 0); !pixyd.HasCode(err, "device.not_found") {
		t.Fatalf("pan offline: %v", err)
	}
	if _, err := c.DisableGesture(ctx); !pixyd.HasCode(err, "device.not_found") {
		t.Fatalf("gesture off offline: %v", err)
	}
	if _, err := c.Sync(ctx); !pixyd.HasCode(err, "device.not_found") {
		t.Fatalf("sync offline: %v", err)
	}
	if got := d.Moves(); len(got) != 5 {
		t.Errorf("moves = %v", got)
	}
}

func TestStreamAndSnapshot(t *testing.T) {
	d := New(nil)
	srv := httptest.NewServer(d)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	img, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.HasPrefix(img, []byte{0xFF, 0xD8}) {
		t.Fatalf("snapshot: %d, %d bytes", resp.StatusCode, len(img))
	}

	stream, err := http.Get(srv.URL + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	_, params, _ := mime.ParseMediaType(stream.Header.Get("Content-Type"))
	part, err := multipart.NewReader(stream.Body, params["boundary"]).NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(io.LimitReader(part, 1<<20)); part.Header.Get("Content-Type") != "image/jpeg" || !bytes.HasPrefix(b, []byte{0xFF, 0xD8}) {
		t.Fatalf("first part: %v, %d bytes", part.Header, len(b))
	}
	// Several viewers at a time, as emeet-pixyd since NNTin/emeet-pixyd#4.
	second, err := http.Get(srv.URL + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	second.Body.Close()
	if second.StatusCode != 200 {
		t.Errorf("second viewer: %d", second.StatusCode)
	}
	// Privacy ends the stream and refuses new ones.
	d.SetMode("privacy")
	if _, err := io.Copy(io.Discard, stream.Body); err != nil {
		t.Logf("stream ended with %v", err)
	}
	for _, path := range []string{"/api/stream", "/api/snapshot"} {
		r, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 503 || !strings.Contains(string(body), "stream.privacy") {
			t.Errorf("%s in privacy: %d %s", path, r.StatusCode, body)
		}
	}
}

func TestSetProviderState(t *testing.T) {
	d := New(nil)
	d.SetMode("privacy")
	d.SetPosition(10, 10, 110)
	if err := d.SetProviderState("the camera is online and a preset named door exists"); err != nil {
		t.Fatal(err)
	}
	if d.Mode() != "idle" {
		t.Errorf("mode = %s, want idle", d.Mode())
	}
	if pan, tilt, zoom := d.Position(); pan != 0 || tilt != 0 || zoom != 100 {
		t.Errorf("position = %d %d %d, want centered", pan, tilt, zoom)
	}
	if _, ok := d.presets["door"]; !ok {
		t.Error("preset door missing")
	}
	if err := d.SetProviderState("the camera is offline"); err != nil || d.online {
		t.Errorf("offline: online = %v, err = %v", d.online, err)
	}
	if len(d.presets) != 0 {
		t.Errorf("presets survived a state change: %v", d.presets)
	}
	if err := d.SetProviderState("the camera is on fire"); err == nil {
		t.Error("unknown state accepted")
	}
}
