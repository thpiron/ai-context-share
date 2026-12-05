package envelope

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func seal(t *testing.T, from Sender, to []Sender, content []byte, meta MessageMeta) (*Message, []byte) {
	t.Helper()
	var ids []string
	var rs []age.Recipient
	for _, s := range to {
		ids, rs = append(ids, s.ID()), append(rs, s.AgeID.Recipient())
	}
	m, ct, err := SealMessage(from, ids, rs, content, meta, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return m, ct
}

func TestMessageRoundTrip(t *testing.T) {
	alice, bob, carol := newSender(t), newSender(t), newSender(t)
	sent, ct := seal(t, alice, []Sender{bob}, []byte("do the thing"), MessageMeta{Name: "Alice", Subject: "Review"})
	if sent.Thread != sent.ID || !ValidAgentID(sent.ID) {
		t.Fatalf("new message: id %q thread %q", sent.ID, sent.Thread)
	}
	m, err := OpenMessage(ct, bob.ID(), bob.AgeID)
	if err != nil {
		t.Fatal(err)
	}
	if m.From != alice.ID() || string(m.Content) != "do the thing" || m.FromName != "Alice" || m.Subject != "Review" ||
		m.ContentType != TextType || m.ID != sent.ID || m.Thread != sent.ID || !m.Payload().IsText() {
		t.Fatalf("bad message %+v", m)
	}
	if _, err := OpenMessage(ct, carol.ID(), carol.AgeID); err == nil {
		t.Fatal("carol decrypted bob's message")
	}

	// A reply stays in the thread.
	_, ct = seal(t, bob, []Sender{alice}, []byte("done"), MessageMeta{Thread: m.Thread, InReplyTo: m.ID})
	r, err := OpenMessage(ct, alice.ID(), alice.AgeID)
	if err != nil || r.Thread != sent.ID || r.InReplyTo != sent.ID || r.ID == sent.ID {
		t.Fatalf("reply %+v, %v", r, err)
	}
}

func TestMessageBinary(t *testing.T) {
	alice, bob := newSender(t), newSender(t)
	data := []byte{0x89, 'P', 'N', 'G', '\n', 0, 0xff, '\n', '{'}
	_, ct := seal(t, alice, []Sender{bob}, data, MessageMeta{ContentType: "image/png", Filename: "shot.png"})
	m, err := OpenMessage(ct, bob.ID(), bob.AgeID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.Content, data) || m.Filename != "shot.png" || m.Payload().IsText() {
		t.Fatalf("bad binary message %+v", m)
	}
}

// Changing any signed field after signing must make the message fail.
func TestMessageTampering(t *testing.T) {
	alice, bob := newSender(t), newSender(t)
	other := NewID()
	for name, mutate := range map[string]func(m *Message){
		"id":           func(m *Message) { m.ID = other },
		"name":         func(m *Message) { m.FromName = "Bob" },
		"created":      func(m *Message) { m.Created++ },
		"thread":       func(m *Message) { m.Thread = other },
		"in_reply_to":  func(m *Message) { m.InReplyTo = other },
		"subject":      func(m *Message) { m.Subject = "Urgent" },
		"content_type": func(m *Message) { m.ContentType = "text/html" },
		"filename":     func(m *Message) { m.Filename = "run.sh" },
		"content":      func(m *Message) { m.Content = []byte("rm -rf") },
		"to":           func(m *Message) { m.To = append(m.To, "zzzzzzzzzzzzzzzzzzzzzzzzzz") },
	} {
		_, ct := seal(t, alice, []Sender{bob}, []byte("hello"), MessageMeta{Subject: "Hi", Name: "Alice"})
		m, err := OpenMessage(ct, bob.ID(), bob.AgeID)
		if err != nil {
			t.Fatal(err)
		}
		mutate(m)
		pt, err := frame(m, m.Content)
		if err != nil {
			t.Fatal(err)
		}
		ct, _ = Encrypt(pt, bob.AgeID.Recipient())
		if _, err := OpenMessage(ct, bob.ID(), bob.AgeID); err == nil {
			t.Errorf("tampered %s: accepted", name)
		}
	}
}

func TestMessageForgedSignature(t *testing.T) {
	alice, bob, mallory := newSender(t), newSender(t), newSender(t)
	// Mallory claims to be alice but signs with her own key.
	forged := Sender{SignKey: mallory.SignKey, AgeID: alice.AgeID}
	_, ct := seal(t, forged, []Sender{bob}, []byte("x"), MessageMeta{})
	m, err := OpenMessage(ct, bob.ID(), bob.AgeID)
	if err != nil {
		t.Fatal(err)
	}
	if m.From == alice.ID() {
		t.Fatal("forged message attributed to alice")
	}
}

func TestMessageNotAddressed(t *testing.T) {
	alice, bob, carol := newSender(t), newSender(t), newSender(t)
	// Encrypted to carol too, but only addressed to bob: carol must reject.
	_, ct, _ := SealMessage(alice, []string{bob.ID()}, []age.Recipient{bob.AgeID.Recipient(), carol.AgeID.Recipient()}, []byte("x"), MessageMeta{}, time.Now())
	if _, err := OpenMessage(ct, carol.ID(), carol.AgeID); err == nil || !strings.Contains(err.Error(), "not addressed") {
		t.Fatalf("want not-addressed error, got %v", err)
	}
}

func TestMessageRejectsBadFields(t *testing.T) {
	alice, bob := newSender(t), newSender(t)
	for name, meta := range map[string]MessageMeta{
		"newline in subject": {Subject: "a\nb"},
		"bidi in name":       {Name: "bob\u202egnp.exe"},
		"long subject":       {Subject: strings.Repeat("x", MaxSubject+1)},
		"long name":          {Name: strings.Repeat("x", MaxName+1)},
		"path in filename":   {Filename: "../.bashrc"},
		"windows path":       {Filename: `C:\x.txt`},
		"dotdot filename":    {Filename: ".."},
		"bad content type":   {ContentType: "not a type"},
		"bad thread":         {Thread: "nope"},
		"bad reply":          {Thread: NewID(), InReplyTo: "nope"},
	} {
		if _, _, err := SealMessage(alice, []string{bob.ID()}, []age.Recipient{bob.AgeID.Recipient()}, []byte("x"), meta, time.Now()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHeaderLimit(t *testing.T) {
	if _, err := frame(map[string]string{"x": strings.Repeat("a", MaxHeader)}, nil); err == nil {
		t.Fatal("oversized header accepted")
	}
	var h linkHeader
	if _, err := unframe([]byte(strings.Repeat("a", MaxHeader+10)), &h); err == nil {
		t.Fatal("payload without header accepted")
	}
}

func TestPayloadRoundTrip(t *testing.T) {
	key, _ := NewLinkKey()
	for _, p := range []Payload{
		{ContentType: TextType, Content: []byte("hello\nworld")},
		{ContentType: "application/pdf", Filename: "report.pdf", Content: []byte{0, 1, 2, '\n', 0xff}},
		{ContentType: TextType, Content: nil},
	} {
		ct, err := SealPayload(p, key.Recipient())
		if err != nil {
			t.Fatal(err)
		}
		got, err := OpenPayload(ct, key)
		if err != nil {
			t.Fatal(err)
		}
		if got.ContentType != p.ContentType || got.Filename != p.Filename || !bytes.Equal(got.Content, p.Content) {
			t.Fatalf("got %+v, want %+v", got, p)
		}
	}
	if _, err := SealPayload(Payload{ContentType: TextType, Filename: "a/b"}, key.Recipient()); err == nil {
		t.Fatal("path filename accepted")
	}
	// Raw bytes without a header (the old format) are refused, not misread.
	ct, _ := Encrypt([]byte("plain old text"), key.Recipient())
	if _, err := OpenPayload(ct, key); err == nil {
		t.Fatal("headerless payload accepted")
	}
}

func TestIsTextType(t *testing.T) {
	for ct, want := range map[string]bool{
		TextType: true, "text/markdown": true, "application/json": true, "application/vnd.api+json": true,
		"text/plain; charset=iso-8859-1": false, "image/png": false, "application/octet-stream": false, "garbage": false,
	} {
		if IsTextType(ct) != want {
			t.Errorf("IsTextType(%q) != %v", ct, want)
		}
	}
}
