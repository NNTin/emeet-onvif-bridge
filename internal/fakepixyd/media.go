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
	boundary      = "fakepixydframe"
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
func (d *Daemon) mediaRefusal(w http.ResponseWriter, offlineCode string) bool {
	switch {
	case d.mode == "privacy":
		problem(w, 503, "stream.privacy", "privacy mode")
	case !d.online:
		problem(w, 503, offlineCode, "no camera device")
	default:
		return false
	}
	return true
}

// Streams returns how many streams were served.
func (d *Daemon) Streams() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.streams
}

func (d *Daemon) serveSnapshot(w http.ResponseWriter, _ *http.Request) {
	d.mu.Lock()
	if d.mediaRefusal(w, "stream.no_frame") {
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
// emeet-pixyd. It ends when the client leaves or privacy is switched on.
func (d *Daemon) serveStream(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	if d.mediaRefusal(w, "stream.no_device") {
		d.mu.Unlock()
		return
	}
	if d.streaming {
		d.mu.Unlock()
		problem(w, 503, "stream.in_use", "another client is streaming")
		return
	}
	d.streaming = true
	d.streams++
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
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}
