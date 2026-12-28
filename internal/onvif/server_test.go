package onvif

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/fakepixyd"
	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/soap"
	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/wsse"
	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

const (
	testUser     = "onvif"
	testPassword = "s3cret"
)

type testBridge struct {
	t     *testing.T
	url   string // base URL of the ONVIF server
	host  string // host:port of the ONVIF server
	pixyd *fakepixyd.Daemon
	srv   *Server
}

var nonceCounter atomic.Int64

func newTestBridge(t *testing.T, mutate func(*Options)) *testBridge {
	t.Helper()
	fake := fakepixyd.New(nil)
	pixydSrv := httptest.NewServer(fake)
	t.Cleanup(pixydSrv.Close)
	client, err := pixyd.New(pixydSrv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Credentials:    wsse.Credentials{Username: testUser, Password: testPassword},
		RTSPPort:       8554,
		RTSPPath:       "pixy",
		SnapshotPath:   SnapshotPath,
		SnapshotSource: pixydSrv.URL + "/api/snapshot",
		Pixyd:          client,
		Hostname:       "testhost",
		BridgeVersion:  "test",
	}
	if mutate != nil {
		mutate(&opts)
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testBridge{t: t, url: ts.URL, host: strings.TrimPrefix(ts.URL, "http://"), pixyd: fake, srv: srv}
}

// security renders a PasswordDigest UsernameToken header like zeep's.
func security(user, password string) string {
	nonce := []byte(fmt.Sprintf("nonce-%d-%d", time.Now().UnixNano(), nonceCounter.Add(1)))
	created := time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
	h := sha1.New()
	h.Write(nonce)
	h.Write([]byte(created))
	h.Write([]byte(password))
	return `<wsse:Security xmlns:wsse="` + wsse.NsWSSE + `" xmlns:wsu="` + wsse.NsWSU + `"><wsse:UsernameToken>` +
		`<wsse:Username>` + user + `</wsse:Username>` +
		`<wsse:Password Type="` + wsse.TypeDigest + `">` + base64.StdEncoding.EncodeToString(h.Sum(nil)) + `</wsse:Password>` +
		`<wsse:Nonce>` + base64.StdEncoding.EncodeToString(nonce) + `</wsse:Nonce>` +
		`<wsu:Created>` + created + `</wsu:Created></wsse:UsernameToken></wsse:Security>`
}

type response struct {
	status int
	body   string
}

// post sends an operation element (body XML using the prefixes declared
// below) to a service path.
func (b *testBridge) post(path, header, body string) response {
	b.t.Helper()
	env := `<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="` + soap.NsSOAP12 + `" ` +
		`xmlns:tds="` + soap.NsTDS + `" xmlns:trt="` + soap.NsTRT + `" xmlns:tt="` + soap.NsTT + `" xmlns:tptz="` + soap.NsTPTZ + `">` +
		`<s:Header>` + header + `</s:Header><s:Body>` + body + `</s:Body></s:Envelope>`
	resp, err := http.Post(b.url+path, "application/soap+xml; charset=utf-8", strings.NewReader(env))
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 && !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/soap+xml") {
		b.t.Errorf("content type %q", resp.Header.Get("Content-Type"))
	}
	return response{resp.StatusCode, string(data)}
}

func (b *testBridge) call(path, body string) response {
	b.t.Helper()
	return b.post(path, security(testUser, testPassword), body)
}

// ok checks a 200 answer that parses as XML, and returns its body.
func (r response) ok(t *testing.T) string {
	t.Helper()
	if r.status != 200 {
		t.Fatalf("status %d: %s", r.status, r.body)
	}
	if err := xml.Unmarshal([]byte(r.body), new(struct{})); err != nil {
		t.Fatalf("response is not well-formed: %v\n%s", err, r.body)
	}
	return r.body
}

func (r response) fault(t *testing.T, status int, subcode string) {
	t.Helper()
	if r.status != status || !strings.Contains(r.body, "<s:Value>"+subcode+"</s:Value>") {
		t.Errorf("want HTTP %d with %s, got %d: %s", status, subcode, r.status, r.body)
	}
}

func contains(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Errorf("response lacks %q:\n%s", p, body)
		}
	}
}

func TestNewRequiresCredentials(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Error("accepted empty credentials")
	}
	if _, err := New(Options{Credentials: wsse.Credentials{Username: "u", Password: "p"}, AdvertiseHost: "camera.local"}); err == nil {
		t.Error("accepted a host name as advertised host")
	}
}

// A password read with surrounding whitespace matches what clients send.
func TestCredentialsAreTrimmed(t *testing.T) {
	b := newTestBridge(t, func(o *Options) { o.Credentials.Password = " " + testPassword + "\n" })
	b.call(DevicePath, `<tds:GetDeviceInformation/>`).ok(t)
}

