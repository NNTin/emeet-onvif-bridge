package onvif

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// PTZOptions tune the PTZ emulation. emeet-pixyd only moves to absolute
// positions and does not report whether the motors are still moving, so the
// bridge emulates continuous moves with absolute steps and estimates the
// move status from the motor speeds.
type PTZOptions struct {
	// PanSpeed and TiltSpeed are the motor speeds in degrees per second,
	// ZoomSpeed in percent per second. A continuous move at velocity 1
	// moves at this speed; MoveStatus assumes it for every move.
	PanSpeed  float64
	TiltSpeed float64
	ZoomSpeed float64
	// Settle is added to every estimated move time (command latency and
	// motor ramp).
	Settle time.Duration
	// Tick is the interval of continuous-move steps.
	Tick time.Duration
	// DefaultTimeout ends a continuous move that is not stopped; it is the
	// profile's DefaultPTZTimeout.
	DefaultTimeout time.Duration
}

// DefaultPTZOptions were measured on a wired PIXY (docs/hardware.md): pan
// and tilt move at about 50 degrees per second, zoom changes almost at once,
// and motion starts 0.2-0.3 s after a command and needs a few tenths of a
// second to stop.
var DefaultPTZOptions = PTZOptions{
	PanSpeed:       50,
	TiltSpeed:      50,
	ZoomSpeed:      100,
	Settle:         500 * time.Millisecond,
	Tick:           150 * time.Millisecond,
	DefaultTimeout: 10 * time.Second,
}

func (o PTZOptions) withDefaults() PTZOptions {
	d := DefaultPTZOptions
	if o.PanSpeed > 0 {
		d.PanSpeed = o.PanSpeed
	}
	if o.TiltSpeed > 0 {
		d.TiltSpeed = o.TiltSpeed
	}
	if o.ZoomSpeed > 0 {
		d.ZoomSpeed = o.ZoomSpeed
	}
	if o.Settle > 0 {
		d.Settle = o.Settle
	}
	if o.Tick > 0 {
		d.Tick = o.Tick
	}
	if o.DefaultTimeout > 0 {
		d.DefaultTimeout = o.DefaultTimeout
	}
	return d
}

// axis indexes.
const (
	axPan = iota
	axTilt
	axZoom
)

type axisLimits struct{ lo, hi float64 }

var limits = [3]axisLimits{
	{pixyd.PanMin, pixyd.PanMax},
	{pixyd.TiltSafeMin, pixyd.TiltMax},
	{pixyd.ZoomMin, pixyd.ZoomMax},
}

// mover runs continuous moves and tracks the move status.
type mover struct {
	cam   Camera
	opts  PTZOptions
	log   *slog.Logger
	now   func() time.Time
	guard func(ctx context.Context) error

	// cmd serializes the commands sent to the camera: a continuous-move
	// step holds it while it sends and re-checks gen once it has it, and a
	// discrete move makes running steps stale, then holds it until its own
	// commands are sent, so no stale step can follow a discrete move.
	// Lock order: cmd before mu.
	cmd sync.Mutex

	mu       sync.Mutex
	running  bool
	gen      int        // incremented by every stop or new discrete move
	vel      [3]float64 // generic velocity per axis, -1..1
	target   [3]float64 // device units, fractional
	sent     [3]int     // last value sent per axis
	deadline time.Time
	// ptUntil and zUntil are when the last commanded pan/tilt and zoom
	// moves are estimated to have finished.
	ptUntil, zUntil time.Time
}

func newMover(cam Camera, opts PTZOptions, log *slog.Logger, now func() time.Time, guard func(context.Context) error) *mover {
	return &mover{cam: cam, opts: opts.withDefaults(), log: log, now: now, guard: guard}
}

func (m *mover) speed(axis int) float64 {
	switch axis {
	case axPan:
		return m.opts.PanSpeed
	case axTilt:
		return m.opts.TiltSpeed
	default:
		return m.opts.ZoomSpeed
	}
}

// noteMove records a commanded move from one position to another for the
// move status estimate. m.mu must be held.
func (m *mover) noteMoveLocked(from, to pixyd.Position) {
	now := m.now()
	pt := math.Max(math.Abs(float64(to.Pan-from.Pan))/m.opts.PanSpeed, math.Abs(float64(to.Tilt-from.Tilt))/m.opts.TiltSpeed)
	z := math.Abs(float64(to.Zoom-from.Zoom)) / m.opts.ZoomSpeed
	if pt > 0 {
		if until := now.Add(seconds(pt) + m.opts.Settle); until.After(m.ptUntil) {
			m.ptUntil = until
		}
	}
	if z > 0 {
		if until := now.Add(seconds(z) + m.opts.Settle); until.After(m.zUntil) {
			m.zUntil = until
		}
	}
}

func (m *mover) noteMove(from, to pixyd.Position) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.noteMoveLocked(from, to)
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// moving reports the estimated move status of pan/tilt and zoom. The
// estimate (travel time from the configured motor speeds) is a stopgap:
// MoveStatus should come from emeet-pixyd's settled flag and target age once
// NNTin/emeet-pixyd#5 provides them, and this estimate then goes.
func (m *mover) moving() (panTilt, zoom bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	panTilt = now.Before(m.ptUntil) || (m.running && (m.vel[axPan] != 0 || m.vel[axTilt] != 0))
	zoom = now.Before(m.zUntil) || (m.running && m.vel[axZoom] != 0)
	return panTilt, zoom
}

