// Package onvif implements the ONVIF services the bridge offers: Device and
// Media (ver10), PTZ (ver20) and the snapshot endpoint. Only the operations Frigate and
// common ONVIF clients use are implemented; anything else is answered with
// an ActionNotSupported fault.
package onvif

import (
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/soap"
	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/wsse"
	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// Service endpoint paths.
const (
	DevicePath = "/onvif/device_service"
	MediaPath  = "/onvif/media_service"
	// SnapshotPath is where GetSnapshotUri points by default.
	SnapshotPath = "/onvif/snapshot.jpg"
)

// maxRequestBytes bounds a SOAP request.
const maxRequestBytes = 1 << 20

// StatusSource reports the emeet-pixyd status; *pixyd.Client implements it.
type StatusSource interface {
	Status(ctx context.Context) (pixyd.Status, error)
}

// Video describes the stream the bridge advertises. The bridge does not
// produce it: go2rtc serves pixyd's MJPEG as RTSP.
type Video struct {
	Width     int
	Height    int
	FrameRate int
}

// Options configure a Server.
type Options struct {
	Credentials wsse.Credentials

	// AdvertiseHost is the IP address put into service addresses and stream
	// URIs. Empty: the local address of the client's connection, which is
	// by construction an address the client can reach.
	AdvertiseHost string
	// AdvertisePort is the ONVIF port put into service addresses. Zero: the
	// local port of the client's connection.
	AdvertisePort int

	// RTSPHost is the IP address of the RTSP server (go2rtc) in stream
	// URIs. Empty: the advertised host. Set it when go2rtc runs on another
	// machine than the bridge (for example on the camera host while the
	// bridge reaches emeet-pixyd through an SSH forward).
	RTSPHost     string
	RTSPPort     int    // port of the RTSP server (go2rtc)
	RTSPPath     string // stream path on the RTSP server, without leading slash
	SnapshotPath string // HTTP path of the snapshot on the ONVIF port
	// SnapshotSource is the URL one JPEG frame is fetched from for each
	// snapshot request, normally go2rtc's frame endpoint on loopback.
	// Empty: no snapshots (GetSnapshotUri is not offered).
	SnapshotSource string

	Video Video

	// Pixyd is the camera. It provides the model and version for
	// GetDeviceInformation and, when set, enables the PTZ service.
	Pixyd Camera
	// PTZ tunes the PTZ emulation (zero values: DefaultPTZOptions).
	PTZ PTZOptions
	// GesturePresets, when enabled, adds two pseudo-presets that switch
	// the camera's hand-gesture control (see gesture.go).
	GesturePresets GesturePresets

	Hostname      string
	SerialNumber  string
	BridgeVersion string

	Log *slog.Logger
	// Now is the clock (nil: time.Now).
	Now func() time.Time
}

type handlerFunc func(c *call) (soap.Node, error)

type operation struct {
	authless bool
	handle   handlerFunc
}

// service is one ONVIF service the server offers.
type service struct {
	namespace string
	path      string
	// capabilities renders the tt:Capabilities entry of GetCapabilities
	// (nil: none) and serviceCapabilities the service's own Capabilities
	// element for GetServices.
	capability          func(c *call) soap.Node
	serviceCapabilities func(c *call) soap.Node
	// category is the GetCapabilities category name.
	category string
}

// Server answers ONVIF SOAP requests.
type Server struct {
	opts     Options
	verifier *wsse.Verifier
	log      *slog.Logger
	now      func() time.Time
	ops      map[xml.Name]operation
	services []service
	// profileExtras render extra configurations appended to the media
	// profile (the PTZ service adds its PTZConfiguration).
	profileExtras []func() soap.Node
	ptz           *ptzService

	nonceKey       []byte // signs HTTP Digest nonces
	snapshotClient *http.Client
}

// New returns a server with the Device and Media services, and the PTZ
// service when opts.Pixyd is set.
func New(opts Options) (*Server, error) {
	opts.Credentials.Username = strings.TrimSpace(opts.Credentials.Username)
	opts.Credentials.Password = strings.TrimSpace(opts.Credentials.Password)
	if opts.Credentials.Username == "" || opts.Credentials.Password == "" {
		return nil, errors.New("onvif: a username and a password are required")
	}
	if opts.AdvertiseHost != "" && net.ParseIP(opts.AdvertiseHost) == nil {
		return nil, errors.New("onvif: the advertised host must be an IP address (Frigate's pod has no DNS)")
	}
	if opts.RTSPHost != "" && net.ParseIP(opts.RTSPHost) == nil {
		return nil, errors.New("onvif: the RTSP host must be an IP address (Frigate's pod has no DNS)")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if err := opts.GesturePresets.validate(); err != nil {
		return nil, err
	}
	if opts.Video.Width == 0 {
		opts.Video = Video{Width: 640, Height: 360, FrameRate: 20}
	}
	s := &Server{
		opts:     opts,
		verifier: wsse.NewVerifier(opts.Credentials, opts.Now),
		log:      opts.Log,
		now:      opts.Now,
		ops:      map[xml.Name]operation{},
	}
	s.nonceKey = make([]byte, 32)
	if _, err := rand.Read(s.nonceKey); err != nil {
		return nil, err
	}
	s.snapshotClient = &http.Client{
		Timeout: snapshotTimeout,
		// The source is a fixed loopback URL; do not follow it elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if opts.SnapshotSource != "" && opts.SnapshotPath == "" {
		s.opts.SnapshotPath = SnapshotPath
	}
	s.registerDevice()
	s.registerMedia()
	if opts.Pixyd != nil {
		s.registerPTZ(opts.Pixyd)
	}
	return s, nil
}

func (s *Server) handle(ns, name string, authless bool, h handlerFunc) {
	s.ops[xml.Name{Space: ns, Local: name}] = operation{authless: authless, handle: h}
}

// Handler returns the HTTP handler for all service endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, svc := range s.services {
		mux.HandleFunc(svc.path, s.serveSOAP)
	}
	if s.snapshots() {
		mux.HandleFunc("GET "+s.opts.SnapshotPath, s.serveSnapshot)
	}
	return mux
}

