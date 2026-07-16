package ghapi

import "strings"

// sanitizeField makes a GitHub-supplied string safe to render in a terminal.
// PR titles and the like are attacker-controllable (anyone can open a PR), so
// we strip C0/C1 control bytes — including ESC, which otherwise enables ANSI
// escape and OSC 52 clipboard injection — and cursor-moving whitespace (CR,
// LF, tab, vertical tab) that could overwrite or spoof board rows. We own
// this at ingestion rather than relying on any dependency's sanitizer.
func sanitizeField(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t', r == '\n', r == '\v', r == '\f', r == '\r':
			return ' '
		case r < 0x20, r >= 0x7f && r <= 0x9f:
			return -1 // drop
		}
		return r
	}, s)
}
