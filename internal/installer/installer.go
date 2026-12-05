// Package installer renders the acs install scripts and knows where release
// assets live on GitHub.
//
// By default everything a user installs (binaries, checksums, install scripts,
// the Claude skill and the Desktop extension) comes from a GitHub release, not
// from the ai-context-share server: the server is the party the encryption
// protects against, so it must not also supply the client code. A server can
// opt in to serving binaries itself (acs-server -dist-dir), for air-gapped or
// fully self-hosted setups.
package installer

import (
	"bytes"
	"embed"
	"regexp"
	"text/template"
)

// Repo is the GitHub repository that publishes releases.
const Repo = "thpiron/ai-context-share"

//go:embed templates/*.tmpl
var templates embed.FS

var tmpl = template.Must(template.ParseFS(templates, "templates/*.tmpl"))

// Params configure an install script.
type Params struct {
	// Base is the URL of the directory holding acs-<os>-<arch>[.exe],
	// SHA256SUMS and SKILL.md. ACS_DOWNLOAD_BASE overrides it at install time.
	Base string
	// PS1 is the URL of install.ps1, shown to Windows users who ran install.sh.
	PS1 string
	// Server is the default ACS_SERVER, or empty. ACS_SERVER overrides it.
	Server string
	// Source describes where the script comes from, for its header comment.
	Source string
}

// Render returns install.sh or install.ps1.
func Render(name string, p Params) ([]byte, error) {
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, name+".tmpl", p); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var (
	releaseTag = regexp.MustCompile(`^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.]+)?$`)
	pseudo     = regexp.MustCompile(`\d{14}-[0-9a-f]{12}$`) // go pseudo-version: not a release
)

// ReleaseTag returns v if it names a published release (v1.2.3, v1.2.3-rc.1),
// and "" for development builds ("dev", commit hashes, pseudo-versions).
func ReleaseTag(v string) string {
	if releaseTag.MatchString(v) && !pseudo.MatchString(v) {
		return v
	}
	return ""
}

// AssetBase is the download URL of tag's release assets; the latest release
// if tag is empty.
func AssetBase(tag string) string {
	if tag == "" {
		return "https://github.com/" + Repo + "/releases/latest/download"
	}
	return "https://github.com/" + Repo + "/releases/download/" + tag
}

// ReleasePage is the web page of tag's release; the latest release if empty.
func ReleasePage(tag string) string {
	if tag == "" {
		return "https://github.com/" + Repo + "/releases/latest"
	}
	return "https://github.com/" + Repo + "/releases/tag/" + tag
}
