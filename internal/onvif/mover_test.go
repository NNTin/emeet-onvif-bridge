package onvif

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// blockingCamera records pan commands; the first one blocks until release
// is closed.
type blockingCamera struct {
	Camera
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	pans    []int
}

func (c *blockingCamera) Position(context.Context) (pixyd.Position, error) {
	return pixyd.Position{Zoom: 100}, nil
}

func (c *blockingCamera) SetPan(_ context.Context, pan int) (pixyd.MoveResult, error) {
	first := false
	c.once.Do(func() { first = true })
	if first {
		close(c.entered)
		<-c.release
	}
	c.mu.Lock()
	c.pans = append(c.pans, pan)
	c.mu.Unlock()
	return pixyd.MoveResult{}, nil
}

func TestNoStaleStepAfterDiscreteMove(t *testing.T) {
	cam := &blockingCamera{entered: make(chan struct{}), release: make(chan struct{})}
	m := newMover(cam, fastPTZ, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now,
		func(context.Context) error { return nil })
	if err := m.continuous(context.Background(), [3]float64{1, 0, 0}, time.Minute); err != nil {
		t.Fatal(err)
	}
	<-cam.entered // a continuous step is in flight

	done := make(chan struct{})
	go func() {
		end := m.beginDiscrete()
		cam.SetPan(context.Background(), -100) // the discrete move
		end()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the discrete move did not wait for the step in flight")
	case <-time.After(30 * time.Millisecond):
	}
	close(cam.release)
	<-done
	time.Sleep(50 * time.Millisecond) // later ticks must not send
	cam.mu.Lock()
	defer cam.mu.Unlock()
	if n := len(cam.pans); n != 2 || cam.pans[n-1] != -100 {
		t.Errorf("pan commands %v, want the stale step then -100 last", cam.pans)
	}
}

// scriptedCamera reports a position set by the test and records pan
// commands without moving.
type scriptedCamera struct {
	Camera
	mu   sync.Mutex
	pos  pixyd.Position
	pans []int
}

func (c *scriptedCamera) Position(context.Context) (pixyd.Position, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pos, nil
}

func (c *scriptedCamera) SetPan(_ context.Context, pan int) (pixyd.MoveResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pans = append(c.pans, pan)
	return pixyd.MoveResult{}, nil
}

func (c *scriptedCamera) sent() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.pans...)
}

// A ContinuousMove while a continuous move runs starts from the position
// pixyd reports, not from the running move's target.
func TestContinuousRereadsWhileRunning(t *testing.T) {
	cam := &scriptedCamera{pos: pixyd.Position{Zoom: 100}}
	m := newMover(cam, fastPTZ, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now,
		func(context.Context) error { return nil })
	vel := [3]float64{0.1, 0, 0} // 60 degrees per second
	if err := m.continuous(context.Background(), vel, time.Minute); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "pan steps", func() bool { return len(cam.sent()) >= 2 })

	// The head is moved outside the bridge while the move runs.
	cam.mu.Lock()
	cam.pos = pixyd.Position{Pan: -100, Zoom: 100}
	cam.mu.Unlock()
	if err := m.continuous(context.Background(), vel, time.Minute); err != nil {
		t.Fatal(err)
	}
	n := len(cam.sent())
	waitFor(t, "steps after the re-read", func() bool { return len(cam.sent()) >= n+2 })
	m.stop(true, true)
	for _, pan := range cam.sent()[n:] {
		if pan < -100 || pan > -90 {
			t.Errorf("pan %d after the re-read, want steps from -100 (all: %v)", pan, cam.sent())
		}
	}
}
