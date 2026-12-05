// Package skill embeds the canonical Claude Code skill, for release assets and
// for servers that serve downloads themselves.
package skill

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"time"
)

// Name is the skill's directory name.
const Name = "ai-context-share"

// ZipName is the file name of the zipped skill.
const ZipName = Name + ".zip"

//go:embed ai-context-share/SKILL.md
var SKILL []byte

// Zip returns the skill as a zip holding ai-context-share/SKILL.md, the layout
// that ~/.claude/skills/ and claude.ai uploads expect.
func Zip(modified time.Time) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: Name + "/SKILL.md", Method: zip.Deflate, Modified: modified})
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(SKILL); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
