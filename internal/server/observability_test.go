package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/thpiron/ai-context-share/internal/metrics"
	"github.com/thpiron/ai-context-share/internal/store"
)

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func newObservedServer(t *testing.T) (*httptest.Server, *Server, *metrics.Metrics, *syncBuffer) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.Open(context.Background(), "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	logs := &syncBuffer{}
	m := metrics.New("test")
	m.WatchStore(st, time.Second)
	srv := New(st, DefaultConfig(), slog.New(slog.NewJSONHandler(logs, nil)), WithMetrics(m))
	ts := httptest.NewServer(srv.Router(func(r *gin.Engine) {
		r.GET("/boom", func(*gin.Context) { panic("kaboom") })
	}))
	t.Cleanup(ts.Close)
	return ts, srv, m, logs
}

func TestMetrics(t *testing.T) {
	ts, srv, m, _ := newObservedServer(t)

	// Shares: one burn share created and read, one kept and deleted, rejects.
	_, res := do(t, "POST", ts.URL+"/v1/shares", map[string]any{"ciphertext": ageCT(t), "burn_after_read": true}, nil)
	do(t, "GET", ts.URL+"/v1/shares/"+res["id"].(string), nil, nil)
	do(t, "GET", ts.URL+"/v1/shares/"+res["id"].(string), nil, nil) // 404: burned
	_, res = do(t, "POST", ts.URL+"/v1/shares", map[string]any{"ciphertext": ageCT(t), "ttl_seconds": 3600}, nil)
	do(t, "DELETE", ts.URL+"/v1/shares/"+res["id"].(string), nil, map[string]string{"X-Delete-Token": "wrong"})
	do(t, "DELETE", ts.URL+"/v1/shares/"+res["id"].(string), nil, map[string]string{"X-Delete-Token": res["delete_token"].(string)})
	do(t, "POST", ts.URL+"/v1/shares", map[string]any{"ciphertext": []byte("plaintext!")}, nil)
	do(t, "POST", ts.URL+"/v1/shares", map[string]any{"ciphertext": ageCT(t), "ttl_seconds": 1}, nil)

	// Inbox: register, message, list, read, plus auth failures.
	bob := newAgent(t)
	bob.register(t, ts.URL)
	_, res = do(t, "POST", ts.URL+"/v1/agents/"+bob.id+"/inbox", map[string]any{"ciphertext": ageCT(t)}, nil)
	msg := res["id"].(string)
	do(t, "POST", ts.URL+"/v1/agents/nobody/inbox", map[string]any{"ciphertext": ageCT(t)}, nil)
	now := time.Now()
	h := bob.sign("GET", "/v1/inbox", nil, now)
	do(t, "GET", ts.URL+"/v1/inbox", nil, h)
	do(t, "GET", ts.URL+"/v1/inbox", nil, h) // replay
	do(t, "GET", ts.URL+"/v1/inbox", nil, nil)
	do(t, "GET", ts.URL+"/v1/inbox", nil, bob.sign("GET", "/v1/inbox", nil, now.Add(-time.Hour)))
	do(t, "GET", ts.URL+"/v1/inbox", nil, newAgent(t).sign("GET", "/v1/inbox", nil, now))
	do(t, "GET", ts.URL+"/v1/inbox/"+msg, nil, bob.sign("GET", "/v1/inbox/"+msg, nil, now))
	do(t, "GET", ts.URL+"/nope", nil, nil)
	do(t, "GET", ts.URL+"/boom", nil, nil)
	srv.purge(context.Background())

	want := map[string]float64{
		"created share burn":    testutil.ToFloat64(m.BlobsCreated.WithLabelValues("share", "true")),
		"created share keep":    testutil.ToFloat64(m.BlobsCreated.WithLabelValues("share", "false")),
		"created message":       testutil.ToFloat64(m.BlobsCreated.WithLabelValues("message", "false")),
		"read share burn":       testutil.ToFloat64(m.BlobsRead.WithLabelValues("share", "true")),
		"read message":          testutil.ToFloat64(m.BlobsRead.WithLabelValues("message", "false")),
		"deleted share token":   testutil.ToFloat64(m.BlobsDeleted.WithLabelValues("share", "token")),
		"rejected not_age":      testutil.ToFloat64(m.BlobsRejected.WithLabelValues("share", "not_age")),
		"rejected bad_ttl":      testutil.ToFloat64(m.BlobsRejected.WithLabelValues("share", "bad_ttl")),
		"rejected unknown":      testutil.ToFloat64(m.BlobsRejected.WithLabelValues("message", "unknown_recipient")),
		"auth bad token":        testutil.ToFloat64(m.AuthFailures.WithLabelValues("bad_delete_token")),
		"auth replay":           testutil.ToFloat64(m.AuthFailures.WithLabelValues("replay")),
		"auth missing":          testutil.ToFloat64(m.AuthFailures.WithLabelValues("missing")),
		"auth skew":             testutil.ToFloat64(m.AuthFailures.WithLabelValues("clock_skew")),
		"auth unknown agent":    testutil.ToFloat64(m.AuthFailures.WithLabelValues("unknown_agent")),
		"registrations":         testutil.ToFloat64(m.AgentRegistrations),
		"inbox listed":          testutil.ToFloat64(m.InboxListed),
		"panics":                testutil.ToFloat64(m.HTTPPanics),
		"purge runs":            testutil.ToFloat64(m.PurgeRuns),
		"share 404 by template": testutil.ToFloat64(m.HTTPRequests.WithLabelValues("GET", "/v1/shares/:id", "404")),
		"unmatched":             testutil.ToFloat64(m.HTTPRequests.WithLabelValues("GET", "unmatched", "404")),
		"panic 500":             testutil.ToFloat64(m.HTTPRequests.WithLabelValues("GET", "/boom", "500")),
		"in flight":             testutil.ToFloat64(m.HTTPInFlight),
	}
	expect := map[string]float64{
		"created share burn": 1, "created share keep": 1, "created message": 1,
		"read share burn": 1, "read message": 1, "deleted share token": 1,
		"rejected not_age": 1, "rejected bad_ttl": 1, "rejected unknown": 1,
		"auth bad token": 1, "auth replay": 1, "auth missing": 1, "auth skew": 1, "auth unknown agent": 1,
		"registrations": 1, "inbox listed": 1, "panics": 1, "purge runs": 1,
		"share 404 by template": 1, "unmatched": 1, "panic 500": 1, "in flight": 0,
	}
	for k, v := range expect {
		if want[k] != v {
			t.Errorf("%s = %v, want %v", k, want[k], v)
		}
	}

	// The exposition: store gauges, build info, runtime, and no ids anywhere.
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, s := range []string{
		`acs_store_up 1`, `acs_store_blobs{kind="message"} 1`, `acs_store_blobs{kind="share"} 0`, `acs_store_agents 1`,
		`acs_build_info{go_version=`, `go_goroutines`, `go_sql_max_open_connections{db_name="acs"}`, `acs_nonce_cache_entries`,
		`acs_http_request_duration_seconds_bucket{method="POST",route="/v1/shares"`,
		`acs_blob_size_bytes_count{kind="share"} 2`, `acs_blob_ttl_seconds_count{kind="message"} 1`,
	} {
		if !strings.Contains(body, s) {
			t.Errorf("metrics missing %q", s)
		}
	}
	if strings.Contains(body, bob.id) || strings.Contains(body, msg) {
		t.Error("metrics leak an id")
	}
}

