// Package privacy makes Frigate's camera on/off switch the camera's privacy
// switch: off puts emeet-pixyd into privacy mode (lens covered, no stream),
// on leaves privacy for idle (lens open, head still). The bridge stays out
// of the video path; it only reads Frigate's switch and writes pixyd's mode.
//
// Privacy is the safe state, and the rules are asymmetric:
//
//   - Entering privacy is level-triggered and immediate. Whenever the switch
//     reads off (or Frigate does not know the camera, or Frigate cannot be
//     read for longer than Grace, or was never read since startup), every
//     poll makes sure pixyd is in privacy, also when something else opened
//     the lens meanwhile.
//   - Leaving privacy is edge-triggered and debounced. The lens is opened
//     only after the switch has read on for OnDelay, and only when there is
//     a reason to: the switch went from off to on, the follower started, or
//     pixyd came back after it could not be reached (a restart can reset its
//     mode). A privacy set by someone else (pixyd's web UI, its automatic
//     mode) while the switch is on is respected until the switch is turned
//     off and on again in Frigate.
//   - Tracking, which keeps the lens open, is left alone while the switch is
//     on.
//   - While the switch is off, hand-gesture control is switched off too
//     (best effort): what a gesture does in privacy mode is undocumented.
//     The setting is read back from the camera (sync, then status); a
//     camera that ignores gesture-off (pixyd before 9cec943,
//     NNTin/emeet-pixyd#8) is logged once and not retried until gesture control reads off or the switch goes on.
//
// Writes that fail (pixyd unreachable, or 503 device.not_found while the
// camera is unplugged) are retried on the next poll.
package privacy

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/frigate"
	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// Switch is the camera's on/off switch; *frigate.Client implements it.
type Switch interface {
	CameraEnabled(ctx context.Context) (bool, error)
}

// Camera is what the follower needs from emeet-pixyd; *pixyd.Client
// implements it.
type Camera interface {
	Status(ctx context.Context) (pixyd.Status, error)
	EnablePrivacy(ctx context.Context) (pixyd.MoveResult, error)
	Idle(ctx context.Context) (pixyd.MoveResult, error)
	DisableGesture(ctx context.Context) (pixyd.MoveResult, error)
	Sync(ctx context.Context) (pixyd.MoveResult, error)
}

// DefaultOnDelay is the suggested Options.OnDelay.
const DefaultOnDelay = 5 * time.Second

// Options tune the follower. Zero values take the defaults, except OnDelay.
type Options struct {
	// Interval is how often the switch and pixyd are read (default 3 s).
	// It bounds how long the lens stays open after the switch goes off.
	Interval time.Duration
	// Grace is how long the last answer from Frigate is trusted while
	// Frigate cannot be read; after it, the camera goes into privacy
	// (default 30 s). Frigate restarting or a network glitch shorter than
	// Grace does not cover the lens.
	Grace time.Duration
	// OnDelay is how long the switch must read on before the lens opens,
	// so that flapping never opens it; zero opens at once. DefaultOnDelay
	// is a good value: Frigate retries a failed stream every 10 s, so the
	// delay is not noticeable.
	OnDelay time.Duration
	// Timeout bounds each request (default 5 s).
	Timeout time.Duration
	Log     *slog.Logger
	Now     func() time.Time
}

