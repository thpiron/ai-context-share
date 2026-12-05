package identity

import (
	"strings"
	"testing"
	"time"
)

func newIdentity(t *testing.T, dir string) *Identity {
	t.Helper()
	id, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSetName(t *testing.T) {
	dir := t.TempDir()
	id := newIdentity(t, dir)
	if _, err := SetName(dir, "Alice"); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || got.Name != "Alice" || got.ID() != id.ID() {
		t.Fatalf("after SetName: %+v %v", got, err)
	}
	for _, bad := range []string{" Alice", "a\nb", strings.Repeat("x", 65), "evil‮"} {
		if _, err := SetName(dir, bad); err == nil {
			t.Errorf("SetName(%q) accepted", bad)
		}
	}
}

func TestCard(t *testing.T) {
	id := "abcdefghijklmnopqrstuvwxyz"
	card := FormatCard("https://acs.example.com/prefix/", id, "Alice B")
	if card != "https://acs.example.com/prefix/a/"+id+"#Alice%20B" {
		t.Fatalf("card %q", card)
	}
	server, gotID, name, err := ParseCard(card)
	if err != nil || server != "https://acs.example.com/prefix" || gotID != id || name != "Alice B" {
		t.Fatalf("ParseCard = %q %q %q %v", server, gotID, name, err)
	}
	if s, i, n, err := ParseCard(id); err != nil || s != "" || i != id || n != "" {
		t.Fatalf("bare id: %q %q %q %v", s, i, n, err)
	}
	for _, bad := range []string{"bob", "https://x/a/short", "https://x/s/" + id, "https://x/a/" + id + "#a%0Ab"} {
		if _, _, _, err := ParseCard(bad); err == nil {
			t.Errorf("ParseCard(%q) accepted", bad)
		}
	}
}

func TestReceived(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := Received{ServerID: "s-old", ID: "m-old", ReceivedAt: now.Add(-ReceivedRetention - time.Hour)}
	if err := RecordReceived(dir, old, old.ReceivedAt); err != nil {
		t.Fatal(err)
	}
	if err := RecordReceived(dir, Received{ServerID: "s1", ID: "m1", From: "f", ReceivedAt: now}, now); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"s1", "m1"} {
		if r, err := FindReceived(dir, ref); err != nil || r.From != "f" {
			t.Fatalf("FindReceived(%q) = %+v, %v", ref, r, err)
		}
	}
	if _, err := FindReceived(dir, "m-old"); err != ErrNotReceived {
		t.Fatalf("old entry kept: %v", err)
	}
}

func TestExportImport(t *testing.T) {
	src := t.TempDir()
	id := newIdentity(t, src)
	if _, err := SetName(src, "Alice"); err != nil {
		t.Fatal(err)
	}
	_ = SaveContacts(src, Contacts{"bob": "bbbbbbbbbbbbbbbbbbbbbbbbbb"})
	_ = SaveBlocked(src, Blocked{"dddddddddddddddddddddddddd"})
	data, err := Export(src, []byte("correct horse"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "-----BEGIN AGE ENCRYPTED FILE-----") || strings.Contains(string(data), "Alice") {
		t.Fatalf("export is not an armored age file:\n%s", data)
	}

	dst := t.TempDir()
	if _, err := Import(dst, data, []byte("wrong"), false); err == nil {
		t.Fatal("wrong passphrase accepted")
	}
	res, err := Import(dst, data, []byte("correct horse"), false)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := Load(dst)
	cs, _ := LoadContacts(dst)
	bl, _ := LoadBlocked(dst)
	if got.ID() != id.ID() || got.Name != "Alice" || cs["bob"] == "" || res.ContactsAdded != 1 || !bl.Has("dddddddddddddddddddddddddd") {
		t.Fatalf("imported %+v, contacts %v, blocked %v", got, cs, bl)
	}
	// Importing the same identity again is fine; a different one needs force.
	if _, err := Import(dst, data, []byte("correct horse"), false); err != nil {
		t.Fatalf("re-import: %v", err)
	}
	other := t.TempDir()
	newIdentity(t, other)
	if _, err := Import(other, data, []byte("correct horse"), false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("replaced a different identity without force: %v", err)
	}
	if _, err := Import(other, data, []byte("correct horse"), true); err != nil {
		t.Fatal(err)
	}
	// An alias pointing elsewhere is a conflict.
	conflict := t.TempDir()
	_ = SaveContacts(conflict, Contacts{"bob": "cccccccccccccccccccccccccc"})
	if _, err := Import(conflict, data, []byte("correct horse"), false); err == nil {
		t.Fatal("alias conflict accepted")
	}
}
