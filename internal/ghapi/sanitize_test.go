package ghapi

import "testing"

func TestSanitizeField(t *testing.T) {
	esc := string(rune(0x1b))  // ESC — ANSI / OSC introducer
	bel := string(rune(0x07))  // BEL — OSC terminator
	c1 := string(rune(0x85))   // NEL — a C1 control
	cr := string(rune(0x0d))   // carriage return
	lf := string(rune(0x0a))   // line feed
	tab := string(rune(0x09))  // tab
	vt := string(rune(0x0b))   // vertical tab

	cases := []struct{ name, in, want string }{
		{"plain text untouched", "Add DTC decoder (BE-70)", "Add DTC decoder (BE-70)"},
		{"unicode kept", "café ⚙ ✓ 日本語", "café ⚙ ✓ 日本語"},
		{"ESC dropped", "safe" + esc + "evil", "safeevil"},
		{"OSC 52 clipboard neutralized", "t" + esc + "]52;c;ZXZpbA==" + bel, "t]52;c;ZXZpbA=="},
		{"whitespace controls become spaces", "a" + cr + "b" + lf + "c" + tab + "d" + vt + "e", "a b c d e"},
		{"C1 control dropped", "x" + c1 + "y", "xy"},
	}
	for _, tc := range cases {
		if got := sanitizeField(tc.in); got != tc.want {
			t.Errorf("%s: sanitizeField(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}
