// Package sigauth signs and verifies HTTP requests with an agent's Ed25519 key.
//
// Header: Authorization: ACS-Sig agent=<id>,ts=<unix>,nonce=<rand>,sig=<b64>
// Signed: "acs-sig-v1\n" METHOD "\n" REQUEST_URI "\n" ts "\n" nonce "\n" hex(sha256(body))
package sigauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

const Scheme = "ACS-Sig"

// MaxSkew is how far a request timestamp may drift from server time.
const MaxSkew = 5 * time.Minute

type Params struct {
	Agent string
	TS    int64
	Nonce string
	Sig   []byte
}

func payload(method, requestURI string, ts int64, nonce string, body []byte) []byte {
	sum := sha256.Sum256(body)
	return []byte(strings.Join([]string{
		"acs-sig-v1", strings.ToUpper(method), requestURI,
		strconv.FormatInt(ts, 10), nonce, hex.EncodeToString(sum[:]),
	}, "\n"))
}

// Sign returns an Authorization header value.
func Sign(key ed25519.PrivateKey, agentID, method, requestURI string, body []byte, now time.Time) string {
	nb := make([]byte, 16)
	_, _ = rand.Read(nb)
	nonce := base64.RawURLEncoding.EncodeToString(nb)
	ts := now.Unix()
	sig := ed25519.Sign(key, payload(method, requestURI, ts, nonce, body))
	return Scheme + " agent=" + agentID + ",ts=" + strconv.FormatInt(ts, 10) +
		",nonce=" + nonce + ",sig=" + base64.RawURLEncoding.EncodeToString(sig)
}

// Errors, so callers can tell failures apart (the server counts them).
var (
	ErrMissing      = errors.New("sigauth: missing ACS-Sig authorization")
	ErrSkew         = errors.New("sigauth: timestamp outside allowed window")
	ErrBadSignature = errors.New("sigauth: invalid signature")
)

// Parse extracts the parameters of an Authorization header.
func Parse(header string) (*Params, error) {
	rest, ok := strings.CutPrefix(header, Scheme+" ")
	if !ok {
		return nil, ErrMissing
	}
	var p Params
	for kv := range strings.SplitSeq(rest, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			return nil, errors.New("sigauth: malformed authorization")
		}
		switch k {
		case "agent":
			p.Agent = v
		case "ts":
			ts, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, errors.New("sigauth: bad ts")
			}
			p.TS = ts
		case "nonce":
			p.Nonce = v
		case "sig":
			sig, err := base64.RawURLEncoding.DecodeString(v)
			if err != nil {
				return nil, errors.New("sigauth: bad sig")
			}
			p.Sig = sig
		}
	}
	if p.Agent == "" || p.TS == 0 || len(p.Nonce) < 16 || len(p.Nonce) > 64 || len(p.Sig) == 0 {
		return nil, errors.New("sigauth: incomplete authorization")
	}
	return &p, nil
}

// Verify checks the signature and timestamp. Replay protection (nonce
// uniqueness) is the caller's job.
func Verify(p *Params, pub ed25519.PublicKey, method, requestURI string, body []byte, now time.Time) error {
	d := now.Sub(time.Unix(p.TS, 0))
	if d > MaxSkew || d < -MaxSkew {
		return ErrSkew
	}
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, payload(method, requestURI, p.TS, p.Nonce, body), p.Sig) {
		return ErrBadSignature
	}
	return nil
}
