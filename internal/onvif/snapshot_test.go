package onvif

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func (b *testBridge) get(path string, auth string) (*http.Response, []byte) {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, b.url+path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

// digest answers a challenge like aiohttp's DigestAuthMiddleware.
func digest(challenge, method, uri, user, password string, algorithm string) string {
	p := parseAuthParams(strings.TrimPrefix(challenge, "Digest "))
	newHash := md5.New
	if algorithm == "SHA-256" {
		newHash = func() hash.Hash { return sha256.New() }
	}
	h := func(parts ...string) string {
		x := newHash()
		io.WriteString(x, strings.Join(parts, ":"))
		return hex.EncodeToString(x.Sum(nil))
	}
	ha1 := h(user, p["realm"], password)
	ha2 := h(method, uri)
	resp := h(ha1, p["nonce"], "00000001", "0a4f113b", "auth", ha2)
	return `Digest username="` + user + `", realm="` + p["realm"] + `", nonce="` + p["nonce"] + `", uri="` + uri +
		`", algorithm=` + algorithm + `, response="` + resp + `", qop=auth, nc=00000001, cnonce="0a4f113b"`
}

// wantJPEG fetches the snapshot with the Authorization header and expects
// a JPEG.
func (b *testBridge) wantJPEG(auth string) {
	b.t.Helper()
	resp, body := b.get(SnapshotPath, auth)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" || !bytes.HasPrefix(body, []byte{0xFF, 0xD8}) {
		b.t.Fatalf("want a JPEG, got %d %q (%d bytes)", resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
	}
}

func TestSnapshotAuth(t *testing.T) {
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	b := newTestBridge(t, func(o *Options) { o.Now = func() time.Time { return time.Unix(0, clock.Load()) } })

	resp, _ := b.get(SnapshotPath, "")
	challenges := resp.Header.Values("WWW-Authenticate")
	if resp.StatusCode != 401 || len(challenges) != 2 || !strings.HasPrefix(challenges[0], "Digest ") || !strings.HasPrefix(challenges[1], "Basic ") {
		t.Fatalf("challenge: %d %q", resp.StatusCode, challenges)
	}
	contains(t, challenges[0], `qop="auth"`, "algorithm=MD5", `realm="emeet-onvif-bridge"`)
	ch := challenges[0]

	b.wantJPEG(digest(ch, "GET", SnapshotPath, testUser, testPassword, "MD5"))
	b.wantJPEG(digest(ch, "GET", SnapshotPath, testUser, testPassword, "SHA-256"))
	req, _ := http.NewRequest(http.MethodGet, b.url+SnapshotPath, nil)
	req.SetBasicAuth(testUser, testPassword)
	b.wantJPEG(req.Header.Get("Authorization"))

	tampered := strings.Replace(ch, `nonce="`, `nonce="A`, 1)
	for name, auth := range map[string]string{
		"digest wrong password": digest(ch, "GET", SnapshotPath, testUser, "nope", "MD5"),
		"digest wrong user":     digest(ch, "GET", SnapshotPath, "admin", testPassword, "MD5"),
		"digest other uri":      digest(ch, "GET", "/onvif/other", testUser, testPassword, "MD5"),
		"digest foreign nonce":  digest(tampered, "GET", SnapshotPath, testUser, testPassword, "MD5"),
		"digest bad algorithm":  digest(ch, "GET", SnapshotPath, testUser, testPassword, "SHA-512"),
		"basic wrong password":  "Basic " + basic(testUser, "nope"),
		"unknown scheme":        "Bearer x",
	} {
		if resp, _ := b.get(SnapshotPath, auth); resp.StatusCode != 401 {
			t.Errorf("%s: status %d", name, resp.StatusCode)
		}
	}

	// An expired nonce: 401 with stale=true, then the new nonce works.
	clock.Add(int64(digestNonceLifetime + time.Second))
	resp, _ = b.get(SnapshotPath, digest(ch, "GET", SnapshotPath, testUser, testPassword, "MD5"))
	if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "stale=true") {
		t.Fatalf("expired nonce: %d %q", resp.StatusCode, resp.Header.Values("WWW-Authenticate"))
	}
	b.wantJPEG(digest(resp.Header.Get("WWW-Authenticate"), "GET", SnapshotPath, testUser, testPassword, "MD5"))
}

func basic(user, password string) string {
	req, _ := http.NewRequest(http.MethodGet, "http://x/", nil)
	req.SetBasicAuth(user, password)
	return strings.TrimPrefix(req.Header.Get("Authorization"), "Basic ")
}

func TestSnapshotRefusedInPrivacyAndOffline(t *testing.T) {
	b := newTestBridge(t, nil)
	auth := "Basic " + basic(testUser, testPassword)
	b.pixyd.SetMode("privacy")
	if resp, body := b.get(SnapshotPath, auth); resp.StatusCode != 503 || !strings.Contains(string(body), "privacy") {
		t.Errorf("privacy: %d %s", resp.StatusCode, body)
	}
	b.pixyd.SetMode("idle")
	b.pixyd.SetOnline(false)
	if resp, _ := b.get(SnapshotPath, auth); resp.StatusCode != 503 {
		t.Errorf("offline: %d", resp.StatusCode)
	}
}

func TestSnapshotSourceErrors(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"error":    func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 500) },
		"not jpeg": func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("<html>")) },
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://192.0.2.1/", http.StatusFound)
		},
		"too big": func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte{0xFF, 0xD8})
			w.Write(make([]byte, maxSnapshotBytes))
		},
	} {
		t.Run(name, func(t *testing.T) {
			src := httptest.NewServer(handler)
			defer src.Close()
			b := newTestBridge(t, func(o *Options) { o.SnapshotSource = src.URL })
			if resp, _ := b.get(SnapshotPath, "Basic "+basic(testUser, testPassword)); resp.StatusCode != 502 {
				t.Errorf("status %d", resp.StatusCode)
			}
		})
	}
}

func TestSnapshotsOff(t *testing.T) {
	b := newTestBridge(t, func(o *Options) { o.SnapshotSource = "" })
	b.call(MediaPath, `<trt:GetSnapshotUri><trt:ProfileToken>profile_1</trt:ProfileToken></trt:GetSnapshotUri>`).fault(t, 500, "ter:ActionNotSupported")
	contains(t, b.call(MediaPath, `<trt:GetServiceCapabilities/>`).ok(t), `SnapshotUri="false"`)
	if resp, _ := b.get(SnapshotPath, "Basic "+basic(testUser, testPassword)); resp.StatusCode != 404 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestParseAuthParams(t *testing.T) {
	p := parseAuthParams(`username="a\"b", realm="r, s", nc=00000001 , qop=auth,uri="/x?y=1"`)
	want := map[string]string{"username": `a"b`, "realm": "r, s", "nc": "00000001", "qop": "auth", "uri": "/x?y=1"}
	for k, v := range want {
		if p[k] != v {
			t.Errorf("%s = %q, want %q", k, p[k], v)
		}
	}
	if len(parseAuthParams(`garbage`)) != 0 || len(parseAuthParams(`a="unterminated`)) != 1 {
		t.Error("malformed input")
	}
}
