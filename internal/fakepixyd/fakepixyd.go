// Package fakepixyd is an in-memory stand-in for emeet-pixyd's HTTP JSON
// API, for tests and local development without a camera. It implements the
// operations the bridge uses (pixyd.RequiredOperations) with the provider's
// response shapes. It also serves /api/stream and /api/snapshot with
// synthetic frames, for go2rtc in integration tests. The consumer pact is
// verified against it (pact_provider_test.go, see contracts/README.md), with
// the provider states set up by SetProviderState.
package fakepixyd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
)

// Daemon is a fake emeet-pixyd.
type Daemon struct {
	mu      sync.Mutex
	mode    string // idle, tracking, privacy
	online  bool
	gesture bool // hand-gesture control on, as the daemon believes
	// camGesture is the camera's own gesture setting; sync adopts it.
	// ignoreGestureWrites makes the camera ignore gesture writes, as the
	// real firmware was seen to ignore gesture-off.
	camGesture          bool
	ignoreGestureWrites bool
	syncs               int
	pos                 position
	presets             map[string]position
	spec                []byte
	moves               []string
	modes               []string // mode commands received: "privacy", "idle"
	gestures            []string // gesture commands received: "gesture-on", "gesture-off"
	onMove              func()

	streaming   bool // one stream client at a time
	otherReader bool // the slot is held by a client outside the fake (provider state)
	streams     int
	frameLimit  int // frames per stream, 0 for no limit
}

type position struct {
	Pan  int `json:"pan"`
	Tilt int `json:"tilt"`
	Zoom int `json:"zoom"`
}

// New returns a fake daemon that is online and idle at the center. spec,
// when not nil, is served as /openapi.json.
func New(spec []byte) *Daemon {
	d := &Daemon{spec: spec}
	d.reset()
	return d
}

// Reset puts the daemon back into the state New returns it in: online, idle,
// centered, no presets, no recorded moves and no OnMove hook. The served
// spec is kept.
func (d *Daemon) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reset()
}

func (d *Daemon) reset() {
	d.mode, d.online, d.gesture = "idle", true, false
	d.camGesture, d.ignoreGestureWrites, d.syncs = false, false, 0
	d.otherReader = false
	d.pos = position{Zoom: 100}
	d.presets = map[string]position{}
	d.moves, d.modes, d.gestures, d.onMove = nil, nil, nil, nil
}

// providerStates sets up the provider states named in the consumer pact
// (contracts/pacts/), starting from a reset daemon. The names must match the
// Given() states in internal/pixyd/pact_test.go.
var providerStates = map[string]func(*Daemon){
	"the camera is online and idle": func(*Daemon) {},
	"the camera is offline":         func(d *Daemon) { d.online = false },
	"the camera is online and a preset named door exists": func(d *Daemon) {
		d.presets["door"] = position{Pan: -40, Tilt: 5, Zoom: 120}
	},
	"the camera is online and no preset named xyz exists":  func(*Daemon) {},
	"the camera is online and in privacy mode":             func(d *Daemon) { d.mode = "privacy" },
	"the camera is online and another client is streaming": func(d *Daemon) { d.otherReader = true },
}

// ProviderStates returns the names of the pact provider states the fake can
// set up.
func ProviderStates() []string {
	names := make([]string, 0, len(providerStates))
	for n := range providerStates {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// SetProviderState resets the daemon and sets up the named pact provider
// state; it fails for a state the fake does not know.
func (d *Daemon) SetProviderState(name string) error {
	setup, ok := providerStates[name]
	if !ok {
		return fmt.Errorf("fakepixyd: unknown provider state %q", name)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reset()
	setup(d)
	return nil
}

// SetMode sets the camera mode: idle, tracking or privacy.
func (d *Daemon) SetMode(mode string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.mode = mode
}

// SetModeLocked sets the mode from an OnMove hook, which runs with the
// daemon's lock held.
func (d *Daemon) SetModeLocked(mode string) { d.mode = mode }

// Mode returns the camera mode.
func (d *Daemon) Mode() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.mode
}

// OnMove sets a hook run after each move command, with the daemon's lock
// held (tests use it to change the state in the middle of a move).
func (d *Daemon) OnMove(hook func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.onMove = hook
}

// SetGesture switches hand-gesture control on or off, in the daemon and in
// the camera (as if switched in pixyd's UI and taken by the camera).
func (d *Daemon) SetGesture(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gesture, d.camGesture = on, on
}

// SetIgnoreGestureWrites makes the camera ignore (or take again) gesture
// writes: pixyd then believes the new setting until a sync reads the
// camera's back.
func (d *Daemon) SetIgnoreGestureWrites(ignore bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ignoreGestureWrites = ignore
}

// Syncs returns how many sync requests were received.
func (d *Daemon) Syncs() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.syncs
}

// Gesture reports whether hand-gesture control is on.
func (d *Daemon) Gesture() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gesture
}

