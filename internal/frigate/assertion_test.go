package frigate

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeIdP is a token endpoint that accepts private_key_jwt client
// assertions signed by one trusted key (as authentik would with the Pi's
// public JWK), in front of Frigate's /api/config.
type fakeIdP struct {
	t        *testing.T
	trusted  *ecdsa.PublicKey
	kid      string
	clientID string
	iss, sub string
	aud      string
	lifetime int
	now      func() time.Time

	mu     sync.Mutex
	scopes []string
	jtis   map[string]bool
	claims []map[string]any
	valid  map[string]bool
	issued int
}

func (f *fakeIdP) refuse(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client", "error_description": why})
}

// verify checks a compact ES256 JWS and returns its header and claims.
func (f *fakeIdP) verify(jwt string) (map[string]any, map[string]any, error) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return nil, nil, errors.New("not a compact JWS")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, nil, errors.New("bad signature encoding")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(f.trusted, sum[:], r, s) {
		return nil, nil, errors.New("signature does not verify")
	}
	var header, claims map[string]any
	for i, v := range []*map[string]any{&header, &claims} {
		b, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(b, v); err != nil {
			return nil, nil, err
		}
	}
	return header, claims, nil
}

func (f *fakeIdP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/application/o/token/":
		r.ParseForm()
		form := r.PostForm
		if form.Get("grant_type") != "client_credentials" || form.Get("client_id") != f.clientID ||
			form.Get("client_assertion_type") != ClientAssertionType || form.Has("password") {
			f.refuse(w, "bad form")
			return
		}
		f.scopes = append(f.scopes, form.Get("scope"))
		header, claims, err := f.verify(form.Get("client_assertion"))
		if err != nil {
			f.refuse(w, err.Error())
			return
		}
		now := float64(f.now().Unix())
		exp, _ := claims["exp"].(float64)
		iat, _ := claims["iat"].(float64)
		jti, _ := claims["jti"].(string)
		switch {
		case header["alg"] != "ES256" || header["kid"] != f.kid:
			f.refuse(w, "header")
			return
		case claims["iss"] != f.iss || claims["sub"] != f.sub || claims["aud"] != f.aud:
			f.refuse(w, "claims")
			return
		case iat > now:
			// authentik refuses an iat in the future.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "iat in the future"})
			return
		case exp <= now || exp > now+600:
			f.refuse(w, "lifetime")
			return
		case jti == "" || f.jtis[jti]:
			f.refuse(w, "jti replayed")
			return
		}
		f.jtis[jti] = true
		f.claims = append(f.claims, claims)
		f.issued++
		tok := "at-" + strings.Repeat("y", f.issued)
		f.valid[tok] = true
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": f.lifetime})
	case "/api/config":
		h := r.Header.Get("Authorization")
		if !strings.HasPrefix(h, "Bearer ") || !f.valid[strings.TrimPrefix(h, "Bearer ")] {
			http.Redirect(w, r, "https://auth.example/flows/login", http.StatusFound)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"cameras": map[string]any{"pixy": map[string]any{"enabled": true}}})
	default:
		http.NotFound(w, r)
	}
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// writePEM writes a PEM file and returns its path.
func writePEM(t *testing.T, blocks ...*pem.Block) string {
	t.Helper()
	var data []byte
	for _, b := range blocks {
		data = append(data, pem.EncodeToMemory(b)...)
	}
	p := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func pkcs8(t *testing.T, key any) *pem.Block {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return &pem.Block{Type: "PRIVATE KEY", Bytes: der}
}

// thumbprint computes RFC 7638 independently of JWK.Thumbprint: the
// required members, sorted by encoding/json, no whitespace.
func thumbprint(t *testing.T, pub *ecdsa.PublicKey) string {
	t.Helper()
	enc := base64.RawURLEncoding.EncodeToString
	b, err := json.Marshal(map[string]string{
		"kty": "EC", "crv": "P-256",
		"x": enc(pub.X.FillBytes(make([]byte, 32))), "y": enc(pub.Y.FillBytes(make([]byte, 32))),
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return enc(sum[:])
}

type assertionRig struct {
	idp   *fakeIdP
	c     *Client
	clk   *clock
	url   string
	key   *ecdsa.PrivateKey
	keyFn string
}

func newAssertionRig(t *testing.T, kid string, claims Claims, want func(f *fakeIdP, tokenURL string)) *assertionRig {
	t.Helper()
	key := newKey(t)
	clk := &clock{t: time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)}
	idp := &fakeIdP{t: t, trusted: &key.PublicKey, clientID: "pixy-bridge", lifetime: 300, now: clk.now,
		jtis: map[string]bool{}, valid: map[string]bool{}}
	srv := httptest.NewServer(idp)
	t.Cleanup(srv.Close)
	tokenURL := srv.URL + "/application/o/token/"
	idp.kid, idp.iss, idp.sub, idp.aud = thumbprint(t, &key.PublicKey), "pixy-bridge", "pixy-bridge", tokenURL
	if want != nil {
		want(idp, tokenURL)
	}
	keyFile := writePEM(t, pkcs8(t, key))
	c, err := New(srv.URL, "pixy", Auth{Mode: AuthClientAssertion, TokenURL: tokenURL, ClientID: "pixy-bridge",
		KeyFile: keyFile, KeyID: kid, Claims: claims, now: clk.now}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &assertionRig{idp: idp, c: c, clk: clk, url: tokenURL, key: key, keyFn: keyFile}
}

func (r *assertionRig) issued() int {
	r.idp.mu.Lock()
	defer r.idp.mu.Unlock()
	return r.idp.issued
}

func TestClientAssertion(t *testing.T) {
	r := newAssertionRig(t, "", Claims{}, nil) // defaults: iss = sub = client id, aud = token URL, kid = thumbprint
	for range 3 {
		if err := enabled(t, r.c); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.issued(); n != 1 {
		t.Errorf("%d tokens fetched, want 1 (kept in memory)", n)
	}
	// 300 s token, renewed one minute before it expires, with a new
	// assertion (fresh jti, new iat/exp).
	r.clk.add(239 * time.Second)
	enabled(t, r.c)
	if n := r.issued(); n != 1 {
		t.Errorf("renewed after 239 s")
	}
	r.clk.add(2 * time.Second)
	if err := enabled(t, r.c); err != nil {
		t.Fatal(err)
	}
	if n := r.issued(); n != 2 {
		t.Fatalf("%d tokens after 241 s, want 2", n)
	}
	first, second := r.idp.claims[0], r.idp.claims[1]
	if first["jti"] == second["jti"] {
		t.Error("jti reused")
	}
	if got := second["iat"].(float64) - first["iat"].(float64); got != 241 {
		t.Errorf("second assertion iat +%v s, want +241", got)
	}
	start := float64(time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC).Unix())
	if got := first["iat"].(float64) - start; got != -iatBackdate.Seconds() {
		t.Errorf("iat %+v s from now, want -%v", got, iatBackdate.Seconds())
	}
	if got := first["exp"].(float64) - start; got != assertionLifetime.Seconds() || got > 600 {
		t.Errorf("exp %+v s from now, want +%v (at most 10 min)", got, assertionLifetime.Seconds())
	}
	if _, ok := first["nbf"]; ok {
		t.Error("nbf sent")
	}
}

// The Pi has no real-time clock: an assertion from a clock somewhat ahead
// of the provider's is still accepted (iat is backdated); one far ahead is
// refused with a hint at the clock.
func TestClientAssertionClockSkew(t *testing.T) {
	r := newAssertionRig(t, "", Claims{}, nil)
	r.idp.mu.Lock()
	r.idp.now = func() time.Time { return r.clk.now().Add(-50 * time.Second) } // the bridge is 50 s fast
	r.idp.mu.Unlock()
	if err := enabled(t, r.c); err != nil {
		t.Fatalf("50 s fast: %v", err)
	}
	r2 := newAssertionRig(t, "", Claims{}, nil)
	r2.idp.mu.Lock()
	r2.idp.now = func() time.Time { return r2.clk.now().Add(-2 * time.Minute) } // 2 min fast
	r2.idp.mu.Unlock()
	err := enabled(t, r2.c)
	if !errors.Is(err, ErrAuth) || !strings.Contains(err.Error(), "clock skew") {
		t.Errorf("2 min fast: err = %v, want ErrAuth with a clock hint", err)
	}
}

func TestClientAssertionScope(t *testing.T) {
	for _, scope := range []string{DefaultScope, "openid", ""} {
		key := newKey(t)
		clk := &clock{t: time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)}
		idp := &fakeIdP{t: t, trusted: &key.PublicKey, clientID: "pixy-bridge", iss: "pixy-bridge", sub: "pixy-bridge",
			kid: thumbprint(t, &key.PublicKey), lifetime: 300, now: clk.now, jtis: map[string]bool{}, valid: map[string]bool{}}
		srv := httptest.NewServer(idp)
		idp.aud = srv.URL + "/application/o/token/"
		c, err := New(srv.URL, "pixy", Auth{Mode: AuthClientAssertion, TokenURL: srv.URL + "/application/o/token/", ClientID: "pixy-bridge",
			KeyFile: writePEM(t, pkcs8(t, key)), Scope: scope, now: clk.now}, nil)
		if err != nil {
			t.Fatal(err)
		}
		c.CameraEnabled(context.Background())
		srv.Close()
		if len(idp.scopes) == 0 || idp.scopes[0] != scope {
			t.Errorf("scope %q sent as %q", scope, idp.scopes)
		}
	}
}

func TestClientAssertionClaimsAndKid(t *testing.T) {
	claims := Claims{Issuer: "https://pi.example/", Subject: "frigate-pixy-bridge", Audience: "https://auth.example/application/o/frigate/"}
	r := newAssertionRig(t, "pi-2026", claims, func(f *fakeIdP, _ string) {
		f.kid, f.iss, f.sub, f.aud = "pi-2026", claims.Issuer, claims.Subject, claims.Audience
	})
	if err := enabled(t, r.c); err != nil {
		t.Fatal(err)
	}
}

// The endpoint does not trust the key (authentik has another public key):
// an authentication error, without the assertion or key in it, and the
// camera reads as unreadable (privacy after the grace).
func TestClientAssertionUntrustedKey(t *testing.T) {
	r := newAssertionRig(t, "", Claims{}, nil)
	other := newKey(t)
	r.idp.trusted = &other.PublicKey
	err := enabled(t, r.c)
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "invalid_client") || strings.Contains(msg, "eyJ") || strings.Contains(msg, "PRIVATE") {
		t.Errorf("error %q", msg)
	}
	// Trusting the key again works after the backoff.
	r.idp.trusted = &r.key.PublicKey
	r.clk.add(minBackoff)
	if err := enabled(t, r.c); err != nil {
		t.Fatal(err)
	}
}

func TestClientAssertionWrongClaimsRefused(t *testing.T) {
	r := newAssertionRig(t, "", Claims{Audience: "https://elsewhere.example/"}, nil)
	if err := enabled(t, r.c); !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
}

// The key file is read for every assertion: a rotated key is used for the
// next token.
func TestClientAssertionKeyRotation(t *testing.T) {
	r := newAssertionRig(t, "", Claims{}, nil)
	if err := enabled(t, r.c); err != nil {
		t.Fatal(err)
	}
	next := newKey(t)
	der, _ := x509.MarshalPKCS8PrivateKey(next)
	os.WriteFile(r.keyFn, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
	r.idp.mu.Lock()
	r.idp.trusted, r.idp.kid = &next.PublicKey, thumbprint(t, &next.PublicKey)
	r.idp.valid = map[string]bool{} // the old access token is refused
	r.idp.mu.Unlock()
	if err := enabled(t, r.c); err != nil {
		t.Fatal(err)
	}
}

func TestClientAssertionMissingKey(t *testing.T) {
	r := newAssertionRig(t, "", Claims{}, nil)
	os.Remove(r.keyFn)
	if err := enabled(t, r.c); err == nil || !strings.Contains(err.Error(), "frigate key") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadKey(t *testing.T) {
	key := newKey(t)
	sec1, _ := x509.MarshalECPrivateKey(key)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, tc := range map[string]struct {
		path string
		ok   bool
	}{
		"pkcs8":             {writePEM(t, pkcs8(t, key)), true},
		"sec1 after params": {writePEM(t, &pem.Block{Type: "EC PARAMETERS", Bytes: []byte{6, 8, 42, 134, 72, 206, 61, 3, 1, 7}}, &pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1}), true},
		"p-384":             {writePEM(t, pkcs8(t, p384)), false},
		"rsa":               {writePEM(t, pkcs8(t, rsaKey)), false},
		"public only":       {writePEM(t, &pem.Block{Type: "PUBLIC KEY", Bytes: []byte{1}}), false},
		"garbage":           {writePEM(t, &pem.Block{Type: "PRIVATE KEY", Bytes: []byte("secret-material")}), false},
	} {
		got, err := LoadKey(tc.path)
		if tc.ok != (err == nil) {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		if err != nil && strings.Contains(err.Error(), "secret-material") {
			t.Errorf("%s: key material in error", name)
		}
		if tc.ok && !got.Equal(key) {
			t.Errorf("%s: other key", name)
		}
	}
}

func TestPublicJWK(t *testing.T) {
	key := newKey(t)
	j, err := PublicJWK(key, "")
	if err != nil {
		t.Fatal(err)
	}
	if j.Kty != "EC" || j.Crv != "P-256" || j.Alg != "ES256" || j.Use != "sig" || j.Kid != thumbprint(t, &key.PublicKey) {
		t.Errorf("%+v", j)
	}
	x, _ := base64.RawURLEncoding.DecodeString(j.X)
	y, _ := base64.RawURLEncoding.DecodeString(j.Y)
	if new(big.Int).SetBytes(x).Cmp(key.X) != 0 || new(big.Int).SetBytes(y).Cmp(key.Y) != 0 || len(x) != 32 || len(y) != 32 {
		t.Error("x/y do not match the key")
	}
	if j, _ := PublicJWK(key, "mine"); j.Kid != "mine" {
		t.Errorf("kid %q", j.Kid)
	}
}

func TestClientAssertionValidation(t *testing.T) {
	for _, a := range []Auth{
		{Mode: AuthClientAssertion, TokenURL: "https://auth.example/t/", KeyFile: "/k"},     // no client id
		{Mode: AuthClientAssertion, TokenURL: "https://auth.example/t/", ClientID: "c"},     // no key
		{Mode: AuthClientAssertion, TokenURL: "auth.example", ClientID: "c", KeyFile: "/k"}, // bad URL
	} {
		if _, err := New("http://frigate.example", "pixy", a, nil); err == nil {
			t.Errorf("%+v accepted", a)
		}
	}
	if _, err := New("http://frigate.example", "pixy", Auth{Mode: AuthClientAssertion, TokenURL: "https://auth.example/t/", ClientID: "c", KeyFile: "/k"}, nil); err != nil {
		t.Error(err)
	}
}
