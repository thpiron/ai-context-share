package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestParseRate(t *testing.T) {
	for in, want := range map[string]Rate{"60/m": {60, time.Minute}, "10/s": {10, time.Second}, "1000/h": {1000, time.Hour}, "0": {}} {
		got, err := ParseRate(in)
		if err != nil || got != want {
			t.Errorf("ParseRate(%q) = %v, %v", in, got, err)
		}
		if in != "0" && got.String() != in {
			t.Errorf("String() = %q, want %q", got.String(), in)
		}
	}
	for _, bad := range []string{"60", "60/d", "x/m", "-1/m"} {
		if _, err := ParseRate(bad); err == nil {
			t.Errorf("ParseRate(%q) accepted", bad)
		}
	}
}

func TestParseTrustedProxies(t *testing.T) {
	if p, _ := ParseTrustedProxies("none"); p != nil {
		t.Errorf("none = %v", p)
	}
	if p, err := ParseTrustedProxies("10.0.0.1, 192.168.0.0/16,::1"); err != nil || len(p) != 3 {
		t.Errorf("list = %v, %v", p, err)
	}
	if _, err := ParseTrustedProxies("10.0.0.0/33"); err == nil {
		t.Error("bad CIDR accepted")
	}
}

// post creates a share as the given X-Forwarded-For client.
func post(t *testing.T, url, xff string) (int, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/v1/shares", jsonBody(map[string]any{"ciphertext": ageCT(t)}))
	req.Header.Set("Content-Type", "application/json")
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header
}

func TestRateLimit(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RateWrite = Rate{6, time.Hour} // burst 2
	ts := newTestServer(t, cfg)

	// The test client connects from 127.0.0.1, a trusted proxy by default, so
	// X-Forwarded-For names the client.
	for i := range 2 {
		if code, _ := post(t, ts.URL, "203.0.113.7"); code != http.StatusCreated {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	code, h := post(t, ts.URL, "203.0.113.7")
	if code != http.StatusTooManyRequests || h.Get("Retry-After") == "" {
		t.Fatalf("over the burst: %d, Retry-After %q", code, h.Get("Retry-After"))
	}
	if code, _ := post(t, ts.URL, "203.0.113.8"); code != http.StatusCreated {
		t.Fatalf("another client was limited: %d", code)
	}
	// One IPv6 /64 is one client.
	post(t, ts.URL, "2001:db8::1")
	post(t, ts.URL, "2001:db8::2")
	if code, _ := post(t, ts.URL, "2001:db8::3"); code != http.StatusTooManyRequests {
		t.Fatalf("same /64 not limited together: %d", code)
	}
	// Reads have their own, separate limit.
	if code, _ := do(t, "GET", ts.URL+"/v1/shares/nope", nil, map[string]string{"X-Forwarded-For": "203.0.113.7"}); code != http.StatusNotFound {
		t.Fatalf("read limited by the write limit: %d", code)
	}
	// Pages and health checks are never limited.
	if code, _ := do(t, "GET", ts.URL+"/healthz", nil, nil); code != http.StatusOK {
		t.Fatalf("healthz: %d", code)
	}
}

func TestRateLimitUntrustedProxy(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RateWrite = Rate{3, time.Hour} // burst 1
	cfg.TrustedProxies = nil
	ts := newTestServer(t, cfg)
	// Without a trusted proxy, a forged X-Forwarded-For doesn't escape the limit.
	post(t, ts.URL, "203.0.113.1")
	if code, _ := post(t, ts.URL, "203.0.113.2"); code != http.StatusTooManyRequests {
		t.Fatalf("X-Forwarded-For from an untrusted peer was believed: %d", code)
	}
}

func TestRateLimitDisabled(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RateWrite = Rate{}
	ts := newTestServer(t, cfg)
	for i := range 30 {
		if code, _ := post(t, ts.URL, ""); code != http.StatusCreated {
			t.Fatalf("request %d: %d", i, code)
		}
	}
}

func TestLimiterSweep(t *testing.T) {
	l := newLimiter(Rate{60, time.Minute})
	now := time.Now()
	l.allow("a", now)
	l.allow("b", now.Add(9*time.Minute))
	l.sweep(now.Add(limiterIdle + time.Second))
	if l.len() != 1 {
		t.Fatalf("after sweep: %d clients, want 1", l.len())
	}
}

func TestInboxRejectsBurn(t *testing.T) {
	ts := newTestServer(t, DefaultConfig())
	bob := newAgent(t)
	bob.register(t, ts.URL)
	code, _ := do(t, "POST", ts.URL+"/v1/agents/"+bob.id+"/inbox", map[string]any{"ciphertext": ageCT(t), "burn_after_read": true}, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("burn message: %d", code)
	}
}

func jsonBody(v any) *bytes.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}
