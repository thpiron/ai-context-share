package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelease(t *testing.T) {
	bin, out := t.TempDir(), filepath.Join(t.TempDir(), "release")
	for _, f := range []string{"acs-linux-amd64", "acs-darwin-arm64", "acs-windows-amd64.exe", "acs-server-linux-amd64", "notes.txt"} {
		os.WriteFile(filepath.Join(bin, f), []byte("bin "+f), 0o755)
	}
	if err := run("dev", bin, out); err == nil {
		t.Fatal("non-release version accepted")
	}
	if err := run("v1.2.3", bin, out); err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(sums)), "\n") {
		sum, name, _ := strings.Cut(line, "  ")
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(b)
		if hex.EncodeToString(h[:]) != sum {
			t.Errorf("%s: wrong checksum", name)
		}
		listed[name] = true
	}
	for _, want := range []string{"acs-linux-amd64", "acs-windows-amd64.exe", "acs-server-linux-amd64", "install.sh", "install.ps1", "ai-context-share.mcpb", "SKILL.md", "ai-context-share.zip"} {
		if !listed[want] {
			t.Errorf("SHA256SUMS misses %s", want)
		}
	}
	if listed["notes.txt"] {
		t.Error("unrelated file published")
	}
	sh, _ := os.ReadFile(filepath.Join(out, "install.sh"))
	if !bytes.Contains(sh, []byte("releases/download/v1.2.3}")) || !bytes.Contains(sh, []byte(`SERVER="${ACS_SERVER:-}"`)) {
		t.Errorf("install.sh not pinned to the release:\n%s", sh)
	}
	ext, _ := os.ReadFile(filepath.Join(out, "ai-context-share.mcpb"))
	zr, err := zip.NewReader(bytes.NewReader(ext), int64(len(ext)))
	if err != nil {
		t.Fatal(err)
	}
	f, _ := zr.Open("manifest.json")
	var m bytes.Buffer
	m.ReadFrom(f)
	if !strings.Contains(m.String(), `"version": "1.2.3"`) || strings.Contains(m.String(), `"default"`) {
		t.Errorf("extension manifest: %s", m.String())
	}
}
