// Package mcpb builds a Claude Desktop Extension (.mcpb) that runs `acs mcp`
// locally. One universal bundle carries every available acs binary; on macOS
// and Linux a tiny launcher picks the right architecture, Windows uses the
// amd64 build (which Windows on ARM runs under emulation).
//
// Spec: https://github.com/modelcontextprotocol/mcpb/blob/main/MANIFEST.md
package mcpb

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thpiron/ai-context-share/internal/mcpserver"
	"github.com/thpiron/ai-context-share/internal/version"
)

const FileName = "ai-context-share.mcpb"

// Launcher selects the binary for the current OS and CPU.
const Launcher = `#!/bin/sh
# ai-context-share launcher: runs the acs binary matching this machine.
dir=$(cd "$(dirname "$0")" && pwd)
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) echo "acs: unsupported OS $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "acs: unsupported CPU $(uname -m)" >&2; exit 1 ;;
esac
bin="$dir/acs-$os-$arch"
[ -f "$bin" ] || { echo "acs: this bundle has no binary for $os/$arch" >&2; exit 1; }
[ -x "$bin" ] || chmod +x "$bin" 2>/dev/null
exec "$bin" "$@"
`

// Bundled binaries, in the order they are added to the bundle.
var bundled = []string{"acs-darwin-arm64", "acs-darwin-amd64", "acs-linux-amd64", "acs-linux-arm64", "acs-windows-amd64.exe"}

const windowsBinary = "acs-windows-amd64.exe"

type tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type Manifest struct {
	ManifestVersion string            `json:"manifest_version"`
	Name            string            `json:"name"`
	DisplayName     string            `json:"display_name"`
	Version         string            `json:"version"`
	Description     string            `json:"description"`
	LongDescription string            `json:"long_description"`
	Author          map[string]string `json:"author"`
	Server          map[string]any    `json:"server"`
	Tools           []tool            `json:"tools"`
	Keywords        []string          `json:"keywords"`
	Compatibility   map[string]any    `json:"compatibility"`
	UserConfig      map[string]any    `json:"user_config"`
}

// BuildManifest describes a bundle containing the given binary file names.
func BuildManifest(ctx context.Context, serverURL string, files []string) (*Manifest, error) {
	tools, err := mcpserver.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	m := &Manifest{
		ManifestVersion: "0.3",
		Name:            "ai-context-share",
		DisplayName:     "AI Context Share",
		Version:         version.Semver(),
		Description:     "Share prompts and context with other AI agents, end-to-end encrypted.",
		LongDescription: "Hand off prompts, plans and context to other AI agents (Claude Desktop, Claude Code, ...) through an ai-context-share server. " +
			"Everything is encrypted on this computer before upload; the server only stores ciphertext and can never read it.\n\n" +
			"- **Links**: one-off encrypted links; anyone with the full link can read.\n" +
			"- **Inbox**: signed messages to specific agents, readable only by them.\n\n" +
			"Keys are stored locally (same place as the `acs` CLI).",
		Author:   map[string]string{"name": "ai-context-share"},
		Keywords: []string{"encryption", "e2ee", "agents", "handoff", "prompts", "context"},
		UserConfig: map[string]any{
			"server_url": map[string]any{
				"type":        "string",
				"title":       "Server URL",
				"description": "The ai-context-share server to use. It only ever receives ciphertext.",
				"required":    true,
			},
		},
	}
	if serverURL != "" {
		// Bundles built by a server come prefilled with its URL; release
		// bundles ask for it at install time.
		m.UserConfig["server_url"].(map[string]any)["default"] = serverURL
		m.LongDescription += " Server: " + serverURL
	}
	for _, t := range tools {
		m.Tools = append(m.Tools, tool{Name: t.Name, Description: t.Description})
	}
	env := map[string]string{"ACS_SERVER": "${user_config.server_url}"}
	cfg := map[string]any{
		"command": "/bin/sh",
		"args":    []string{"${__dirname}/server/launch.sh", "mcp"},
		"env":     env,
	}
	var platforms []string
	if hasPrefix(files, "acs-darwin-") {
		platforms = append(platforms, "darwin")
	}
	if slices.Contains(files, windowsBinary) {
		platforms = append(platforms, "win32")
		cfg["platform_overrides"] = map[string]any{
			"win32": map[string]any{"command": "${__dirname}/server/" + windowsBinary, "args": []string{"mcp"}, "env": env},
		}
	}
	if hasPrefix(files, "acs-linux-") {
		platforms = append(platforms, "linux")
	}
	if len(platforms) == 0 {
		return nil, errors.New("mcpb: no bundleable binaries")
	}
	m.Server = map[string]any{"type": "binary", "entry_point": "server/launch.sh", "mcp_config": cfg}
	m.Compatibility = map[string]any{"claude_desktop": ">=0.10.0", "platforms": platforms}
	return m, nil
}

// Build writes a .mcpb zip to w with the binaries found in distDir.
func Build(ctx context.Context, w io.Writer, serverURL, distDir string) error {
	var files []string
	for _, f := range bundled {
		if st, err := os.Stat(filepath.Join(distDir, f)); err == nil && st.Mode().IsRegular() {
			files = append(files, f)
		}
	}
	m, err := BuildManifest(ctx, serverURL, files)
	if err != nil {
		return err
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	zw := zip.NewWriter(w)
	now := time.Now()
	add := func(name string, mode os.FileMode, r io.Reader) error {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now}
		h.SetMode(mode)
		fw, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = io.Copy(fw, r)
		return err
	}
	if err := add("manifest.json", 0o644, bytes.NewReader(manifest)); err != nil {
		return err
	}
	if err := add("server/launch.sh", 0o755, bytes.NewReader([]byte(Launcher))); err != nil {
		return err
	}
	for _, f := range files {
		fh, err := os.Open(filepath.Join(distDir, f))
		if err != nil {
			return err
		}
		err = add("server/"+f, 0o755, fh)
		fh.Close()
		if err != nil {
			return err
		}
	}
	return zw.Close()
}

func hasPrefix(files []string, p string) bool {
	return slices.ContainsFunc(files, func(f string) bool { return strings.HasPrefix(f, p) })
}