// call is the context of one SOAP request.
type call struct {
	ctx     context.Context
	req     *soap.Request
	host    string // advertised host IP (net.JoinHostPort brackets IPv6)
	port    int    // advertised ONVIF port
	srv     *Server
	request *http.Request
}

func (c *call) decode(v any) error {
	if err := c.req.Decode(v); err != nil {
		return soap.WellFormed(err.Error())
	}
	return nil
}

func (c *call) url(scheme string, port int, path string) string {
	return scheme + "://" + net.JoinHostPort(c.host, strconv.Itoa(port)) + path
}

func (c *call) serviceURL(path string) string { return c.url("http", c.port, path) }

func (s *Server) serveSOAP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "ONVIF services accept SOAP requests by POST", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		soap.WriteFault(w, soap.SOAP12, soap.WellFormed("request body too large or unreadable"))
		return
	}
	req, err := soap.Parse(body)
	if err != nil {
		soap.WriteFault(w, soap.SOAP12, soap.WellFormed(err.Error()))
		return
	}
	op, ok := s.ops[req.Operation]
	if !ok {
		s.log.Debug("onvif: unsupported operation", "op", req.Operation.Local, "ns", req.Operation.Space)
		soap.WriteFault(w, req.Version, soap.ActionNotSupported(req.Operation.Local))
		return
	}
	if !op.authless {
		var token *wsse.UsernameToken
		if req.Security != nil {
			token = req.Security.UsernameToken
		}
		if err := s.verifier.Verify(token); err != nil {
			s.log.Warn("onvif: authentication failed", "op", req.Operation.Local, "remote", r.RemoteAddr, "reason", err)
			fault := soap.NotAuthorized()
			if errors.Is(err, wsse.ErrPasswordText) {
				fault.Reason = "PasswordText is refused: send the password as a WS-Security PasswordDigest. " +
					"In Frigate, do not set onvif.tls_insecure for this camera."
			}
			soap.WriteFault(w, req.Version, fault)
			return
		}
	}
	c := &call{ctx: r.Context(), req: req, srv: s, request: r}
	c.host, c.port = s.advertised(r)
	resp, err := op.handle(c)
	if err != nil {
		var f *soap.Fault
		if !errors.As(err, &f) {
			s.log.Error("onvif: operation failed", "op", req.Operation.Local, "error", err)
			f = &soap.Fault{Receiver: true, Subcodes: []string{"ter:Action"}, Reason: "internal error"}
		}
		soap.WriteFault(w, req.Version, f)
		return
	}
	s.log.Debug("onvif: answered", "op", req.Operation.Local)
	soap.Write(w, req.Version, http.StatusOK, resp)
}

// advertised returns the host and ONVIF port to put into addresses.
func (s *Server) advertised(r *http.Request) (string, int) {
	host, port := s.opts.AdvertiseHost, s.opts.AdvertisePort
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if h, p, err := net.SplitHostPort(local.String()); err == nil {
			if host == "" {
				host = h
			}
			if port == 0 {
				port, _ = strconv.Atoi(p)
			}
		}
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if port == 0 {
		port = 80
	}
	return host, port
}

func itoa(i int) string { return strconv.Itoa(i) }

// localIP is the IP the client connected to.
func (c *call) localIP() net.IP {
	if local, ok := c.request.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if h, _, err := net.SplitHostPort(local.String()); err == nil {
			return net.ParseIP(h)
		}
	}
	return nil
}

// snapshots reports whether the snapshot endpoint is offered.
func (s *Server) snapshots() bool { return s.opts.SnapshotSource != "" }
