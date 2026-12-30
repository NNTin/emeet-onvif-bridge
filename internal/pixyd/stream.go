package pixyd

import (
	"context"
	"io"
	"mime"
	"net/http"
)

// StreamContentType is the media type of emeet-pixyd's live view.
const StreamContentType = "multipart/x-mixed-replace"

// StreamRefusalCodes are the problem codes emeet-pixyd answers GET
// /api/stream with (HTTP 503) when it cannot stream: the codes the pinned
// provider spec lists, then two of builds before NNTin/emeet-pixyd#4, which
// served one client at a time (stream.in_use while another client streamed,
// stream.retry_cooldown inside the 1 s spawn cooldown). All of them are
// temporary from the consumer's point of view: the reader (go2rtc) retries
// later. A code not in this list is treated the same way; see
// contracts/README.md.
var StreamRefusalCodes = []string{
	"stream.no_device",
	"stream.privacy",
	"stream.ffmpeg_missing",
	"stream.start_error",
	"stream.pipe_error",
	"stream.no_first_frame",
	"stream.not_supported",
	"stream.shutdown",
	"stream.in_use",
	"stream.retry_cooldown",
}

// Stream is an open live view.
type Stream struct {
	// ContentType is the full Content-Type, with the multipart boundary.
	ContentType string
	// Body is the multipart MJPEG stream; the caller must close it.
	Body io.ReadCloser
}

// OpenStream sends GET /api/stream, the request go2rtc reads the live view
// with. The bridge itself does not read the stream (go2rtc is the only reader
// in the deployment); OpenStream exists
// so that the contract tests cover the request go2rtc depends on.
//
// A refusal is returned as an *Error with HTTP status 503 and one of
// StreamRefusalCodes (or a code pixyd adds later). The Client's HTTP timeout
// also bounds reading the body.
func (c *Client) OpenStream(ctx context.Context) (*Stream, error) {
	resp, err := c.api.GetStream(ctx)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, problem(resp, body)
	}
	ct := resp.Header.Get("Content-Type")
	if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != StreamContentType {
		resp.Body.Close()
		return nil, &Error{
			HTTPStatus: resp.StatusCode,
			Title:      http.StatusText(resp.StatusCode),
			Detail:     "unexpected stream content type " + ct,
			Code:       "bridge.unexpected_response",
		}
	}
	return &Stream{ContentType: ct, Body: resp.Body}, nil
}
