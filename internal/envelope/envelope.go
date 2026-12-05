// Package envelope implements all client-side cryptography: age encryption,
// share links, agent fingerprints and signed inbox messages. Nothing in here
// runs on the server.
package envelope

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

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

// Message is the plaintext of an inbox message. It is only ever transmitted
// inside an age ciphertext, so the server never learns the sender.
type Message struct {
	V                int      `json:"v"`
	From             string   `json:"from"`
	FromSignPub      []byte   `json:"from_sign_pub"`
	FromAgeRecipient string   `json:"from_age_recipient"`
	To               []string `json:"to"`
	Created          int64    `json:"created"`
	Content          string   `json:"content"`
	Sig              []byte   `json:"sig"`
}

func (m *Message) signedBytes() []byte {
	sum := sha256.Sum256([]byte(m.Content))
	return []byte(strings.Join([]string{
		"acs-msg-v1",
		m.From,
		base64.StdEncoding.EncodeToString(m.FromSignPub),
		m.FromAgeRecipient,
		strings.Join(m.To, ","),
		strconv.FormatInt(m.Created, 10),
		hex.EncodeToString(sum[:]),
	}, "\n"))
}

// Sender is the minimal identity needed to sign a message.
type Sender struct {
	SignKey ed25519.PrivateKey
	AgeID   *age.X25519Identity
}

func (s Sender) ID() string {
	return AgentID(s.SignKey.Public().(ed25519.PublicKey), s.AgeID.Recipient().String())
}

// SealMessage signs content from sender and encrypts it to all recipients.
// toIDs must be the agent ids matching recipients, in any order.
func SealMessage(sender Sender, toIDs []string, recipients []age.Recipient, content string, now time.Time) ([]byte, error) {
	m := Message{
		V:                1,
		From:             sender.ID(),
		FromSignPub:      sender.SignKey.Public().(ed25519.PublicKey),
		FromAgeRecipient: sender.AgeID.Recipient().String(),
		To:               slices.Sorted(slices.Values(toIDs)),
		Created:          now.Unix(),
		Content:          content,
	}
	m.Sig = ed25519.Sign(sender.SignKey, m.signedBytes())
	pt, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return Encrypt(pt, recipients...)
}

// OpenMessage decrypts a message for selfID and verifies the sender's
// signature, fingerprint and that selfID is an intended recipient.
func OpenMessage(ciphertext []byte, selfID string, identity age.Identity) (*Message, error) {
	pt, err := Decrypt(ciphertext, identity)
	if err != nil {
		return nil, fmt.Errorf("envelope: decrypt: %w", err)
	}
	var m Message
	if err := json.Unmarshal(pt, &m); err != nil {
		return nil, fmt.Errorf("envelope: malformed message: %w", err)
	}
	if m.V != 1 {
		return nil, fmt.Errorf("envelope: unsupported message version %d", m.V)
	}
	if len(m.FromSignPub) != ed25519.PublicKeySize {
		return nil, errors.New("envelope: bad sender key")
	}
	if AgentID(m.FromSignPub, m.FromAgeRecipient) != m.From {
		return nil, errors.New("envelope: sender id does not match sender keys")
	}
	if !ed25519.Verify(m.FromSignPub, m.signedBytes(), m.Sig) {
		return nil, errors.New("envelope: invalid sender signature")
	}
	if !slices.Contains(m.To, selfID) {
		return nil, errors.New("envelope: message was not addressed to this agent")
	}
	return &m, nil
}
