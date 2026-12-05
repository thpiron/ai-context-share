// Package version holds the release version shared by the CLI, the server,
// the MCP server and the Desktop Extension manifest.
package version

import (
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
)

// Version is set at build time:
//
//	go build -ldflags "-X github.com/thpiron/ai-context-share/internal/version.Version=v1.2.3"
//
// Without it, a binary built by `go install ...@v1.2.3` reports its module
// version, and anything else reports "dev".
var Version = "dev"

func init() {
	if Version != "dev" {
		return
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		Version = bi.Main.Version
	}
}

var semver = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// Semver returns Version without a leading "v" if it is valid semver, and
// "0.0.0-dev" otherwise. The Desktop Extension manifest requires semver.
func Semver() string {
	v := strings.TrimPrefix(Version, "v")
	if semver.MatchString(v) {
		return v
	}
	return "0.0.0-dev"
}

var release = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.]+)?$`)

// Go pseudo-versions (v0.0.0-20261205120000-a073b08abcde) name commits, not releases.
var pseudo = regexp.MustCompile(`\d{14}-[0-9a-f]{12}$`)

// parseRelease returns major, minor and patch of a release version, and false
// for dev builds, commits and anything else that isn't a release.
func parseRelease(v string) (n [3]int, ok bool) {
	m := release.FindStringSubmatch(v)
	if m == nil || pseudo.MatchString(v) {
		return n, false
	}
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return n, true
}

// Compat is the outcome of comparing a client's version with a server's.
type Compat int

const (
	// Unknown: one side is not a release (a dev build, a commit, or a server
	// that doesn't report its version), so nothing can be said.
	Unknown Compat = iota
	// Compatible: same major version, or before 1.0, same minor version.
	Compatible
	// ClientOlder: incompatible, and the client is the older one.
	ClientOlder
	// ServerOlder: incompatible, and the server is the older one.
	ServerOlder
)

// Check compares a client version with a server version. The protocol may
// change in any minor release before 1.0, and in any major release after it;
// patch releases never change it.
func Check(client, server string) Compat {
	c, ok1 := parseRelease(client)
	s, ok2 := parseRelease(server)
	if !ok1 || !ok2 {
		return Unknown
	}
	n := 1 // compare the major version
	if c[0] == 0 || s[0] == 0 {
		n = 2 // and before 1.0, the minor version too
	}
	for i := range n {
		switch {
		case c[i] < s[i]:
			return ClientOlder
		case c[i] > s[i]:
			return ServerOlder
		}
	}
	return Compatible
}
