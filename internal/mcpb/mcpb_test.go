package mcpb

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/thpiron/ai-context-share/internal/mcpserver"
)

// fakeDist writes stand-in binaries: shell scripts that echo their name.
func fakeDist(t *testing.T, names ...string) string {
	dir := t.TempDir()
	for _, n := range names {
		os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\necho \""+n+" $*\"\n"), 0o644) // deliberately not executable
	}
	return dir
}

func build(t *testing.T, dist string) (*zip.Reader, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if err := Build(context.Background(), &buf, "https://acs.example.com", dist); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	f, err := zr.Open("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.NewDecoder(f).Decode(&m); err != nil {
		t.Fatal(err)
	}
	return zr, m
}

func TestManifest(t *testing.T) {
	_, m := build(t, fakeDist(t, bundled...))
	for _, k := range []string{"manifest_version", "name", "version", "description", "author", "server"} {
		if m[k] == nil {
			t.Errorf("missing required field %s", k)
		}
	}
	srv := m["server"].(map[string]any)
	cfg := srv["mcp_config"].(map[string]any)
	if srv["type"] != "binary" || cfg["env"].(map[string]any)["ACS_SERVER"] != "${user_config.server_url}" {
		t.Fatalf("server: %v", srv)
	}
	win := cfg["platform_overrides"].(map[string]any)["win32"].(map[string]any)
	if win["command"] != "${__dirname}/server/acs-windows-amd64.exe" {
		t.Fatalf("win32 override: %v", win)
	}
	uc := m["user_config"].(map[string]any)["server_url"].(map[string]any)
	if uc["default"] != "https://acs.example.com" || uc["type"] != "string" {
		t.Fatalf("user_config: %v", uc)
	}
	plat := m["compatibility"].(map[string]any)["platforms"].([]any)
	if len(plat) != 3 {
		t.Fatalf("platforms: %v", plat)
	}
	// Manifest tools must match what the MCP server really exposes.
	live, _ := mcpserver.ListTools(context.Background())
	var want, got []string
	for _, tl := range live {
		want = append(want, tl.Name)
	}
	for _, tl := range m["tools"].([]any) {
		got = append(got, tl.(map[string]any)["name"].(string))
	}
	if !slices.Equal(want, got) {
		t.Fatalf("tools %v != server tools %v", got, want)
	}
}

func TestPlatformsFollowBinaries(t *testing.T) {
	_, m := build(t, fakeDist(t, "acs-darwin-arm64"))
	plat := m["compatibility"].(map[string]any)["platforms"].([]any)
	if len(plat) != 1 || plat[0] != "darwin" {
		t.Fatalf("platforms: %v", plat)
	}
	if _, ok := m["server"].(map[string]any)["mcp_config"].(map[string]any)["platform_overrides"]; ok {
		t.Fatal("win32 override without a windows binary")
	}
	var buf bytes.Buffer
	if err := Build(context.Background(), &buf, "https://x", fakeDist(t, "README")); err == nil {
		t.Fatal("built a bundle with no binaries")
	}
}

// TestLauncher unpacks the bundle and runs launch.sh as Claude Desktop would.
func TestLauncher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("launcher is for macOS/Linux")
	}
	self := "acs-" + runtime.GOOS + "-" + runtime.GOARCH
	zr, _ := build(t, fakeDist(t, self))
	dir := t.TempDir()
	for _, f := range zr.File {
		p := filepath.Join(dir, f.Name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		os.WriteFile(p, b, 0o644) // simulate an unzip that drops exec bits
	}
	out, err := exec.Command("/bin/sh", filepath.Join(dir, "server/launch.sh"), "mcp").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != self+" mcp" {
		t.Fatalf("launcher: %v %q", err, out)
	}
}

func TestReleaseBundleHasNoDefaultServer(t *testing.T) {
	m, err := BuildManifest(context.Background(), "", []string{"acs-linux-amd64"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.UserConfig["server_url"].(map[string]any)
	if _, ok := cfg["default"]; ok || cfg["required"] != true {
		t.Fatalf("server_url: %v", cfg)
	}
}
