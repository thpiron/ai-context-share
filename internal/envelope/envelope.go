// Package envelope implements all client-side cryptography: age encryption,
// share links, agent fingerprints and signed inbox messages. Nothing in here
// runs on the server.
package envelope

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"filippo.io/age"
)

// Encrypt seals plaintext to every recipient with age.
func Encrypt(plaintext []byte, recipients ...age.Recipient) ([]byte, error) {
	if len(recipients) == 0 {
		return nil, errors.New("envelope: no recipients")
	}
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recipients...)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plaintext); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Decrypt opens an age ciphertext with any of the given identities.
func Decrypt(ciphertext []byte, identities ...age.Identity) ([]byte, error) {
	r, err := age.Decrypt(bytes.NewReader(ciphertext), identities...)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// NewLinkKey generates a throwaway identity used to encrypt a single share.
func NewLinkKey() (*age.X25519Identity, error) { return age.GenerateX25519Identity() }

// FormatLink builds a share link. The key lives in the URL fragment, which
// HTTP clients never send to the server.
func FormatLink(server, id string, key *age.X25519Identity) string {
	return strings.TrimRight(server, "/") + "/s/" + id + "#" + key.String()
}

// ParseLink splits a share link into server base URL, share id and key.
func ParseLink(link string) (server, id string, key *age.X25519Identity, err error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return "", "", nil, fmt.Errorf("envelope: bad link: %w", err)
	}
	i := strings.LastIndex(u.Path, "/s/")
	if u.Scheme == "" || u.Host == "" || i < 0 || u.Fragment == "" {
		return "", "", nil, errors.New("envelope: bad link: want <server>/s/<id>#<key>")
	}
	id = u.Path[i+3:]
	if id == "" || strings.Contains(id, "/") {
		return "", "", nil, errors.New("envelope: bad link: missing share id")
	}
	key, err = age.ParseX25519Identity(u.Fragment)
	if err != nil {
		return "", "", nil, fmt.Errorf("envelope: bad link key: %w", err)
	}
	base := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path[:i]}
	return base.String(), id, key, nil
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// AgentID is the fingerprint of an agent's public keys. Because the id commits
// to the keys, a server cannot substitute keys without the id changing.
func AgentID(signPub ed25519.PublicKey, ageRecipient string) string {
	h := sha256.New()
	h.Write([]byte("acs-agent-v1\n"))
	h.Write(signPub)
	h.Write([]byte("\n" + ageRecipient))
	return strings.ToLower(b32.EncodeToString(h.Sum(nil)))[:26]
}

// ValidAgentID reports whether s looks like an agent id.
func ValidAgentID(s string) bool {
	if len(s) != 26 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}