func (o Options) withDefaults() Options {
	if o.Interval <= 0 {
		o.Interval = 3 * time.Second
	}
	if o.Grace <= 0 {
		o.Grace = 30 * time.Second
	}
	if o.OnDelay < 0 {
		o.OnDelay = 0
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Follower keeps pixyd's privacy mode in line with the switch.
type Follower struct {
	sw   Switch
	cam  Camera
	opts Options

	started  bool
	lastRead time.Time // last successful read of the switch
	want     bool      // the switch, as last decided
	onSince  time.Time // when want became true
	armed    bool      // the lens should be opened once want is stable
	pixydOK  bool      // pixyd answered the last status read
	respect  bool      // logged that a privacy set elsewhere is respected
	// gestureStuck: the camera did not take gesture-off; not retried until
	// gesture control reads off or the switch goes on.
	gestureStuck bool
	why          string // reason for the current want, for the log
}

// New returns a follower. Run starts it.
func New(sw Switch, cam Camera, opts Options) *Follower {
	return &Follower{sw: sw, cam: cam, opts: opts.withDefaults()}
}

// Run polls until ctx ends. The first poll runs at once.
func (f *Follower) Run(ctx context.Context) {
	t := time.NewTicker(f.opts.Interval)
	defer t.Stop()
	for {
		f.step(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// step reads the switch and pixyd once and writes pixyd's mode if needed.
func (f *Follower) step(ctx context.Context) {
	now := f.opts.Now()
	f.decide(ctx, now)

	sctx, cancel := context.WithTimeout(ctx, f.opts.Timeout)
	defer cancel()
	st, err := f.cam.Status(sctx)
	if err != nil {
		if f.pixydOK || !f.started {
			f.opts.Log.Warn("privacy: emeet-pixyd status unavailable; retrying", "error", err)
		}
		f.pixydOK = false
		f.started = true
		return
	}
	if !f.pixydOK && f.started {
		// pixyd is back; a restart may have reset its mode.
		f.opts.Log.Info("privacy: emeet-pixyd reachable again")
		f.armed = true
	}
	f.pixydOK = true
	f.started = true

	if !f.want {
		f.respect = false
		if !st.Online || !st.Controllable {
			// The writes would fail; pixyd re-asserts its intent when the
			// camera comes back, and the next poll corrects it.
			return
		}
		if st.Mode != pixyd.ModePrivacy {
			f.opts.Log.Info("privacy: covering the lens", "reason", f.why, "mode", st.Mode)
			if _, err := f.cam.EnablePrivacy(sctx); err != nil {
				f.opts.Log.Warn("privacy: could not cover the lens; retrying", "error", err)
				return
			}
		}
		f.gestureOff(sctx, st.Gesture)
		return
	}
	f.gestureStuck = false

	switch {
	case st.Mode != pixyd.ModePrivacy:
		// Open already (idle, or tracking chosen elsewhere): nothing to do.
		f.armed = false
		f.respect = false
	case !f.armed:
		if !f.respect {
			f.opts.Log.Info("privacy: privacy was set outside the bridge while the camera is on in Frigate; " +
				"leaving it. Switch the camera off and on in Frigate to open the lens.")
			f.respect = true
		}
	case now.Sub(f.onSince) < f.opts.OnDelay:
		// Wait until the switch has been on long enough.
	case !st.Online || !st.Controllable:
		// Retry once the camera is back.
	default:
		f.opts.Log.Info("privacy: opening the lens", "reason", f.why)
		if _, err := f.cam.Idle(sctx); err != nil {
			f.opts.Log.Warn("privacy: could not open the lens; retrying", "error", err)
			return
		}
		f.armed = false
	}
}

// gestureOff switches hand-gesture control off while the camera is to be in
// privacy, and reads the setting back. Best effort: privacy does not
// depend on it.
func (f *Follower) gestureOff(ctx context.Context, on bool) {
	if !on {
		f.gestureStuck = false
		return
	}
	if f.gestureStuck {
		return
	}
	f.opts.Log.Info("privacy: switching gesture control off")
	if _, err := f.cam.DisableGesture(ctx); err != nil {
		f.opts.Log.Warn("privacy: could not switch gesture control off; retrying", "error", err)
		return
	}
	if _, err := f.cam.Sync(ctx); err != nil {
		f.opts.Log.Warn("privacy: gesture-off sent, but the camera's setting could not be read back; retrying", "error", err)
		return
	}
	st, err := f.cam.Status(ctx)
	if err != nil {
		f.opts.Log.Warn("privacy: gesture-off sent, but the camera's setting could not be read back; retrying", "error", err)
		return
	}
	if st.Gesture {
		f.opts.Log.Warn("privacy: the camera did not accept gesture-off; gesture control stays on in privacy mode " +
			"(known firmware/pixyd limitation; switch it off with the camera's own app)")
		f.gestureStuck = true
	}
}

// decide reads the switch and updates want.
func (f *Follower) decide(ctx context.Context, now time.Time) {
	rctx, cancel := context.WithTimeout(ctx, f.opts.Timeout)
	defer cancel()
	on, err := f.sw.CameraEnabled(rctx)
	want, why := on, "the camera is switched off in Frigate"
	if on {
		why = "the camera is switched on in Frigate"
	}
	switch {
	case err == nil:
		f.lastRead = now
	case errors.Is(err, frigate.ErrNoCamera):
		// A definite answer: Frigate has no such camera.
		f.lastRead = now
		want, why = false, "Frigate has no camera of that name"
		f.opts.Log.Warn("privacy: "+why, "error", err)
	case !f.lastRead.IsZero() && now.Sub(f.lastRead) < f.opts.Grace:
		// Trust the last answer for a while.
		f.opts.Log.Debug("privacy: Frigate not readable; keeping the last state", "error", err)
		return
	default:
		want, why = false, "Frigate cannot be read"
		if f.want || !f.started {
			f.opts.Log.Warn("privacy: Frigate cannot be read; the camera stays in privacy", "error", err)
		}
	}
	if want && (!f.want || !f.started) {
		// Switched on (or on at startup): open once stable.
		f.onSince = now
		f.armed = true
	}
	if !want {
		f.armed = false
	}
	f.want, f.why = want, why
}