func TestSystemDateAndTimeNeedsNoAuth(t *testing.T) {
	b := newTestBridge(t, func(o *Options) {
		o.Now = func() time.Time { return time.Date(2026, 12, 28, 15, 4, 5, 0, time.UTC) }
	})
	body := b.post(DevicePath, "", `<tds:GetSystemDateAndTime/>`).ok(t)
	contains(t, body, "<tt:Hour>15</tt:Hour>", "<tt:Minute>4</tt:Minute>", "<tt:Year>2026</tt:Year>", "<tt:Month>12</tt:Month>")
}

func TestAuthRequired(t *testing.T) {
	b := newTestBridge(t, nil)
	b.post(DevicePath, "", `<tds:GetCapabilities/>`).fault(t, 400, "ter:NotAuthorized")
	b.post(DevicePath, security(testUser, "wrong"), `<tds:GetCapabilities/>`).fault(t, 400, "ter:NotAuthorized")
	b.post(MediaPath, security("admin", testPassword), `<trt:GetProfiles/>`).fault(t, 400, "ter:NotAuthorized")
}

func TestReplayRejected(t *testing.T) {
	b := newTestBridge(t, nil)
	h := security(testUser, testPassword)
	b.post(DevicePath, h, `<tds:GetCapabilities/>`).ok(t)
	b.post(DevicePath, h, `<tds:GetCapabilities/>`).fault(t, 400, "ter:NotAuthorized")
}

// PasswordText is refused, with the right password too, and the fault says
// why; nothing reaches the operation.
func TestPasswordTextRefused(t *testing.T) {
	b := newTestBridge(t, nil)
	for _, typ := range []string{` Type="` + wsse.TypeText + `"`, ""} {
		h := `<wsse:Security xmlns:wsse="` + wsse.NsWSSE + `"><wsse:UsernameToken><wsse:Username>onvif</wsse:Username>` +
			`<wsse:Password` + typ + `>s3cret</wsse:Password></wsse:UsernameToken></wsse:Security>`
		r := b.post(DevicePath, h, `<tds:GetDeviceInformation/>`)
		r.fault(t, 400, "ter:NotAuthorized")
		contains(t, r.body, "PasswordText is refused", "PasswordDigest")
		if strings.Contains(r.body, "GetDeviceInformationResponse") {
			t.Errorf("the operation ran: %s", r.body)
		}
	}
}

func TestUnsupportedAndMalformed(t *testing.T) {
	b := newTestBridge(t, nil)
	b.call(DevicePath, `<tds:SystemReboot/>`).fault(t, 500, "ter:ActionNotSupported")
	resp, err := http.Post(b.url+DevicePath, "application/soap+xml", strings.NewReader("<oops"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("malformed: status %d", resp.StatusCode)
	}
	get, err := http.Get(b.url + DevicePath)
	if err != nil {
		t.Fatal(err)
	}
	get.Body.Close()
	if get.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d", get.StatusCode)
	}
	big := bytes.Repeat([]byte("a"), maxRequestBytes+1)
	resp, err = http.Post(b.url+DevicePath, "application/soap+xml", bytes.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("oversized: status %d", resp.StatusCode)
	}
}

func TestCapabilitiesAdvertiseConnectionAddress(t *testing.T) {
	b := newTestBridge(t, nil)
	body := b.call(DevicePath, `<tds:GetCapabilities><tds:Category>All</tds:Category></tds:GetCapabilities>`).ok(t)
	contains(t, body,
		"<tt:XAddr>http://"+b.host+DevicePath+"</tt:XAddr>",
		"<tt:XAddr>http://"+b.host+MediaPath+"</tt:XAddr>",
		"<tt:RTP_RTSP_TCP>true</tt:RTP_RTSP_TCP>",
		"<tt:PTZ><tt:XAddr>http://"+b.host+PTZPath+"</tt:XAddr></tt:PTZ>",
	)
	media := b.call(DevicePath, `<tds:GetCapabilities><tds:Category>Media</tds:Category></tds:GetCapabilities>`).ok(t)
	if strings.Contains(media, "<tt:Device>") || !strings.Contains(media, "<tt:Media>") {
		t.Errorf("Media category: %s", media)
	}
	b.call(DevicePath, `<tds:GetCapabilities><tds:Category>Imaging</tds:Category></tds:GetCapabilities>`).
		fault(t, 500, "ter:ActionNotSupported")
}

