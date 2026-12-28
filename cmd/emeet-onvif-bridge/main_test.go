package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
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
