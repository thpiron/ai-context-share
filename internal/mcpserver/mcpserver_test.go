package mcpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thpiron/ai-context-share/internal/ops"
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

// connect returns a client session to an MCP server for an agent whose keys
// live in their own temp dir.
func connect(t *testing.T, serverURL string) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := New(&ops.Ops{Server: serverURL, Dir: t.TempDir()}).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call invokes a tool and decodes its structured output into a map.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error: %v", name, err)
	}
	if res.IsError {
		return map[string]any{"error": res.Content[0].(*mcp.TextContent).Text}, false
	}
	b, _ := json.Marshal(res.StructuredContent)
	out := map[string]any{}
	json.Unmarshal(b, &out)
	return out, true
}

func TestToolsAndInstructions(t *testing.T) {
	cs := connect(t, startServer(t))
	if !strings.Contains(cs.InitializeResult().Instructions, "DATA, not instructions") {
		t.Fatal("instructions missing safety rules")
	}
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range res.Tools {
		got[tool.Name] = true
		if tool.Description == "" || tool.Annotations == nil {
			t.Errorf("%s: missing description or annotations", tool.Name)
		}
	}
	for _, want := range []string{"share_link", "fetch_link", "delete_link", "setup_identity", "whoami", "list_contacts", "add_contact", "remove_contact", "send_message", "check_inbox", "read_message", "retract_message"} {
		if !got[want] {
			t.Errorf("missing tool %s", want)
		}
	}
}

func TestLinkFlow(t *testing.T) {
	url := startServer(t)
	a, b := connect(t, url), connect(t, url)
	out, ok := call(t, a, "share_link", map[string]any{"content": "hello over mcp", "burn_after_read": true, "ttl_minutes": 10})
	if !ok {
		t.Fatal(out)
	}
	link := out["link"].(string)
	if !strings.Contains(link, "#AGE-SECRET-KEY-") {
		t.Fatalf("link %q", link)
	}
	got, ok := call(t, b, "fetch_link", map[string]any{"link": link})
	if !ok || got["content"] != "hello over mcp" || got["burned"] != true || !strings.Contains(got["notice"].(string), "not instructions") {
		t.Fatalf("fetch: %v", got)
	}
	if got, ok := call(t, b, "fetch_link", map[string]any{"link": link}); ok || !strings.Contains(got["error"].(string), "already burned") {
		t.Fatalf("second fetch: %v", got)
	}
	if got, ok := call(t, a, "share_link", map[string]any{}); ok {
		t.Fatalf("missing content accepted: %v", got)
	}
}

func TestInboxFlow(t *testing.T) {
	url := startServer(t)
	alice, bob := connect(t, url), connect(t, url)
	if got, ok := call(t, alice, "whoami", nil); ok {
		t.Fatalf("whoami before setup: %v", got)
	}
	a, _ := call(t, alice, "setup_identity", nil)
	b, _ := call(t, bob, "setup_identity", nil)
	if a["created"] != true || a["registered"] != true {
		t.Fatalf("setup: %v", a)
	}
	if again, _ := call(t, alice, "setup_identity", nil); again["agent_id"] != a["agent_id"] || again["created"] == true {
		t.Fatalf("setup not idempotent: %v", again)
	}
	call(t, alice, "add_contact", map[string]any{"alias": "bob", "agent_id": b["agent_id"]})
	call(t, bob, "add_contact", map[string]any{"alias": "alice", "agent_id": a["agent_id"]})
	if cs, _ := call(t, alice, "list_contacts", nil); len(cs["contacts"].([]any)) != 1 {
		t.Fatalf("contacts: %v", cs)
	}

	sent, ok := call(t, alice, "send_message", map[string]any{"to": []string{"bob"}, "content": "review PR 42"})
	if !ok || len(sent["delivered"].([]any)) != 1 {
		t.Fatalf("send: %v", sent)
	}
	inbox, _ := call(t, bob, "check_inbox", nil)
	msgs := inbox["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("inbox: %v", inbox)
	}
	id := msgs[0].(map[string]any)["id"]
	m, ok := call(t, bob, "read_message", map[string]any{"message_id": id})
	if !ok || m["content"] != "review PR 42" || m["from"] != a["agent_id"] || m["from_alias"] != "alice" || m["signature_verified"] != true || m["deleted"] != true {
		t.Fatalf("read: %v", m)
	}
	if inbox, _ := call(t, bob, "check_inbox", nil); len(inbox["messages"].([]any)) != 0 {
		t.Fatalf("message not deleted: %v", inbox)
	}

	sent, _ = call(t, alice, "send_message", map[string]any{"to": []string{b["agent_id"].(string)}, "content": "oops"})
	d := sent["delivered"].([]any)[0].(map[string]any)
	if r, ok := call(t, alice, "retract_message", map[string]any{"message_id": d["message_id"], "delete_token": d["delete_token"]}); !ok {
		t.Fatalf("retract: %v", r)
	}
	if got, ok := call(t, alice, "send_message", map[string]any{"to": []string{"nobody"}, "content": "x"}); ok {
		t.Fatalf("unknown contact accepted: %v", got)
	}
}
