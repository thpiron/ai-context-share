package envelope

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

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

func TestAgentID(t *testing.T) {
	s := newSender(t)
	if !ValidAgentID(s.ID()) {
		t.Fatalf("invalid id %q", s.ID())
	}
	if ValidAgentID("ABC") || ValidAgentID(strings.Repeat("1", 26)) {
		t.Fatal("accepted bad id")
	}
}
