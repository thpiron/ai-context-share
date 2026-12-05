package ops

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/thpiron/ai-context-share/internal/client"
	"github.com/thpiron/ai-context-share/internal/server"
	"github.com/thpiron/ai-context-share/internal/store"
)

func startServer(t *testing.T) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.Open(context.Background(), "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ts := httptest.NewServer(server.New(st, server.DefaultConfig(), slog.New(slog.DiscardHandler)).Router())
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestServerResolution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ACS_HOME", home)
	t.Setenv("ACS_SERVER", "")

	o, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	if o.Server != "" || o.ServerSource != "" {
		t.Fatalf("nothing set: %q from %q", o.Server, o.ServerSource)
	}
	if _, err := o.Share(context.Background(), Text([]byte("x")), 0, false); !errors.Is(err, client.ErrNoServer) {
		t.Fatalf("share without server: %v", err)
	}

	s, err := o.SetServer("acs.example.com/")
	if err != nil || s != "https://acs.example.com" || o.Server != s || o.ServerSource != "config" {
		t.Fatalf("SetServer = %q, %v; ops %q from %q", s, err, o.Server, o.ServerSource)
	}
	if o, _ = New(""); o.Server != "https://acs.example.com" || o.ServerSource != "config" {
		t.Fatalf("saved: %q from %q", o.Server, o.ServerSource)
	}
	t.Setenv("ACS_SERVER", "https://env.example.com")
	if o, _ = New(""); o.Server != "https://env.example.com" || o.ServerSource != "ACS_SERVER" {
		t.Fatalf("env: %q from %q", o.Server, o.ServerSource)
	}
	if o, _ = New("https://flag.example.com/"); o.Server != "https://flag.example.com" || o.ServerSource != "flag" {
		t.Fatalf("flag: %q from %q", o.Server, o.ServerSource)
	}
	// Saving while the env var is set keeps the env var in effect.
	o, _ = New("")
	if _, err := o.SetServer("https://other.example.com"); err != nil || o.Server != "https://env.example.com" {
		t.Fatalf("SetServer under env: %v, %q", err, o.Server)
	}

	for _, bad := range []string{"", "ftp://x", "https://", "https://u:p@x", "https://x/?q=1", "https://x/#f"} {
		if _, err := o.SetServer(bad); err == nil {
			t.Errorf("SetServer(%q) accepted", bad)
		}
	}
}

