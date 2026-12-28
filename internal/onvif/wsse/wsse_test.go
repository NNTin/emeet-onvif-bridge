package wsse

import (
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"testing"
	"time"
)

var creds = Credentials{Username: "onvif", Password: "s3cret"}

func digestToken(user, password, created string, nonce []byte) *UsernameToken {
	h := sha1.New()
	h.Write(nonce)
	h.Write([]byte(created))
	h.Write([]byte(password))
	t := &UsernameToken{Username: user, Created: created}
	t.Password.Type = TypeDigest
	t.Password.Value = base64.StdEncoding.EncodeToString(h.Sum(nil))
	t.Nonce.EncodingType = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary"
	t.Nonce.Value = base64.StdEncoding.EncodeToString(nonce)
	return t
}

func textToken(user, password string) *UsernameToken {
	t := &UsernameToken{Username: user}
	t.Password.Type = TypeText
	t.Password.Value = password
	return t
}

func fixed(t time.Time) func() time.Time { return func() time.Time { return t } }

var now = time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)

func TestDigestAccepted(t *testing.T) {
	v := NewVerifier(creds, fixed(now))
	// zeep formats Created like this (microseconds, "+00:00").
	tok := digestToken("onvif", "s3cret", "2026-12-28T14:59:30.123456+00:00", []byte("nonce-0123456789"))
	if err := v.Verify(tok); err != nil {
		t.Fatal(err)
	}
}

func TestDigestCreatedFormats(t *testing.T) {
	for i, created := range []string{"2026-12-28T15:01:00Z", "2026-12-28T14:58:00.5Z", "2026-12-28T14:58:00"} {
		v := NewVerifier(creds, fixed(now))
		if err := v.Verify(digestToken("onvif", "s3cret", created, []byte{byte(i), 1, 2, 3})); err != nil {
			t.Errorf("%s: %v", created, err)
		}
	}
}

func TestDigestRejected(t *testing.T) {
	cases := map[string]*UsernameToken{
		"wrong password": digestToken("onvif", "nope", "2026-12-28T15:00:00Z", []byte("n1")),
		"wrong user":     digestToken("admin", "s3cret", "2026-12-28T15:00:00Z", []byte("n2")),
		"too old":        digestToken("onvif", "s3cret", "2026-12-28T14:54:59Z", []byte("n3")),
		"from future":    digestToken("onvif", "s3cret", "2026-12-28T15:05:01Z", []byte("n4")),
		"bad created":    digestToken("onvif", "s3cret", "yesterday", []byte("n5")),
	}
	noNonce := digestToken("onvif", "s3cret", "2026-12-28T15:00:00Z", []byte("n6"))
	noNonce.Nonce.Value = ""
	cases["no nonce"] = noNonce
	badNonce := digestToken("onvif", "s3cret", "2026-12-28T15:00:00Z", []byte("n7"))
	badNonce.Nonce.Value = "!!!"
	cases["nonce not base64"] = badNonce
	unknown := textToken("onvif", "s3cret")
	unknown.Password.Type = "urn:example#PasswordHash"
	cases["unknown type"] = unknown
	for name, tok := range cases {
		v := NewVerifier(creds, fixed(now))
		if err := v.Verify(tok); !errors.Is(err, ErrRejected) {
			t.Errorf("%s: err = %v, want ErrRejected", name, err)
		}
	}
}

func TestDigestReplay(t *testing.T) {
	v := NewVerifier(creds, fixed(now))
	tok := digestToken("onvif", "s3cret", "2026-12-28T15:00:00Z", []byte("same-nonce"))
	if err := v.Verify(tok); err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(tok); !errors.Is(err, ErrRejected) {
		t.Fatalf("replay: err = %v", err)
	}
}

func TestReplayCacheIsBounded(t *testing.T) {
	v := NewVerifier(creds, fixed(now))
	for i := 0; i < maxNonces+10; i++ {
		nonce := []byte{byte(i), byte(i >> 8), byte(i >> 16), 7}
		if err := v.Verify(digestToken("onvif", "s3cret", "2026-12-28T15:00:00Z", nonce)); err != nil {
			t.Fatalf("token %d: %v", i, err)
		}
	}
	if n := len(v.nonces); n > maxNonces {
		t.Errorf("cache holds %d nonces", n)
	}
}

func TestText(t *testing.T) {
	v := NewVerifier(creds, fixed(now))
	if err := v.Verify(textToken("onvif", "s3cret")); err != nil {
		t.Fatal(err)
	}
	noType := textToken("onvif", "s3cret")
	noType.Password.Type = ""
	if err := v.Verify(noType); err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(textToken(" onvif\n", "\n  s3cret  ")); err != nil {
		t.Errorf("surrounding whitespace: %v", err)
	}
	if err := v.Verify(textToken("onvif", "s3 cret")); !errors.Is(err, ErrRejected) {
		t.Errorf("inner whitespace accepted: %v", err)
	}
	if err := v.Verify(textToken("onvif", "wrong")); !errors.Is(err, ErrRejected) {
		t.Errorf("wrong text password: %v", err)
	}
	old := textToken("onvif", "s3cret")
	old.Created = "2026-12-28T14:00:00Z"
	if err := v.Verify(old); !errors.Is(err, ErrRejected) {
		t.Errorf("old text token: %v", err)
	}
}

func TestMissing(t *testing.T) {
	if err := NewVerifier(creds, nil).Verify(nil); !errors.Is(err, ErrMissing) {
		t.Errorf("err = %v", err)
	}
}
