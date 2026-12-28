package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNTin/emeet-onvif-bridge/internal/frigate"
)

func noenv(string) string { return "" }

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"version"}, noenv, &out, &out); code != 0 || strings.TrimSpace(out.String()) != version {
		t.Errorf("code %d, output %q", code, out.String())
	}
}

func TestCheck(t *testing.T) {
	spec, err := os.ReadFile("../../contracts/provider/emeet-pixyd.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openapi.json" {
			w.Write(spec)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	var out, errOut bytes.Buffer
	if code := run([]string{"check", "-pixyd-url", srv.URL}, noenv, &out, &errOut); code != 0 {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "provides all") {
		t.Errorf("output %q", out.String())
	}
}

func TestCheckOldDaemonFails(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	var out bytes.Buffer
	if code := run([]string{"check", "-pixyd-url", srv.URL}, noenv, &out, &out); code != 1 {
		t.Errorf("code %d, output %q", code, out.String())
	}
}

func TestBadFlags(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"-listen", "nope"}, noenv, &out, &out); code != 2 {
		t.Errorf("code %d", code)
	}
}

func TestRunNeedsPassword(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"-listen", "127.0.0.1:0"}, noenv, &out, &out); code != 1 || !strings.Contains(out.String(), "no password") {
		t.Errorf("code %d, output %q", code, out.String())
	}
}

func TestJWK(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	path := filepath.Join(t.TempDir(), "frigate-key.pem")
	os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
	want, _ := frigate.PublicJWK(key, "")

	var out, errOut bytes.Buffer
	if code := run([]string{"jwk", path}, noenv, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["kid"] != want.Kid || got["x"] != want.X || got["y"] != want.Y || got["kty"] != "EC" || got["alg"] != "ES256" {
		t.Errorf("jwk %v", got)
	}
	if _, ok := got["d"]; ok {
		t.Error("private key in the output")
	}

	out.Reset()
	if code := run([]string{"jwk", "-kid", "pi-1", path}, noenv, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"kid":"pi-1"`) {
		t.Errorf("-kid: exit %d, %s", code, out.String())
	}
	if code := run([]string{"jwk"}, noenv, &out, &errOut); code != 2 {
		t.Errorf("no key file: exit %d", code)
	}
	if code := run([]string{"jwk", filepath.Join(t.TempDir(), "missing")}, noenv, &out, &errOut); code != 1 {
		t.Errorf("missing key file: exit %d", code)
	}
}