// SetGestureLocked switches gesture control from an OnMove hook, which runs
// with the daemon's lock held.
func (d *Daemon) SetGestureLocked(on bool) { d.gesture, d.camGesture = on, on }

// SetOnline sets whether the camera is connected.
func (d *Daemon) SetOnline(online bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.online = online
}

// Position returns the current position.
func (d *Daemon) Position() (pan, tilt, zoom int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pos.Pan, d.pos.Tilt, d.pos.Zoom
}

// SetPosition sets the current position.
func (d *Daemon) SetPosition(pan, tilt, zoom int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pos = position{Pan: pan, Tilt: tilt, Zoom: zoom}
}

// ModeCommands returns the privacy and idle commands received, in order.
func (d *Daemon) ModeCommands() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.modes...)
}

// GestureCommands returns the gesture-on and gesture-off commands received,
// in order.
func (d *Daemon) GestureCommands() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.gestures...)
}

// Moves returns the move commands received, e.g. "pan 20".
func (d *Daemon) Moves() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.moves...)
}

func (d *Daemon) status() map[string]any {
	s := map[string]any{
		"camera": d.mode, "device": "/dev/video0", "model": "PIXY",
		"online": d.online, "controllable": d.online, "inCall": false,
		"auto": "off", "audio": "live", "gesture": d.gesture, "version": "fake",
		"degraded": false, "trackMode": "none",
	}
	if len(d.presets) > 0 {
		names := make([]string, 0, len(d.presets))
		for n := range d.presets {
			names = append(names, n)
		}
		sort.Strings(names)
		s["presets"] = names
	}
	return s
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{
		"title": http.StatusText(status), "status": status, "detail": detail, "code": code,
	})
}

// ServeHTTP implements the API.
func (d *Daemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mux().ServeHTTP(w, r)
}