// stop ends the continuous movement of the given axes.
func (m *mover) stop(panTilt, zoom bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if panTilt {
		m.vel[axPan], m.vel[axTilt] = 0, 0
	}
	if zoom {
		m.vel[axZoom] = 0
	}
}

// beginDiscrete ends any continuous movement before a discrete move. It
// waits for a continuous-move step in flight, and holds off later steps
// until the returned function is called, after the discrete move's
// commands are sent.
func (m *mover) beginDiscrete() (end func()) {
	// Make running steps stale first, so none sends once it gets cmd.
	m.mu.Lock()
	m.vel = [3]float64{}
	m.running = false
	m.gen++
	m.mu.Unlock()
	m.cmd.Lock()
	return m.cmd.Unlock
}

// continuous starts or changes a continuous move. Velocities are generic,
// -1..1; an axis without a velocity stops.
//
// The start position is read from emeet-pixyd every time, also when a
// continuous move is already running: gesture control, the camera's own
// tracking, presets stored in the camera or a reconnect can move the head
// without the bridge, so the bridge's own idea of where it is cannot be
// trusted. The read happens under cmd, so no step is in flight and pixyd
// reports at least the last commanded position. A running move is replaced
// by a new run from that position; its old steps go stale.
func (m *mover) continuous(ctx context.Context, vel [3]float64, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = m.opts.DefaultTimeout
	}
	m.cmd.Lock()
	defer m.cmd.Unlock()
	from, err := m.cam.Position(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vel = vel
	m.deadline = m.now().Add(timeout)
	safe := safePosition(from)
	m.target = [3]float64{float64(safe.Pan), float64(safe.Tilt), float64(safe.Zoom)}
	m.sent = [3]int{safe.Pan, safe.Tilt, safe.Zoom}
	m.running = true
	m.gen++
	go m.run(m.gen)
	return nil
}

func (m *mover) run(gen int) {
	ticker := time.NewTicker(m.opts.Tick)
	defer ticker.Stop()
	last := m.now()
	for range ticker.C {
		m.mu.Lock()
		if m.gen != gen || !m.running {
			m.mu.Unlock()
			return
		}
		now := m.now()
		dt := now.Sub(last).Seconds()
		last = now
		if !now.Before(m.deadline) {
			m.vel = [3]float64{}
		}
		var send [3]bool
		var values [3]int
		active := false
		for a := 0; a < 3; a++ {
			v := m.vel[a]
			if v == 0 {
				continue
			}
			t := m.target[a] + v*m.speed(a)*dt
			if t <= limits[a].lo || t >= limits[a].hi {
				t = clampF(t, limits[a].lo, limits[a].hi)
				m.vel[a] = 0 // reached the end of the range
			} else {
				active = true
			}
			m.target[a] = t
			if r := int(math.Round(t)); r != m.sent[a] {
				send[a], values[a] = true, r
			}
		}
		if !active && !send[axPan] && !send[axTilt] && !send[axZoom] {
			m.running = false
			m.mu.Unlock()
			return
		}
		from := pixyd.Position{Pan: m.sent[axPan], Tilt: m.sent[axTilt], Zoom: m.sent[axZoom]}
		m.mu.Unlock()
		if !send[axPan] && !send[axTilt] && !send[axZoom] {
			continue // less than a step this tick
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		// Send under cmd, unless a stop or a discrete move came first.
		m.cmd.Lock()
		m.mu.Lock()
		stale := m.gen != gen
		m.mu.Unlock()
		if stale {
			m.cmd.Unlock()
			cancel()
			return
		}
		// Re-check privacy, tracking, gesture control and offline
		// before every step.
		if err := m.guard(ctx); err != nil {
			m.cmd.Unlock()
			cancel()
			m.log.Info("onvif: continuous move stopped", "reason", err)
			m.endRun(gen)
			return
		}
		to := from
		failed := false
		for a, set := range [3]func(context.Context, int) (pixyd.MoveResult, error){m.cam.SetPan, m.cam.SetTilt, m.cam.SetZoom} {
			if !send[a] {
				continue
			}
			if _, err := set(ctx, values[a]); err != nil {
				m.log.Warn("onvif: continuous move step failed", "error", err)
				failed = true
				break
			}
			switch a {
			case axPan:
				to.Pan = values[a]
			case axTilt:
				to.Tilt = values[a]
			case axZoom:
				to.Zoom = values[a]
			}
		}
		cancel()
		m.mu.Lock()
		if m.gen == gen {
			m.sent = [3]int{to.Pan, to.Tilt, to.Zoom}
			m.noteMoveLocked(from, to)
		}
		m.mu.Unlock()
		m.cmd.Unlock()
		if failed {
			m.endRun(gen)
			return
		}
	}
}

func (m *mover) endRun(gen int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen == gen {
		m.vel = [3]float64{}
		m.running = false
	}
}
