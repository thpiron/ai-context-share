// Package version holds the release version shared by the CLI, the server,
// the MCP server and the Desktop Extension manifest.
package version

import (
	"regexp"
	"runtime/debug"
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
