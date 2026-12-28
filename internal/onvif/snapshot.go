package onvif

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// The snapshot endpoint (GetSnapshotUri) serves one JPEG frame, taken from
// the snapshot source: go2rtc's frame endpoint on loopback, which shares
// the one emeet-pixyd stream reader with the RTSP clients. It is protected
// with HTTP Digest (what onvif-zeep-async's get_snapshot uses) or Basic
// authentication, with the ONVIF credentials.

const (
	snapshotRealm    = "emeet-onvif-bridge"
	snapshotTimeout  = 10 * time.Second
	maxSnapshotBytes = 8 << 20
	// digestNonceLifetime bounds how long a Digest nonce is accepted.
	digestNonceLifetime = 5 * time.Minute
)

func (s *Server) serveSnapshot(w http.ResponseWriter, r *http.Request) {
	if ok, stale := s.snapshotAuthorized(r); !ok {
		s.challenge(w, stale)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), snapshotTimeout)
	defer cancel()
	if s.opts.Pixyd != nil {
		st, err := s.opts.Pixyd.Status(ctx)
		switch {
		case err != nil:
			http.Error(w, "emeet-pixyd is not reachable", http.StatusServiceUnavailable)
			return
		case st.Mode == pixyd.ModePrivacy:
			http.Error(w, "the camera is in privacy mode", http.StatusServiceUnavailable)
			return
		case !st.Online:
			http.Error(w, "the camera is offline", http.StatusServiceUnavailable)
			return
		}
	}
	img, err := s.fetchSnapshot(ctx)
	if err != nil {
		s.log.Warn("onvif: snapshot failed", "error", err)
		http.Error(w, "no snapshot available", http.StatusBadGateway)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Content-Length", itoa(len(img)))
	h.Set("Cache-Control", "no-store")
	w.Write(img)
}

func (s *Server) fetchSnapshot(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.opts.SnapshotSource, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.snapshotClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("snapshot source answered %s", resp.Status)
	}
	img, err := io.ReadAll(io.LimitReader(resp.Body, maxSnapshotBytes+1))
	if err != nil {
		return nil, err
	}
	if len(img) > maxSnapshotBytes {
		return nil, fmt.Errorf("snapshot larger than %d bytes", maxSnapshotBytes)
	}
	if !bytes.HasPrefix(img, []byte{0xFF, 0xD8}) {
		return nil, fmt.Errorf("snapshot source sent no JPEG (%d bytes)", len(img))
	}
	return img, nil
}

// challenge answers 401 with a Digest and a Basic challenge. Digest comes
// first: aiohttp's DigestAuthMiddleware reads the first one.
func (s *Server) challenge(w http.ResponseWriter, stale bool) {
	d := `Digest realm="` + snapshotRealm + `", qop="auth", algorithm=MD5, nonce="` + s.digestNonce(s.now()) + `"`
	if stale {
		d += ", stale=true"
	}
	w.Header().Add("WWW-Authenticate", d)
	w.Header().Add("WWW-Authenticate", `Basic realm="`+snapshotRealm+`", charset="UTF-8"`)
	http.Error(w, "authentication required", http.StatusUnauthorized)
}

// snapshotAuthorized checks the request's credentials. stale reports a
// Digest response that was right for an expired nonce.
func (s *Server) snapshotAuthorized(r *http.Request) (ok, stale bool) {
	auth := r.Header.Get("Authorization")
	scheme, rest, _ := strings.Cut(auth, " ")
	switch strings.ToLower(scheme) {
	case "basic":
		user, pw, ok := r.BasicAuth()
		return ok && s.credentialsMatch(strings.TrimSpace(user), strings.TrimSpace(pw)), false
	case "digest":
		return s.digestValid(r, parseAuthParams(rest))
	}
	return false, false
}

func (s *Server) credentialsMatch(user, password string) bool {
	u := subtle.ConstantTimeCompare([]byte(user), []byte(s.opts.Credentials.Username))
	p := subtle.ConstantTimeCompare([]byte(password), []byte(s.opts.Credentials.Password))
	return u&p == 1
}

// digestNonce is a stateless nonce: the time and its HMAC.
func (s *Server) digestNonce(t time.Time) string {
	var b [8 + 16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(t.UnixNano()))
	m := hmac.New(sha256.New, s.nonceKey)
	m.Write(b[:8])
	copy(b[8:], m.Sum(nil))
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// checkNonce reports whether the nonce is ours and whether it is still
// fresh.
func (s *Server) checkNonce(nonce string) (genuine, fresh bool) {
	b, err := base64.RawURLEncoding.DecodeString(nonce)
	if err != nil || len(b) != 24 {
		return false, false
	}
	m := hmac.New(sha256.New, s.nonceKey)
	m.Write(b[:8])
	if !hmac.Equal(b[8:], m.Sum(nil)[:16]) {
		return false, false
	}
	age := s.now().Sub(time.Unix(0, int64(binary.BigEndian.Uint64(b[:8]))))
	return true, age >= -time.Minute && age <= digestNonceLifetime
}

func (s *Server) digestValid(r *http.Request, p map[string]string) (ok, stale bool) {
	var newHash func() hash.Hash
	switch strings.ToUpper(p["algorithm"]) {
	case "", "MD5":
		newHash = md5.New
	case "SHA-256":
		newHash = sha256.New
	default:
		return false, false
	}
	h := func(parts ...string) string {
		x := newHash()
		io.WriteString(x, strings.Join(parts, ":"))
		return hex.EncodeToString(x.Sum(nil))
	}
	genuine, fresh := s.checkNonce(p["nonce"])
	if !genuine || p["realm"] != snapshotRealm || p["uri"] != r.RequestURI {
		return false, false
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(p["username"])), []byte(s.opts.Credentials.Username)) != 1 {
		return false, false
	}
	ha1 := h(s.opts.Credentials.Username, snapshotRealm, s.opts.Credentials.Password)
	ha2 := h(r.Method, p["uri"])
	var want string
	switch p["qop"] {
	case "auth":
		want = h(ha1, p["nonce"], p["nc"], p["cnonce"], "auth", ha2)
	case "":
		want = h(ha1, p["nonce"], ha2) // RFC 2069
	default:
		return false, false
	}
	if subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(p["response"]))) != 1 {
		return false, false
	}
	return fresh, !fresh
}

// parseAuthParams parses the comma-separated key=value parameters of an
// Authorization header, with quoted-string values.
func parseAuthParams(s string) map[string]string {
	out := map[string]string{}
	for {
		s = strings.TrimLeft(s, " \t,")
		if s == "" {
			return out
		}
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			return out
		}
		key := strings.ToLower(strings.TrimSpace(s[:eq]))
		s = strings.TrimLeft(s[eq+1:], " \t")
		var val strings.Builder
		if strings.HasPrefix(s, `"`) {
			i := 1
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				val.WriteByte(s[i])
			}
			s = s[min(i+1, len(s)):]
		} else {
			end := strings.IndexByte(s, ',')
			if end < 0 {
				end = len(s)
			}
			val.WriteString(strings.TrimSpace(s[:end]))
			s = s[end:]
		}
		out[key] = val.String()
	}
}
