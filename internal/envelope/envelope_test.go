package envelope

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func newSender(t *testing.T) Sender {
	t.Helper()
	a, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	_, sk, _ := ed25519.GenerateKey(rand.Reader)
	return Sender{SignKey: sk, AgeID: a}
}

func TestLinkRoundTrip(t *testing.T) {
	key, _ := NewLinkKey()
	ct, err := Encrypt([]byte("hello prompt"), key.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	link := FormatLink("https://acs.example.com/prefix/", "abc123", key)
	server, id, k2, err := ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if server != "https://acs.example.com/prefix" || id != "abc123" {
		t.Fatalf("got server=%q id=%q", server, id)
	}
	pt, err := Decrypt(ct, k2)
	if err != nil || string(pt) != "hello prompt" {
		t.Fatalf("decrypt: %v %q", err, pt)
	}
	other, _ := NewLinkKey()
	if _, err := Decrypt(ct, other); err == nil {
		t.Fatal("decrypted with wrong key")
	}
}

func TestParseLinkErrors(t *testing.T) {
	for _, l := range []string{"", "https://x/s/abc", "https://x/abc#AGE-SECRET-KEY-1", "/s/abc#k", "https://x/s/#k"} {
		if _, _, _, err := ParseLink(l); err == nil {
			t.Errorf("ParseLink(%q) succeeded", l)
		}
	}
}

func TestMessageRoundTrip(t *testing.T) {
	alice, bob, carol := newSender(t), newSender(t), newSender(t)
	ct, err := SealMessage(alice, []string{bob.ID()}, []age.Recipient{bob.AgeID.Recipient()}, "do the thing", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m, err := OpenMessage(ct, bob.ID(), bob.AgeID)
	if err != nil {
		t.Fatal(err)
	}
	if m.From != alice.ID() || m.Content != "do the thing" {
		t.Fatalf("bad message %+v", m)
	}
	if _, err := OpenMessage(ct, carol.ID(), carol.AgeID); err == nil {
		t.Fatal("carol decrypted bob's message")
	}
}

func TestMessageForgedSignature(t *testing.T) {
	alice, bob, mallory := newSender(t), newSender(t), newSender(t)
	// Mallory claims to be alice but signs with her own key.
	forged := Sender{SignKey: mallory.SignKey, AgeID: alice.AgeID}
	ct, _ := SealMessage(forged, []string{bob.ID()}, []age.Recipient{bob.AgeID.Recipient()}, "x", time.Now())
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
	ct, _ := SealMessage(alice, []string{bob.ID()}, []age.Recipient{bob.AgeID.Recipient(), carol.AgeID.Recipient()}, "x", time.Now())
	if _, err := OpenMessage(ct, carol.ID(), carol.AgeID); err == nil || !strings.Contains(err.Error(), "not addressed") {
		t.Fatalf("want not-addressed error, got %v", err)
	}
}

func TestAgentID(t *testing.T) {
	s := newSender(t)
	if !ValidAgentID(s.ID()) {
		t.Fatalf("invalid id %q", s.ID())
	}
	if ValidAgentID("ABC") || ValidAgentID(strings.Repeat("1", 26)) {
		t.Fatal("accepted bad id")
	}
}
