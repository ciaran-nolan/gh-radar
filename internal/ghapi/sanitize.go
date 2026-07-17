package ghapi

import "strings"

// sanitizeField makes a GitHub-supplied string safe to render in a terminal.
// PR titles and the like are attacker-controllable (anyone can open a PR), so
// we strip C0/C1 control bytes — including ESC, which otherwise enables ANSI
// escape and OSC 52 clipboard injection — cursor-moving whitespace (CR, LF,
// tab, vertical tab, form feed) that could overwrite or spoof board rows,
// and bidi control characters that could visually reorder neighbouring
// columns (Trojan-Source style). ZWJ and friends are deliberately kept:
// dropping all of category Cf would break emoji sequences. We own this at
// ingestion rather than relying on any dependency's sanitizer.
func sanitizeField(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t', r == '\n', r == '\v', r == '\f', r == '\r':
			return ' '
		case r < 0x20, r >= 0x7f && r <= 0x9f:
			return -1 // C0/C1 controls: drop
		case r >= 0x202a && r <= 0x202e, // bidi embeddings/overrides
			r >= 0x2066 && r <= 0x2069, // bidi isolates
			r == 0x200e, r == 0x200f:   // directional marks
			return -1 // bidi controls: drop
		}
		return r
	}, s)
}