func (d *Daemon) mux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) {
		if d.spec == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(d.spec)
	})
	m.HandleFunc("GET /api/stream", d.serveStream)
	m.HandleFunc("GET /api/snapshot", d.serveSnapshot)
	// Test control, not part of emeet-pixyd's API.
	m.HandleFunc("POST /fake/mode/{mode}", func(w http.ResponseWriter, r *http.Request) {
		switch mode := r.PathValue("mode"); mode {
		case "idle", "tracking", "privacy":
			d.SetMode(mode)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unknown mode", http.StatusBadRequest)
		}
	})
	m.HandleFunc("POST /fake/online/{online}", func(w http.ResponseWriter, r *http.Request) {
		d.SetOnline(r.PathValue("online") == "true")
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("POST /fake/gesture/{on}", func(w http.ResponseWriter, r *http.Request) {
		d.SetGesture(r.PathValue("on") == "true")
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("POST /fake/gesture-writes/{how}", func(w http.ResponseWriter, r *http.Request) {
		d.SetIgnoreGestureWrites(r.PathValue("how") == "ignored")
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /fake/state", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		writeJSON(w, 200, map[string]any{"mode": d.mode, "online": d.online, "gesture": d.gesture, "cameraGesture": d.camGesture, "syncs": d.syncs, "ptz": d.pos, "moves": append([]string{}, d.moves...), "modes": append([]string{}, d.modes...), "gestures": append([]string{}, d.gestures...)})
	})
	m.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		writeJSON(w, 200, d.status())
	})
	m.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		status, code := "ok", 200
		if !d.online {
			status, code = "offline", 503
		}
		writeJSON(w, code, map[string]any{"status": status, "camera": d.mode, "version": "fake", "degraded": false})
	})
	m.HandleFunc("GET /api/ptz", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.online {
			problem(w, 503, "device.not_found", "ptz: device not found")
			return
		}
		writeJSON(w, 200, d.pos)
	})
	for _, axis := range []struct {
		name     string
		min, max int
		set      func(*position, int)
	}{
		{"pan", -150, 150, func(p *position, v int) { p.Pan = v }},
		{"tilt", -90, 90, func(p *position, v int) { p.Tilt = v }},
		{"zoom", 100, 150, func(p *position, v int) { p.Zoom = v }},
	} {
		m.HandleFunc("POST /api/ptz/"+axis.name, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]int
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				problem(w, 422, "api.validation_failed", "validation failed")
				return
			}
			v, ok := body[axis.name]
			if !ok || len(body) != 1 || v < axis.min || v > axis.max {
				problem(w, 422, "api.validation_failed", "validation failed")
				return
			}
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.online {
				problem(w, 503, "device.not_found", axis.name+": device not found")
				return
			}
			axis.set(&d.pos, v)
			d.moves = append(d.moves, fmt.Sprintf("%s %d", axis.name, v))
			if d.onMove != nil {
				d.onMove()
			}
			d.action(w, axis.name+" moved", true)
		})
	}
	for _, cmd := range []struct{ path, mode string }{{"privacy", "privacy"}, {"idle", "idle"}} {
		m.HandleFunc("POST /api/"+cmd.path, func(w http.ResponseWriter, _ *http.Request) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.online {
				// Like emeet-pixyd: the write fails and the intent stays.
				problem(w, 503, "device.not_found", cmd.path+": device not found")
				return
			}
			d.mode = cmd.mode
			d.modes = append(d.modes, cmd.mode)
			d.action(w, "camera: "+cmd.mode, false)
		})
	}
	for _, cmd := range []struct {
		path string
		on   bool
	}{{"gesture-on", true}, {"gesture-off", false}} {
		// Like emeet-pixyd: the camera mode is not checked.
		m.HandleFunc("POST /api/"+cmd.path, func(w http.ResponseWriter, _ *http.Request) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.online {
				problem(w, 503, "device.not_found", fmt.Sprintf("%s enable=%v: device not found", cmd.path, cmd.on))
				return
			}
			d.gesture = cmd.on
			if !d.ignoreGestureWrites {
				d.camGesture = cmd.on
			}
			d.gestures = append(d.gestures, cmd.path)
			msg := "gesture control disabled"
			if cmd.on {
				msg = "gesture control enabled"
			}
			d.action(w, msg, false)
		})
	}
	m.HandleFunc("POST /api/sync", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.online {
			problem(w, 503, "device.not_found", "sync: device not found")
			return
		}
		// Like emeet-pixyd: the camera mode is re-asserted (unchanged here),
		// the gesture setting adopted from the camera.
		d.syncs++
		d.gesture = d.camGesture
		d.action(w, "synced", false)
	})
	m.HandleFunc("POST /api/center", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.online {
			problem(w, 503, "device.not_found", "center: device not found")
			return
		}
		d.pos = position{Zoom: 100}
		d.moves = append(d.moves, "center")
		d.action(w, "centered", true)
	})
	m.HandleFunc("GET /api/preset", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		names := make([]string, 0, len(d.presets))
		for n := range d.presets {
			names = append(names, n)
		}
		sort.Strings(names)
		list := make([]map[string]any, 0, len(names))
		for _, n := range names {
			list = append(list, map[string]any{"name": n, "position": d.presets[n]})
		}
		writeJSON(w, 200, map[string]any{"limit": 16, "presets": list})
	})
	m.HandleFunc("POST /api/preset/{verb}/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		d.mu.Lock()
		defer d.mu.Unlock()
		switch r.PathValue("verb") {
		case "save":
			if _, exists := d.presets[name]; !exists && len(d.presets) >= 16 {
				problem(w, 422, "preset.limit", "preset save: limit reached")
				return
			}
			d.presets[name] = d.pos
			d.action(w, "preset saved", false)
		case "load":
			p, ok := d.presets[name]
			if !ok {
				problem(w, 404, "preset.not_found", "preset load "+name+": preset not found")
				return
			}
			if !d.online {
				problem(w, 503, "device.not_found", "preset load: device not found")
				return
			}
			d.pos = p
			d.moves = append(d.moves, "preset "+name)
			d.action(w, "preset loaded", true)
		case "delete":
			if _, ok := d.presets[name]; !ok {
				problem(w, 404, "preset.not_found", "preset delete "+name+": preset not found")
				return
			}
			delete(d.presets, name)
			d.action(w, "preset deleted", false)
		default:
			http.NotFound(w, r)
		}
	})
	return m
}

// action answers an Action; d.mu must be held.
func (d *Daemon) action(w http.ResponseWriter, msg string, withPos bool) {
	a := map[string]any{"message": msg, "status": d.status()}
	if withPos {
		a["ptz"] = d.pos
	}
	writeJSON(w, 200, a)
}
