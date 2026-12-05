package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/thpiron/ai-context-share/internal/version"
)

func TestVersionWarning(t *testing.T) {
	if got := VersionWarning("v0.1.0", "v0.2.0"); !strings.Contains(got, "Update acs") || !strings.Contains(got, "/releases/tag/v0.2.0") {
		t.Errorf("client older: %q", got)
	}
	if got := VersionWarning("v0.2.0", "v0.1.4"); !strings.Contains(got, "operator") || !strings.Contains(got, "install acs v0.1.4") {
		t.Errorf("server older: %q", got)
	}
	for _, pair := range [][2]string{{"v0.1.0", "v0.1.5"}, {"dev", "v0.2.0"}, {"v0.1.0", ""}} {
		if got := VersionWarning(pair[0], pair[1]); got != "" {
			t.Errorf("VersionWarning(%q, %q) = %q, want none", pair[0], pair[1], got)
		}
	}
}

// The client warns once per process about an incompatible server, whatever
// request it makes, and reads the version from the response header.
func TestWarnsOnceAboutIncompatibleServer(t *testing.T) {
	defer func(v string, w func(string)) { version.Version, Warn = v, w }(version.Version, Warn)
	version.Version = "v0.1.0"
	var warnings []string
	Warn = func(msg string) { warnings = append(warnings, msg) }

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ACS-Version", "v0.3.0")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"version":"v0.3.0"}`))
	}))
	defer ts.Close()

	c := New(ts.URL, nil)
	for range 3 {
		got, err := c.ServerVersion(context.Background())
		if err != nil || got != "v0.3.0" {
			t.Fatalf("ServerVersion = %q, %v", got, err)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "v0.3.0") {
		t.Fatalf("warnings = %q, want one", warnings)
	}
}

func TestRetryAfterInError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer ts.Close()
	_, err := New(ts.URL, nil).GetShare(context.Background(), "x")
	if err == nil || err.Error() != "server: 429 rate limited (retry in 7s)" {
		t.Fatalf("err = %v", err)
	}
}
