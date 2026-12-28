package fakepixyd

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"strconv"
	"time"
)

// Synthetic frames: a moving gradient, never a camera image.
const (
	frameWidth    = 320
	frameHeight   = 180
	frameInterval = 200 * time.Millisecond
	boundary      = "frame" // as emeet-pixyd
)

func frame(n int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, frameWidth, frameHeight))
	for y := 0; y < frameHeight; y++ {
		for x := 0; x < frameWidth; x++ {
			img.Set(x, y, color.RGBA{uint8(x + 8*n), uint8(y + 4*n), uint8(128 + 16*n), 255})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 70})
	return b.Bytes()
}

// mediaRefusal answers the stream and snapshot 503s; d.mu must be held.
// Like emeet-pixyd, the snapshot checks privacy first and the stream the
// device first.
func (d *Daemon) mediaRefusal(w http.ResponseWriter, offlineCode string, deviceFirst bool) bool {
	switch {
	case deviceFirst && !d.online:
		problem(w, 503, offlineCode, "no camera device")
	case d.mode == "privacy":
		problem(w, 503, "stream.privacy", "camera in privacy mode")
	case !d.online:
		problem(w, 503, offlineCode, "no camera device")
	default:
		return false
	}
	return true
}

// SetStreamFrameLimit ends every stream after n frames (0: no limit), so a
// client that reads the whole body, like the pact verifier, gets an answer.
func (d *Daemon) SetStreamFrameLimit(n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.frameLimit = n
}

// Streams returns how many streams were served.
func (d *Daemon) Streams() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.streams
}

func (d *Daemon) serveSnapshot(w http.ResponseWriter, _ *http.Request) {
	d.mu.Lock()
	if d.mediaRefusal(w, "stream.no_frame", false) {
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	img := frame(0)
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(img)))
	w.Write(img)
}

// serveStream serves multipart MJPEG to one client at a time, like
// emeet-pixyd. It ends when the client leaves, privacy is switched on or
// the frame limit is reached.
func (d *Daemon) serveStream(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	// emeet-pixyd takes the stream slot before it checks the device.
	if d.streaming || d.otherReader {
		d.mu.Unlock()
		problem(w, 503, "stream.in_use", "stream already in use")
		return
	}
	if d.mediaRefusal(w, "stream.no_device", true) {
		d.mu.Unlock()
		return
	}
	d.streaming = true
	d.streams++
	limit := d.frameLimit
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
	w.Header().Set("Cache-Control", "no-store")
	flusher, _ := w.(http.Flusher)
	tick := time.NewTicker(frameInterval)
	defer tick.Stop()
	for n := 0; ; n++ {
		d.mu.Lock()
		stop := d.mode == "privacy" || !d.online
		d.mu.Unlock()
		if stop {
			return
		}
		img := frame(n % 16)
		if _, err := fmt.Fprintf(w, "--%s\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", boundary, len(img)); err != nil {
			return
		}
		if _, err := w.Write(append(img, '\r', '\n')); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
		if limit > 0 && n+1 >= limit {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}