func TestSetupSavesFlagServer(t *testing.T) {
	url := startServer(t)
	t.Setenv("ACS_HOME", t.TempDir())
	t.Setenv("ACS_SERVER", "")
	o, _ := New(url)
	if _, err := o.Setup(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if o, _ = New(""); o.Server != url {
		t.Fatalf("server after setup --server: %q", o.Server)
	}
}

func statuses(r *DoctorReport) map[string]string {
	m := map[string]string{}
	for _, c := range r.Checks {
		m[c.Name] = c.Status
		if c.Status != CheckOK && c.Status != "" && c.Fix == "" && c.Name != "registered" {
			panic("no fix for " + c.Name)
		}
	}
	return m
}

func TestDoctor(t *testing.T) {
	ctx := context.Background()
	url := startServer(t)
	t.Setenv("ACS_SERVER", "")

	// Nothing configured.
	o := &Ops{Dir: t.TempDir()}
	r := o.Doctor(ctx, false)
	if s := statuses(r); r.OK || r.CanShareLinks || s["server"] != CheckFail || s["identity"] != CheckInfo || s["path"] != "" {
		t.Fatalf("empty: %+v", r)
	}

	// Unreachable server.
	o.Server, o.ServerSource = "http://127.0.0.1:1", "config"
	r = o.Doctor(ctx, false)
	if s := statuses(r); r.OK || s["reachable"] != CheckFail {
		t.Fatalf("unreachable: %+v", r)
	}

	// Reachable, no identity: links work.
	o.Server = url
	r = o.Doctor(ctx, false)
	if s := statuses(r); !r.OK || !r.CanShareLinks || r.CanUseInbox || s["reachable"] != CheckOK || s["identity"] != CheckInfo {
		t.Fatalf("no identity: %+v", r)
	}

	// Identity but not registered.
	if _, err := o.Init(""); err != nil {
		t.Fatal(err)
	}
	r = o.Doctor(ctx, false)
	if s := statuses(r); !r.OK || r.CanUseInbox || s["registered"] != CheckWarn || r.AgentID == "" {
		t.Fatalf("unregistered: %+v", r)
	}

	// Registered: everything works, and the card is there to give away.
	if _, err := o.Setup(ctx, "Alice"); err != nil {
		t.Fatal(err)
	}
	r = o.Doctor(ctx, false)
	if s := statuses(r); !r.OK || !r.CanUseInbox || s["registered"] != CheckOK || r.Card == "" {
		t.Fatalf("registered: %+v", r)
	}

	// Plain http to a public host is a warning.
	o.Server = "http://acs.invalid"
	if s := statuses(o.Doctor(ctx, false)); s["https"] != CheckWarn {
		t.Fatalf("http: %v", s)
	}
}

// Messages are listed from contacts and in conversations this agent is part
// of; the rest is counted. Blocked senders' messages are deleted unread.
func TestInboxFilter(t *testing.T) {
	ctx := context.Background()
	url := startServer(t)
	t.Setenv("ACS_SERVER", "")
	agent := func(name string) (*Ops, string) {
		o := &Ops{Dir: t.TempDir(), Server: url}
		info, err := o.Setup(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return o, info.AgentID
	}
	alice, aid := agent("Alice")
	bob, bid := agent("Bob")
	carol, cid := agent("Carol")
	if _, err := alice.ContactsAdd(ctx, "bob", bid); err != nil {
		t.Fatal(err)
	}
	send := func(from *Ops, to, text string) *SendResult {
		t.Helper()
		r, err := from.Send(ctx, []string{to}, Text([]byte(text)), SendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	inbox := func(all bool) *InboxResult {
		t.Helper()
		r, err := alice.Inbox(ctx, 50, all)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	send(bob, aid, "from a contact")
	send(carol, aid, "from a stranger")
	if r := inbox(false); len(r.Messages) != 1 || r.Messages[0].From != bid || r.Hidden != 1 {
		t.Fatalf("default list: %+v", r)
	}
	if r := inbox(true); len(r.Messages) != 2 || r.Hidden != 0 {
		t.Fatalf("--all: %+v", r)
	}

	// Alice writes to carol: carol's answer in that thread is listed.
	sent := send(alice, cid, "question")
	ms, err := carol.Inbox(ctx, 50, true)
	if err != nil {
		t.Fatal(err)
	}
	var q string
	for _, m := range ms.Messages {
		if m.Thread == sent.Thread {
			q = m.ID
		}
	}
	if _, err := carol.Reply(ctx, q, false, Text([]byte("answer")), SendOptions{}); err != nil {
		t.Fatal(err)
	}
	if r := inbox(false); len(r.Messages) != 2 || r.Hidden != 1 {
		t.Fatalf("answer in a known thread: %+v", r)
	}
	// An unfiltered wait ignores the stranger; a thread wait doesn't.
	PollInterval = 10 * time.Millisecond
	if w, err := alice.Wait(ctx, WaitFilter{From: cid}, time.Second); err != nil || len(w.Messages) != 2 {
		t.Fatalf("wait --from: %+v, %v", w, err)
	}

	// Blocking: removed from contacts, messages deleted unread.
	b, err := alice.Block("bob")
	if err != nil || b.AgentID != bid || len(b.ContactsRemoved) != 1 {
		t.Fatalf("block: %+v, %v", b, err)
	}
	send(bob, aid, "again")
	if r := inbox(true); r.Discarded != 2 || len(r.Messages) != 2 {
		t.Fatalf("blocked: %+v", r)
	}
	if r := inbox(true); r.Discarded != 0 {
		t.Fatalf("blocked messages not deleted: %+v", r)
	}
	if _, err := alice.Block(aid); err == nil {
		t.Fatal("blocked itself")
	}
	// Adding a blocked agent as a contact lifts the block.
	if c, err := alice.ContactsAdd(ctx, "bob", bid); err != nil || len(c.Warnings) == 0 {
		t.Fatalf("re-add: %+v, %v", c, err)
	}
	if bl, _ := alice.BlockedList(); len(bl) != 0 {
		t.Fatalf("still blocked: %v", bl)
	}
}
