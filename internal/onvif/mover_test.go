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
	m.continuous(pixyd.Position{Zoom: 100}, [3]float64{1, 0, 0}, time.Minute)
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
