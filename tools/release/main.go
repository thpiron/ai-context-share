// Command release assembles a GitHub release's assets from cross-compiled
// binaries:
//
//	acs-<os>-<arch>[.exe], acs-server-<os>-<arch>[.exe]   (copied from -bin)
//	install.sh, install.ps1     download from this release and verify SHA256SUMS
//	ai-context-share.mcpb       Claude Desktop extension, asks for the server URL
//	SKILL.md, ai-context-share.zip   Claude Code skill
//	SHA256SUMS                  checksums of all of the above
//
// Usage: go run ./tools/release -version v1.2.3 -bin dist/release-bin -out dist/release
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/thpiron/ai-context-share/internal/installer"
	"github.com/thpiron/ai-context-share/internal/mcpb"
	"github.com/thpiron/ai-context-share/internal/version"
	"github.com/thpiron/ai-context-share/skill"
)

var binaryName = regexp.MustCompile(`^acs(-server)?-(linux|darwin|windows)-(amd64|arm64)(\.exe)?$`)

func main() {
	tag := flag.String("version", "", "release tag, e.g. v1.2.3 (required)")
	binDir := flag.String("bin", "dist/release-bin", "directory of cross-compiled acs and acs-server binaries")
	outDir := flag.String("out", "dist/release", "output directory (replaced)")
	flag.Parse()
	if err := run(*tag, *binDir, *outDir); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func run(tag, binDir, outDir string) error {
	if installer.ReleaseTag(tag) == "" {
		return fmt.Errorf("-version %q is not a release tag like v1.2.3 or v1.2.3-rc.1", tag)
	}
	version.Version = tag // the extension manifest carries it
	if err := os.RemoveAll(outDir); err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	entries, err := os.ReadDir(binDir)
	if err != nil {
		return err
	}
	n := 0
	for _, e := range entries {
		if !e.Type().IsRegular() || !binaryName.MatchString(e.Name()) {
			continue
		}
		if err := copyFile(filepath.Join(binDir, e.Name()), filepath.Join(outDir, e.Name())); err != nil {
			return err
		}
		n++
	}
	if n == 0 {
		return fmt.Errorf("no binaries in %s", binDir)
	}

	base := installer.AssetBase(tag)
	params := installer.Params{
		Base:   base,
		PS1:    base + "/install.ps1",
		Source: "release " + tag + " of https://github.com/" + installer.Repo,
	}
	for _, name := range []string{"install.sh", "install.ps1"} {
		b, err := installer.Render(name, params)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(outDir, name), b, 0o644); err != nil {
			return err
		}
	}

	var ext bytes.Buffer
	if err := mcpb.Build(context.Background(), &ext, "", binDir); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, mcpb.FileName), ext.Bytes(), 0o644); err != nil {
		return err
	}

	if err := os.WriteFile(filepath.Join(outDir, "SKILL.md"), skill.SKILL, 0o644); err != nil {
		return err
	}
	z, err := skill.Zip(time.Now())
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, skill.ZipName), z, 0o644); err != nil {
		return err
	}
	return writeSums(outDir)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// writeSums writes SHA256SUMS in the sha256sum format ("<hex>  <name>"),
// sorted by file name.
func writeSums(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var lines []string
	for _, e := range entries {
		if e.Name() == "SHA256SUMS" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		lines = append(lines, hex.EncodeToString(sum[:])+"  "+e.Name())
	}
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}
