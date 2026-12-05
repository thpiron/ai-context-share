// Package skill embeds the canonical Claude Code skill so the server can
// offer it for download.
package skill

import _ "embed"

// Name is the skill's directory name.
const Name = "ai-context-share"

//go:embed ai-context-share/SKILL.md
var SKILL []byte
