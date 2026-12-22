package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/thpiron/ai-context-share/internal/envelope"
	"github.com/thpiron/ai-context-share/internal/sigauth"
	"github.com/thpiron/ai-context-share/internal/store"
	"github.com/thpiron/ai-context-share/internal/version"
)

func newTestServer(t *testing.T, cfg Config) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.Open(context.Background(), "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ts := httptest.NewServer(New(st, cfg, slog.New(slog.DiscardHandler)).Router())
	t.Cleanup(ts.Close)
	return ts
}

func do(t *testing.T, method, url string, body any, hdr map[string]string) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		r = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		r = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, url, r)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func ageCT(t *testing.T) []byte {
	k, _ := age.GenerateX25519Identity()
	ct, err := envelope.Encrypt([]byte("secret"), k.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

func TestShareLifecycle(t *testing.T) {
	ts := newTestServer(t, DefaultConfig())
	code, res := do(t, "POST", ts.URL+"/v1/shares", map[string]any{"ciphertext": ageCT(t), "burn_after_read": true}, nil)
	if code != 201 {
		t.Fatalf("create: %d %v", code, res)
	}
	id := res["id"].(string)
	if code, _ := do(t, "GET", ts.URL+"/v1/shares/"+id, nil, nil); code != 200 {
		t.Fatalf("get: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/shares/"+id, nil, nil); code != 404 {
		t.Fatalf("burned get: %d", code)
	}

	_, res = do(t, "POST", ts.URL+"/v1/shares", map[string]any{"ciphertext": ageCT(t), "ttl_seconds": 120}, nil)
	id, tok := res["id"].(string), res["delete_token"].(string)
	if code, _ := do(t, "DELETE", ts.URL+"/v1/shares/"+id, nil, map[string]string{"X-Delete-Token": "nope"}); code != 403 {
		t.Fatalf("bad token delete: %d", code)
	}
	if code, _ := do(t, "DELETE", ts.URL+"/v1/shares/"+id, nil, map[string]string{"X-Delete-Token": tok}); code != 204 {
		t.Fatalf("delete: %d", code)
	}
}

func TestShareValidation(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxBlob = 1024
	ts := newTestServer(t, cfg)
	cases := map[string]struct {
		body any
		want int
	}{
		"plaintext":  {map[string]any{"ciphertext": []byte("hello")}, 400},
		"ttl small":  {map[string]any{"ciphertext": ageCT(t), "ttl_seconds": 5}, 400},
		"ttl big":    {map[string]any{"ciphertext": ageCT(t), "ttl_seconds": 1 << 40}, 400},
		"too big":    {map[string]any{"ciphertext": append([]byte("age-encryption.org/v1\n"), make([]byte, 1100)...)}, 413},
		"huge body":  {[]byte(`{"ciphertext":"` + strings.Repeat("A", 100000) + `"}`), 413},
		"not json":   {[]byte("nope"), 400},
		"missing ct": {map[string]any{}, 400},
	}
	for name, tc := range cases {
		if code, res := do(t, "POST", ts.URL+"/v1/shares", tc.body, nil); code != tc.want {
			t.Errorf("%s: got %d want %d (%v)", name, code, tc.want, res)
		}
	}
}

type agent struct {
	id  string
	sk  ed25519.PrivateKey
	age *age.X25519Identity
}

func newAgent(t *testing.T) agent {
	a, _ := age.GenerateX25519Identity()
	_, sk, _ := ed25519.GenerateKey(rand.Reader)
	return agent{id: envelope.AgentID(sk.Public().(ed25519.PublicKey), a.Recipient().String()), sk: sk, age: a}
}

func (a agent) sign(method, uri string, body []byte, now time.Time) map[string]string {
	return map[string]string{"Authorization": sigauth.Sign(a.sk, a.id, method, uri, body, now)}
}

func (a agent) register(t *testing.T, base string) int {
	body, _ := json.Marshal(map[string]any{"sign_pub": []byte(a.sk.Public().(ed25519.PublicKey)), "age_recipient": a.age.Recipient().String()})
	code, _ := do(t, "POST", base+"/v1/agents", body, a.sign("POST", "/v1/agents", body, time.Now()))
	return code
}

func TestRegisterRequiresPossession(t *testing.T) {
	ts := newTestServer(t, DefaultConfig())
	alice, mallory := newAgent(t), newAgent(t)
	body, _ := json.Marshal(map[string]any{"sign_pub": []byte(alice.sk.Public().(ed25519.PublicKey)), "age_recipient": alice.age.Recipient().String()})
	// Mallory signs alice's registration with her own key but alice's id.
	forged := agent{id: alice.id, sk: mallory.sk}
	if code, _ := do(t, "POST", ts.URL+"/v1/agents", body, forged.sign("POST", "/v1/agents", body, time.Now())); code != 401 {
		t.Fatalf("forged register: %d", code)
	}
	if code := alice.register(t, ts.URL); code != 201 {
		t.Fatalf("register: %d", code)
	}
	code, res := do(t, "GET", ts.URL+"/v1/agents/"+alice.id, nil, nil)
	if code != 200 || res["age_recipient"] != alice.age.Recipient().String() {
		t.Fatalf("get agent: %d %v", code, res)
	}
}

func TestInbox(t *testing.T) {
	ts := newTestServer(t, DefaultConfig())
	bob, carol := newAgent(t), newAgent(t)
	bob.register(t, ts.URL)
	carol.register(t, ts.URL)

	if code, _ := do(t, "POST", ts.URL+"/v1/agents/nobody/inbox", map[string]any{"ciphertext": ageCT(t)}, nil); code != 404 {
		t.Fatalf("post to unknown inbox: %d", code)
	}
	_, res := do(t, "POST", ts.URL+"/v1/agents/"+bob.id+"/inbox", map[string]any{"ciphertext": ageCT(t)}, nil)
	msgID := res["id"].(string)
	_, res = do(t, "POST", ts.URL+"/v1/agents/"+bob.id+"/inbox", map[string]any{"ciphertext": ageCT(t)}, nil)
	retractID, retractTok := res["id"].(string), res["delete_token"].(string)

	now := time.Now()
	if code, _ := do(t, "GET", ts.URL+"/v1/inbox", nil, nil); code != 401 {
		t.Fatalf("unsigned list: %d", code)
	}
	if code, res := do(t, "GET", ts.URL+"/v1/inbox", nil, carol.sign("GET", "/v1/inbox", nil, now)); code != 200 || len(res["messages"].([]any)) != 0 {
		t.Fatalf("carol list: %d %v", code, res)
	}
	h := bob.sign("GET", "/v1/inbox", nil, now)
	if code, res := do(t, "GET", ts.URL+"/v1/inbox", nil, h); code != 200 || len(res["messages"].([]any)) != 2 {
		t.Fatalf("bob list: %d %v", code, res)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/inbox", nil, h); code != 401 {
		t.Fatalf("replay accepted: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/inbox", nil, bob.sign("GET", "/v1/inbox", nil, now.Add(-10*time.Minute))); code != 401 {
		t.Fatalf("stale ts accepted: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/inbox/"+msgID, nil, bob.sign("GET", "/v1/inbox", nil, now)); code != 401 {
		t.Fatalf("signature for other path accepted: %d", code)
	}
	uri := "/v1/inbox/" + msgID
	if code, _ := do(t, "GET", ts.URL+uri, nil, carol.sign("GET", uri, nil, now)); code != 404 {
		t.Fatalf("carol read bob's message: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+uri, nil, bob.sign("GET", uri, nil, now)); code != 200 {
		t.Fatalf("bob read: %d", code)
	}
	if code, _ := do(t, "DELETE", ts.URL+uri, nil, bob.sign("DELETE", uri, nil, now)); code != 204 {
		t.Fatalf("bob delete: %d", code)
	}
	if code, _ := do(t, "DELETE", ts.URL+"/v1/inbox/"+retractID, nil, map[string]string{"X-Delete-Token": retractTok}); code != 204 {
		t.Fatalf("sender retract: %d", code)
	}
}

func TestInboxFull(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxInbox = 1
	ts := newTestServer(t, cfg)
	bob := newAgent(t)
	bob.register(t, ts.URL)
	do(t, "POST", ts.URL+"/v1/agents/"+bob.id+"/inbox", map[string]any{"ciphertext": ageCT(t)}, nil)
	if code, _ := do(t, "POST", ts.URL+"/v1/agents/"+bob.id+"/inbox", map[string]any{"ciphertext": ageCT(t)}, nil); code != 429 {
		t.Fatalf("want 429, got %d", code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	ts := newTestServer(t, DefaultConfig())
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers: %v", resp.Header)
	}
	if resp.Header.Get(VersionHeader) != version.Version {
		t.Fatalf("%s = %q, want %q", VersionHeader, resp.Header.Get(VersionHeader), version.Version)
	}
}

func TestDeleteAgent(t *testing.T) {
	ts := newTestServer(t, DefaultConfig())
	bob, carol := newAgent(t), newAgent(t)
	bob.register(t, ts.URL)
	carol.register(t, ts.URL)
	do(t, "POST", ts.URL+"/v1/agents/"+bob.id+"/inbox", map[string]any{"ciphertext": ageCT(t)}, nil)
	uri := "/v1/agents/" + bob.id
	now := time.Now()

	if code, _ := do(t, "DELETE", ts.URL+uri, nil, nil); code != 401 {
		t.Fatalf("unsigned delete: %d", code)
	}
	if code, _ := do(t, "DELETE", ts.URL+uri, nil, carol.sign("DELETE", uri, nil, now)); code != 403 {
		t.Fatalf("carol deleted bob: %d", code)
	}
	if code, _ := do(t, "DELETE", ts.URL+"/v1/agents/"+carol.id, nil, carol.sign("DELETE", uri, nil, now)); code != 401 {
		t.Fatalf("signature for another path accepted: %d", code)
	}
	code, res := do(t, "DELETE", ts.URL+uri, nil, bob.sign("DELETE", uri, nil, now))
	if code != 200 || res["messages_deleted"] != 1.0 {
		t.Fatalf("bob delete: %d %v", code, res)
	}
	if code, _ := do(t, "GET", ts.URL+uri, nil, nil); code != 404 {
		t.Fatalf("bob still listed: %d", code)
	}
	if code, _ := do(t, "POST", ts.URL+uri+"/inbox", map[string]any{"ciphertext": ageCT(t)}, nil); code != 404 {
		t.Fatalf("send to deleted agent: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/inbox", nil, bob.sign("GET", "/v1/inbox", nil, now)); code != 401 {
		t.Fatalf("deleted agent still authenticates: %d", code)
	}
	if code := bob.register(t, ts.URL); code != 201 {
		t.Fatalf("re-register: %d", code)
	}
}

func TestIdleAgentPurge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st, err := store.Open(context.Background(), "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.AgentMaxIdle = 90 * 24 * time.Hour
	srv := New(st, cfg, slog.New(slog.DiscardHandler))
	clock := time.Now()
	srv.now = func() time.Time { return clock }
	ts := httptest.NewServer(srv.Router())
	defer ts.Close()

	idle, active := newAgent(t), newAgent(t)
	// Registration happens with the server's clock: 100 days ago.
	clock = time.Now().Add(-100 * 24 * time.Hour)
	for _, a := range []agent{idle, active} {
		body, _ := json.Marshal(map[string]any{"sign_pub": []byte(a.sk.Public().(ed25519.PublicKey)), "age_recipient": a.age.Recipient().String()})
		if code, _ := do(t, "POST", ts.URL+"/v1/agents", body, a.sign("POST", "/v1/agents", body, clock)); code != 201 {
			t.Fatalf("register: %d", code)
		}
	}
	clock = time.Now()
	// active signs a request today; idle does nothing. Receiving a message
	// doesn't count as a use.
	if code, _ := do(t, "GET", ts.URL+"/v1/inbox", nil, active.sign("GET", "/v1/inbox", nil, clock)); code != 200 {
		t.Fatalf("active list: %d", code)
	}
	do(t, "POST", ts.URL+"/v1/agents/"+idle.id+"/inbox", map[string]any{"ciphertext": ageCT(t)}, nil)

	srv.purge(context.Background())
	if code, _ := do(t, "GET", ts.URL+"/v1/agents/"+idle.id, nil, nil); code != 404 {
		t.Fatalf("idle agent not purged: %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/agents/"+active.id, nil, nil); code != 200 {
		t.Fatalf("active agent purged: %d", code)
	}
	if v := testutil.ToFloat64(srv.m.AgentsPurged); v != 1 {
		t.Fatalf("agents purged metric: %v", v)
	}

	cfg.AgentMaxIdle = 0
	srv.cfg = cfg
	clock = time.Now().Add(1000 * 24 * time.Hour)
	srv.purge(context.Background())
	if code, _ := do(t, "GET", ts.URL+"/v1/agents/"+active.id, nil, nil); code != 200 {
		t.Fatalf("purged with AgentMaxIdle=0: %d", code)
	}
}

// IDs and tokens are typed on the command line: a leading '-' would be read as a flag.
func TestRandTokenNeverStartsWithDash(t *testing.T) {
	for range 10000 {
		if tok := randToken(); tok[0] == '-' || len(tok) != 22 {
			t.Fatalf("bad token %q", tok)
		}
	}
}