func TestJSONLogs(t *testing.T) {
	ts, _, _, logs := newObservedServer(t)
	_, res := do(t, "POST", ts.URL+"/v1/shares", map[string]any{"ciphertext": ageCT(t)}, nil)
	id, tok := res["id"].(string), res["delete_token"].(string)
	req, _ := http.NewRequest("GET", ts.URL+"/v1/shares/"+id+"?q=secret", nil)
	req.Header.Set("X-Request-ID", "trace-123")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.Header.Get("X-Request-ID") != "trace-123" {
		t.Errorf("request id not echoed: %q", resp.Header.Get("X-Request-ID"))
	}
	do(t, "GET", ts.URL+"/boom", nil, map[string]string{"X-Request-ID": "bad id with spaces"})

	var lines []map[string]any
	sc := bufio.NewScanner(strings.NewReader(logs.String()))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l map[string]any
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("log line is not JSON: %s", sc.Text())
		}
		lines = append(lines, l)
	}
	var sawTrace, sawPanic bool
	for _, l := range lines {
		if l["msg"] == "request" {
			for _, k := range []string{"request_id", "method", "route", "status", "duration_ms", "bytes_in", "bytes_out"} {
				if _, ok := l[k]; !ok {
					t.Errorf("access log missing %s: %v", k, l)
				}
			}
			if l["request_id"] == "trace-123" {
				sawTrace = l["route"] == "/v1/shares/:id" && l["status"] == 200.0
			}
			if l["request_id"] == "bad id with spaces" {
				t.Error("invalid request id accepted")
			}
		}
		if l["msg"] == "panic" {
			sawPanic = l["panic"] == "kaboom" && strings.Contains(l["stack"].(string), "observability_test")
		}
	}
	if !sawTrace || !sawPanic {
		t.Errorf("trace=%v panic=%v\n%s", sawTrace, sawPanic, logs.String())
	}
	if all := logs.String(); strings.Contains(all, id) || strings.Contains(all, tok) || strings.Contains(all, "secret") {
		t.Error("logs leak an id, token or query string")
	}
}
