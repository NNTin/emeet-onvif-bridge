package fakepixyd

import (
	"context"
	"net/http/httptest"
	"os"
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

	d.SetOnline(false)
	if h, err := c.Health(ctx); err != nil || h.OK {
		t.Fatalf("health offline: %+v, %v", h, err)
	}
	if _, err := c.SetPan(ctx, 0); !pixyd.HasCode(err, "device.not_found") {
		t.Fatalf("pan offline: %v", err)
	}
	if got := d.Moves(); len(got) != 5 {
		t.Errorf("moves = %v", got)
	}
}
