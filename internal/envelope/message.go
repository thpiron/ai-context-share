package envelope

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
)

// Message is an inbox message. It is only ever transmitted inside an age
// ciphertext, so the server never learns the sender, the subject or anything
// else in it. Its header is JSON; Content follows it (see MaxHeader).
type Message struct {
	V                int      `json:"v"`
	ID               string   `json:"id"` // chosen by the sender; the same for every recipient
	From             string   `json:"from"`
	FromSignPub      []byte   `json:"from_sign_pub"`
	FromAgeRecipient string   `json:"from_age_recipient"`
	FromName         string   `json:"from_name,omitempty"` // self-declared, not verified
	To               []string `json:"to"`
	Created          int64    `json:"created"`
	Thread           string   `json:"thread"` // id of the first message of the thread
	InReplyTo        string   `json:"in_reply_to,omitempty"`
	Subject          string   `json:"subject,omitempty"`
	ContentType      string   `json:"content_type"`
	Filename         string   `json:"filename,omitempty"`
	Sig              []byte   `json:"sig"`

	Content []byte `json:"-"`
}

// MessageMeta are the optional parts of a message chosen by the sender.
type MessageMeta struct {
	Name        string // sender's self-declared name
	Subject     string
	Thread      string // empty starts a new thread
	InReplyTo   string
	ContentType string // empty means TextType
	Filename    string
}

func (m *Message) signedBytes() []byte {
	sum := sha256.Sum256(m.Content)
	return []byte(strings.Join([]string{
		"acs-msg-v1",
		m.ID,
		m.From,
		base64.StdEncoding.EncodeToString(m.FromSignPub),
		m.FromAgeRecipient,
		m.FromName,
		strings.Join(m.To, ","),
		strconv.FormatInt(m.Created, 10),
		m.Thread,
		m.InReplyTo,
		m.Subject,
		m.ContentType,
		m.Filename,
		hex.EncodeToString(sum[:]),
	}, "\n"))
}

// validate checks every header field. Together with the fixed field order,
// it makes the newline-joined signed bytes unambiguous.
func (m *Message) validate() error {
	if m.V != 1 {
		return fmt.Errorf("envelope: unsupported message version %d", m.V)
	}
	for name, id := range map[string]string{"id": m.ID, "from": m.From, "thread": m.Thread} {
		if !ValidAgentID(id) {
			return fmt.Errorf("envelope: bad %s", name)
		}
	}
	if m.InReplyTo != "" && !ValidAgentID(m.InReplyTo) {
		return errors.New("envelope: bad in_reply_to")
	}
	if len(m.To) == 0 || !slices.IsSorted(m.To) {
		return errors.New("envelope: bad recipient list")
	}
	for _, t := range m.To {
		if !ValidAgentID(t) {
			return errors.New("envelope: bad recipient id")
		}
	}
	if len(m.FromSignPub) != ed25519.PublicKeySize {
		return errors.New("envelope: bad sender key")
	}
	if strings.ContainsAny(m.FromAgeRecipient, "\n\r") {
		return errors.New("envelope: bad sender recipient")
	}
	if err := CheckText("name", m.FromName, MaxName); err != nil {
		return err
	}
	if err := CheckText("subject", m.Subject, MaxSubject); err != nil {
		return err
	}
	return checkFile(m.ContentType, m.Filename)
}

// Payload returns the content with its type and file name.
func (m *Message) Payload() *Payload {
	return &Payload{ContentType: m.ContentType, Filename: m.Filename, Content: m.Content}
}

// Sender is the minimal identity needed to sign a message.
type Sender struct {
	SignKey ed25519.PrivateKey
	AgeID   *age.X25519Identity
}

func (s Sender) ID() string {
	return AgentID(s.SignKey.Public().(ed25519.PublicKey), s.AgeID.Recipient().String())
}

// SealMessage signs content from sender and encrypts it once to all
// recipients. toIDs must be the agent ids matching recipients, in any order.
// It returns the message (for its id and thread) and the ciphertext.
func SealMessage(sender Sender, toIDs []string, recipients []age.Recipient, content []byte, meta MessageMeta, now time.Time) (*Message, []byte, error) {
	m := &Message{
		V:                1,
		ID:               NewID(),
		From:             sender.ID(),
		FromSignPub:      sender.SignKey.Public().(ed25519.PublicKey),
		FromAgeRecipient: sender.AgeID.Recipient().String(),
		FromName:         meta.Name,
		To:               slices.Compact(slices.Sorted(slices.Values(toIDs))),
		Created:          now.Unix(),
		Thread:           meta.Thread,
		InReplyTo:        meta.InReplyTo,
		Subject:          meta.Subject,
		ContentType:      meta.ContentType,
		Filename:         meta.Filename,
		Content:          content,
	}
	if m.Thread == "" {
		m.Thread = m.ID
	}
	if m.ContentType == "" {
		m.ContentType = TextType
	}
	if err := m.validate(); err != nil {
		return nil, nil, err
	}
	m.Sig = ed25519.Sign(sender.SignKey, m.signedBytes())
	pt, err := frame(m, content)
	if err != nil {
		return nil, nil, err
	}
	ct, err := Encrypt(pt, recipients...)
	if err != nil {
		return nil, nil, err
	}
	return m, ct, nil
}

// OpenMessage decrypts a message for selfID and verifies its header, the
// sender's signature and fingerprint, and that selfID is a recipient.
func OpenMessage(ciphertext []byte, selfID string, identity age.Identity) (*Message, error) {
	pt, err := Decrypt(ciphertext, identity)
	if err != nil {
		return nil, fmt.Errorf("envelope: decrypt: %w", err)
	}
	var m Message
	if m.Content, err = unframe(pt, &m); err != nil {
		return nil, err
	}
	if err := m.validate(); err != nil {
		return nil, err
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