func TestAdvertiseOverride(t *testing.T) {
	b := newTestBridge(t, func(o *Options) { o.AdvertiseHost = "192.0.2.10"; o.AdvertisePort = 80 })
	body := b.call(DevicePath, `<tds:GetCapabilities/>`).ok(t)
	contains(t, body, "<tt:XAddr>http://192.0.2.10:80"+DevicePath+"</tt:XAddr>")
	uri := b.call(MediaPath, `<trt:GetStreamUri><trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetStreamUri>`).ok(t)
	contains(t, uri, "<tt:Uri>rtsp://192.0.2.10:8554/pixy</tt:Uri>")
}

// go2rtc on another machine than the bridge: only the stream URI moves.
func TestRTSPHostOverride(t *testing.T) {
	b := newTestBridge(t, func(o *Options) { o.RTSPHost = "192.0.2.20" })
	uri := b.call(MediaPath, `<trt:GetStreamUri><trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetStreamUri>`).ok(t)
	contains(t, uri, "<tt:Uri>rtsp://192.0.2.20:8554/pixy</tt:Uri>")
	caps := b.call(DevicePath, `<tds:GetCapabilities/>`).ok(t)
	contains(t, caps, "<tt:XAddr>http://"+b.host+MediaPath+"</tt:XAddr>")
	snap := b.call(MediaPath, `<trt:GetSnapshotUri><trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetSnapshotUri>`).ok(t)
	contains(t, snap, "<tt:Uri>http://"+b.host+SnapshotPath+"</tt:Uri>")
	if _, err := New(Options{Credentials: wsse.Credentials{Username: "u", Password: "p"}, RTSPHost: "camera.local"}); err == nil {
		t.Error("accepted a host name as RTSP host")
	}
}

func TestServices(t *testing.T) {
	b := newTestBridge(t, nil)
	body := b.call(DevicePath, `<tds:GetServices><tds:IncludeCapability>true</tds:IncludeCapability></tds:GetServices>`).ok(t)
	contains(t, body,
		"<tds:Namespace>"+soap.NsTDS+"</tds:Namespace>",
		"<tds:Namespace>"+soap.NsTRT+"</tds:Namespace>",
		`UsernameToken="true"`, `SnapshotUri="true"`,
	)
	plain := b.call(DevicePath, `<tds:GetServices><tds:IncludeCapability>false</tds:IncludeCapability></tds:GetServices>`).ok(t)
	if strings.Contains(plain, "<tds:Capabilities>") {
		t.Error("capabilities included although not requested")
	}
	b.call(DevicePath, `<tds:GetServiceCapabilities/>`).ok(t)
	b.call(MediaPath, `<trt:GetServiceCapabilities/>`).ok(t)
}

func TestDeviceInformation(t *testing.T) {
	b := newTestBridge(t, nil)
	body := b.call(DevicePath, `<tds:GetDeviceInformation/>`).ok(t)
	contains(t, body,
		"<tds:Manufacturer>EMEET</tds:Manufacturer>",
		"<tds:Model>PIXY</tds:Model>",
		"<tds:FirmwareVersion>emeet-onvif-bridge test, emeet-pixyd fake</tds:FirmwareVersion>",
		"<tds:SerialNumber>testhost</tds:SerialNumber>",
	)
}

func TestDeviceInformationWithoutPixyd(t *testing.T) {
	b := newTestBridge(t, func(o *Options) {
		c, _ := pixyd.New("http://127.0.0.1:1", &http.Client{Timeout: time.Second})
		o.Pixyd = c
	})
	body := b.call(DevicePath, `<tds:GetDeviceInformation/>`).ok(t)
	contains(t, body, "<tds:Model>PIXY</tds:Model>", "<tds:FirmwareVersion>emeet-onvif-bridge test</tds:FirmwareVersion>")
}

func TestScopesHostnameInterfaces(t *testing.T) {
	b := newTestBridge(t, nil)
	contains(t, b.call(DevicePath, `<tds:GetScopes/>`).ok(t), "onvif://www.onvif.org/name/EMEET_PIXY", "<tt:ScopeDef>Fixed</tt:ScopeDef>")
	contains(t, b.call(DevicePath, `<tds:GetHostname/>`).ok(t), "<tt:Name>testhost</tt:Name>")
	contains(t, b.call(DevicePath, `<tds:GetNetworkInterfaces/>`).ok(t), "<tt:Address>127.0.0.1</tt:Address>", "<tt:HwAddress>")
}

