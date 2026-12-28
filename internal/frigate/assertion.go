package frigate

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"time"
)

// ClientAssertionType is the OAuth2 client_assertion_type of a signed JWT
// (RFC 7523).
const ClientAssertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"

// assertionLifetime is how long a client assertion is valid: long enough
// for clock skew between the Pi and the token endpoint, short enough that a
// copied assertion is soon worthless. Each one has its own jti.
const assertionLifetime = 3 * time.Minute

// iatBackdate puts the assertion's iat this far in the past. authentik
// refuses an iat in the future, and the Pi has no real-time clock: a
// slightly fast clock (or one not yet synced) would make every assertion
// fail. exp stays assertionLifetime after the real time; there is no nbf.
const iatBackdate = time.Minute

// LoadKey reads an ECDSA P-256 private key from a PEM file: "PRIVATE KEY"
// (PKCS #8, as openssl genpkey writes) or "EC PRIVATE KEY" (SEC 1). Errors
// never contain key material.
func LoadKey(path string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var key any
	for rest := data; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		switch block.Type {
		case "PRIVATE KEY":
			key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		case "EC PRIVATE KEY":
			key, err = x509.ParseECPrivateKey(block.Bytes)
		default:
			continue // e.g. "EC PARAMETERS" before the key
		}
		if err != nil {
			return nil, fmt.Errorf("%s: unreadable %s", path, block.Type)
		}
		break
	}
	if key == nil {
		return nil, fmt.Errorf("%s: no PEM private key", path)
	}
	ec, ok := key.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s: not an ECDSA P-256 key (ES256)", path)
	}
	return ec, nil
}

// JWK is a public EC key as a JSON Web Key (RFC 7517).
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	Kid string `json:"kid,omitempty"`
	Use string `json:"use,omitempty"`
	Alg string `json:"alg,omitempty"`
}

// PublicJWK returns the public half of key, with kid (empty: the RFC 7638
// thumbprint), for signing with ES256.
func PublicJWK(key *ecdsa.PrivateKey, kid string) (JWK, error) {
	pub, err := key.PublicKey.ECDH()
	if err != nil {
		return JWK{}, err
	}
	b := pub.Bytes() // 0x04 || X || Y, 32 bytes each
	if len(b) != 65 {
		return JWK{}, errors.New("unexpected P-256 public key length")
	}
	enc := base64.RawURLEncoding.EncodeToString
	j := JWK{Kty: "EC", Crv: "P-256", X: enc(b[1:33]), Y: enc(b[33:]), Use: "sig", Alg: "ES256"}
	if kid == "" {
		kid = j.Thumbprint()
	}
	j.Kid = kid
	return j, nil
}

// Thumbprint is the RFC 7638 SHA-256 thumbprint of the key, base64url.
func (j JWK) Thumbprint() string {
	// The required members in lexicographic order, no whitespace.
	canon := fmt.Sprintf(`{"crv":%q,"kty":%q,"x":%q,"y":%q}`, j.Crv, j.Kty, j.X, j.Y)
	sum := sha256.Sum256([]byte(canon))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Claims of a client assertion. Empty Issuer and Subject default to the
// client id, an empty Audience to the token URL (RFC 7523 section 3).
type Claims struct {
	Issuer, Subject, Audience string
}

// assertionGrant authenticates the client with a JWT signed by the key in
// keyFile (private_key_jwt, RFC 7523). The key is read for every assertion,
// so it may be rotated.
type assertionGrant struct {
	keyFile, kid string
	clientID     string
	claims       Claims // defaults filled in
	now          func() time.Time
}

func newAssertionGrant(keyFile, kid, clientID, tokenURL string, c Claims, now func() time.Time) *assertionGrant {
	if c.Issuer == "" {
		c.Issuer = clientID
	}
	if c.Subject == "" {
		c.Subject = clientID
	}
	if c.Audience == "" {
		c.Audience = tokenURL
	}
	return &assertionGrant{keyFile: keyFile, kid: kid, clientID: clientID, claims: c, now: now}
}

func (g *assertionGrant) hint() string {
	return "clock skew (is the time synced?) or a key the provider does not trust (kid, registered JWK)?"
}

func (g *assertionGrant) form() (url.Values, error) {
	key, err := LoadKey(g.keyFile)
	if err != nil {
		return nil, fmt.Errorf("frigate key: %w", err)
	}
	jwt, err := g.sign(key)
	if err != nil {
		return nil, fmt.Errorf("frigate key: %w", err)
	}
	return url.Values{
		"client_assertion_type": {ClientAssertionType},
		"client_assertion":      {jwt},
	}, nil
}

func (g *assertionGrant) sign(key *ecdsa.PrivateKey) (string, error) {
	jwk, err := PublicJWK(key, g.kid)
	if err != nil {
		return "", err
	}
	var jti [16]byte
	if _, err := rand.Read(jti[:]); err != nil {
		return "", err
	}
	now := g.now()
	header, _ := json.Marshal(map[string]string{"alg": "ES256", "typ": "JWT", "kid": jwk.Kid})
	payload, _ := json.Marshal(map[string]any{
		"iss": g.claims.Issuer,
		"sub": g.claims.Subject,
		"aud": g.claims.Audience,
		"iat": now.Add(-iatBackdate).Unix(),
		"exp": now.Add(assertionLifetime).Unix(),
		"jti": hex.EncodeToString(jti[:]),
	})
	enc := base64.RawURLEncoding.EncodeToString
	input := enc(header) + "." + enc(payload)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64) // JWS ES256: R || S, 32 bytes each
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + enc(sig), nil
}

// passwordGrant authenticates with authentik's service-account form:
// username and an app password as the password.
type passwordGrant struct {
	user, passwordFile string
}

func (g passwordGrant) hint() string {
	return "check the user, its app password and the client id"
}

func (g passwordGrant) form() (url.Values, error) {
	password, err := readSecret(g.passwordFile)
	if err != nil {
		return nil, fmt.Errorf("frigate app password: %w", err)
	}
	return url.Values{"username": {g.user}, "password": {password}}, nil
}
