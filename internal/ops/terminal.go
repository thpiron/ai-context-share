package ops

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// ForTerminal makes received text safe to print to a terminal. Text from
// another agent may hold escape sequences that move the cursor (to overwrite
// the "from:" line and fake a sender), hide text, retitle the window or set
// the clipboard. Newlines and tabs are kept; other control characters,
// Unicode direction overrides and invalid UTF-8 are shown as visible escapes
// such as \x1b or ‮.
func ForTerminal(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&sb, `\x%02x`, b[0])
		case r == '\n' || r == '\t':
			sb.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&sb, `\x%02x`, r)
		case r >= 0x80 && r <= 0x9f, isBidiControl(r):
			fmt.Fprintf(&sb, `\u%04x`, r)
		default:
			sb.Write(b[:n])
		}
		b = b[n:]
	}
	return sb.String()
}

func isBidiControl(r rune) bool {
	return r == 0x200e || r == 0x200f || r == 0x061c || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}
