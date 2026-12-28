// Package wsse checks WS-Security UsernameTokens (OASIS WSS UsernameToken
// Profile 1.0), the authentication ONVIF clients such as Frigate send in the
// SOAP header.
package wsse

import (
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"
)

// XML namespaces of the header elements.
const (
	NsWSSE = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd"
	NsWSU  = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd"
)

// Password types.
const (
	TypeDigest = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest"
	TypeText   = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordText"
)

// Security is the wsse:Security SOAP header.
type Security struct {
	UsernameToken *UsernameToken `xml:"http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd UsernameToken"`
}

// UsernameToken is a wsse:UsernameToken.
type UsernameToken struct {
	Username string `xml:"http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd Username"`
	Password struct {
		Type  string `xml:"Type,attr"`
		Value string `xml:",chardata"`
	} `xml:"http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd Password"`
	Nonce struct {
		EncodingType string `xml:"EncodingType,attr"`
		Value        string `xml:",chardata"`
	} `xml:"http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd Nonce"`
	Created string `xml:"http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd Created"`
}

// Errors returned by Verify. They are deliberately coarse: the client gets
// one "not authorized" answer whatever went wrong with the credentials.
// ErrPasswordText is the exception: it names the refused password type, so a
// client knows to switch to PasswordDigest; it says nothing about whether
// the user name or password were right, because they are not checked.
var (
	ErrMissing      = errors.New("no UsernameToken")
	ErrRejected     = errors.New("UsernameToken rejected")
	ErrPasswordText = errors.New("PasswordText is refused; send a PasswordDigest UsernameToken")
)

// Credentials are the one user the bridge accepts.
type Credentials struct {
	Username string
	Password string
}

// DefaultWindow is how far a token's Created time may differ from the
// bridge's clock.
const DefaultWindow = 5 * time.Minute

// maxNonces bounds the replay cache.
const maxNonces = 4096

// Verifier checks UsernameTokens against one set of credentials. It is safe
// for concurrent use.
type Verifier struct {
	creds  Credentials
	window time.Duration
	now    func() time.Time

	mu     sync.Mutex
	nonces map[string]time.Time // nonce -> when it stops mattering
}

// NewVerifier returns a Verifier. now may be nil (time.Now).
func NewVerifier(creds Credentials, now func() time.Time) *Verifier {
	if now == nil {
		now = time.Now
	}
	return &Verifier{creds: creds, window: DefaultWindow, now: now, nonces: map[string]time.Time{}}
}

// Verify checks a token. Only PasswordDigest is accepted: it needs a nonce
// and a Created time within the window, and a nonce is accepted once.
// PasswordText tokens (and tokens without a type, which mean PasswordText)
// carry the password in the clear and are refused with ErrPasswordText
// before anything is compared. Frigate's ONVIF client (onvif-zeep-async)
// sends PasswordDigest unless its camera sets onvif.tls_insecure.
func (v *Verifier) Verify(t *UsernameToken) error {
	if t == nil {
		return ErrMissing
	}
	// Surrounding whitespace is ignored in the received user name and
	// password, as config.Password ignores it in the password file.
	userOK := equal(strings.TrimSpace(t.Username), v.creds.Username)
	password := strings.TrimSpace(t.Password.Value)
	now := v.now()

	switch typ := strings.TrimSpace(t.Password.Type); {
	case strings.HasSuffix(typ, "#PasswordDigest"):
		created := strings.TrimSpace(t.Created)
		nonceText := strings.TrimSpace(t.Nonce.Value)
		if created == "" || nonceText == "" {
			return ErrRejected
		}
		at, ok := parseTime(created)
		if !ok || !v.inWindow(at, now) {
			return ErrRejected
		}
		nonce, err := base64.StdEncoding.DecodeString(nonceText)
		if err != nil {
			return ErrRejected
		}
		h := sha1.New()
		h.Write(nonce)
		h.Write([]byte(created))
		h.Write([]byte(v.creds.Password))
		want := base64.StdEncoding.EncodeToString(h.Sum(nil))
		if !userOK || !equal(password, want) {
			return ErrRejected
		}
		if !v.remember(nonceText, now) {
			return ErrRejected
		}
		return nil
	case typ == "" || strings.HasSuffix(typ, "#PasswordText"):
		return ErrPasswordText
	default:
		return ErrRejected
	}
}

func (v *Verifier) inWindow(at, now time.Time) bool {
	d := now.Sub(at)
	return d <= v.window && d >= -v.window
}

// remember records a nonce and reports whether it was new. A nonce matters
// for twice the window: after that its token is too old anyway.
func (v *Verifier) remember(nonce string, now time.Time) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if until, seen := v.nonces[nonce]; seen && now.Before(until) {
		return false
	}
	if len(v.nonces) >= maxNonces {
		for n, until := range v.nonces {
			if !now.Before(until) {
				delete(v.nonces, n)
			}
		}
		if len(v.nonces) >= maxNonces {
			// Still full of live nonces: drop arbitrary ones rather than
			// grow without bound. Their tokens could be replayed, but only
			// within the window and only by someone who has them.
			for n := range v.nonces {
				delete(v.nonces, n)
				if len(v.nonces) < maxNonces/2 {
					break
				}
			}
		}
	}
	v.nonces[nonce] = now.Add(2 * v.window)
	return true
}

func equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// parseTime reads an xsd:dateTime; one without a zone is taken as UTC.
func parseTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