func TestProfiles(t *testing.T) {
	b := newTestBridge(t, nil)
	body := b.call(MediaPath, `<trt:GetProfiles/>`).ok(t)
	contains(t, body,
		`<trt:Profiles token="profile_1" fixed="true">`,
		"<tt:Encoding>JPEG</tt:Encoding>",
		"<tt:Width>640</tt:Width>", "<tt:Height>360</tt:Height>",
		"<tt:SourceToken>video_source_1</tt:SourceToken>",
		// emeet-pixyd delivers about 20 new pictures/s (docs/hardware.md).
		"<tt:FrameRateLimit>20</tt:FrameRateLimit>",
	)
	// The video source and the encoder configuration report the same rate.
	contains(t, b.call(MediaPath, `<trt:GetVideoSources/>`).ok(t), "<tt:Framerate>20</tt:Framerate>")
	contains(t, b.call(MediaPath, `<trt:GetVideoEncoderConfigurations/>`).ok(t), "<tt:FrameRateLimit>20</tt:FrameRateLimit>")
	contains(t, b.call(MediaPath, `<trt:GetProfile><trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetProfile>`).ok(t),
		`<trt:Profile token="profile_1"`)
	b.call(MediaPath, `<trt:GetProfile><trt:ProfileToken>nope</trt:ProfileToken></trt:GetProfile>`).fault(t, 400, "ter:NoProfile")
	contains(t, b.call(MediaPath, `<trt:GetVideoSources/>`).ok(t), `<trt:VideoSources token="video_source_1">`)
	contains(t, b.call(MediaPath, `<trt:GetVideoSourceConfigurations/>`).ok(t), `<trt:Configurations token="video_source_config_1">`)
	contains(t, b.call(MediaPath, `<trt:GetVideoEncoderConfigurations/>`).ok(t), `<trt:Configurations token="video_encoder_config_1">`)
	contains(t, b.call(MediaPath, `<trt:GetVideoEncoderConfiguration><trt:ConfigurationToken>video_encoder_config_1</trt:ConfigurationToken></trt:GetVideoEncoderConfiguration>`).ok(t),
		`<trt:Configuration token="video_encoder_config_1">`)
	contains(t, b.call(MediaPath, `<trt:GetVideoSourceConfiguration><trt:ConfigurationToken>video_source_config_1</trt:ConfigurationToken></trt:GetVideoSourceConfiguration>`).ok(t),
		`<trt:Configuration token="video_source_config_1">`)
	b.call(MediaPath, `<trt:GetVideoEncoderConfiguration><trt:ConfigurationToken>x</trt:ConfigurationToken></trt:GetVideoEncoderConfiguration>`).
		fault(t, 400, "ter:NoConfig")
}

func TestStreamAndSnapshotURI(t *testing.T) {
	b := newTestBridge(t, nil)
	host := strings.Split(b.host, ":")[0]
	// The request Frigate's Add camera dialog sends.
	body := b.call(MediaPath, `<trt:GetStreamUri><trt:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream>`+
		`<tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></trt:StreamSetup>`+
		`<trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetStreamUri>`).ok(t)
	contains(t, body, "<tt:Uri>rtsp://"+host+":8554/pixy</tt:Uri>")
	if strings.Contains(body, testPassword) || strings.Contains(body, testUser+"@") {
		t.Error("stream URI carries credentials")
	}
	b.call(MediaPath, `<trt:GetStreamUri><trt:StreamSetup><tt:Stream>RTP-Multicast</tt:Stream><tt:Transport><tt:Protocol>UDP</tt:Protocol></tt:Transport></trt:StreamSetup><trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetStreamUri>`).
		fault(t, 400, "ter:InvalidStreamSetup")
	b.call(MediaPath, `<trt:GetStreamUri><trt:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream><tt:Transport><tt:Protocol>HTTP</tt:Protocol></tt:Transport></trt:StreamSetup><trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetStreamUri>`).
		fault(t, 400, "ter:InvalidStreamSetup")
	b.call(MediaPath, `<trt:GetStreamUri><trt:ProfileToken>nope</trt:ProfileToken></trt:GetStreamUri>`).fault(t, 400, "ter:NoProfile")
	contains(t, b.call(MediaPath, `<trt:GetSnapshotUri><trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetSnapshotUri>`).ok(t),
		"<tt:Uri>http://"+b.host+SnapshotPath+"</tt:Uri>")
}

func TestSOAP11Answer(t *testing.T) {
	b := newTestBridge(t, nil)
	env := `<s:Envelope xmlns:s="` + soap.NsSOAP11 + `"><s:Body><GetSystemDateAndTime xmlns="` + soap.NsTDS + `"/></s:Body></s:Envelope>`
	resp, err := http.Post(b.url+DevicePath, "text/xml", strings.NewReader(env))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/xml") ||
		!strings.Contains(string(data), `xmlns:s="`+soap.NsSOAP11+`"`) {
		t.Errorf("status %d, type %q: %s", resp.StatusCode, resp.Header.Get("Content-Type"), data)
	}
}
