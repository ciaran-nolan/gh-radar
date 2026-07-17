package ghapi

import "testing"

func TestSanitizeField(t *testing.T) {
	esc := string(rune(0x1b))   // ESC — ANSI / OSC introducer
	bel := string(rune(0x07))   // BEL — OSC terminator
	c1 := string(rune(0x85))    // NEL — a C1 control
	cr := string(rune(0x0d))    // carriage return
	lf := string(rune(0x0a))    // line feed
	tab := string(rune(0x09))   // tab
	vt := string(rune(0x0b))    // vertical tab
	ff := string(rune(0x0c))    // form feed
	del := string(rune(0x7f))   // DEL — the boundary of the drop range
	rlo := string(rune(0x202e)) // right-to-left override
	lri := string(rune(0x2066)) // left-to-right isolate
	rlm := string(rune(0x200f)) // right-to-left mark
	zwj := string(rune(0x200d)) // zero-width joiner — legit emoji glue

	cases := []struct{ name, in, want string }{
		{"plain text untouched", "Add DTC decoder (BE-70)", "Add DTC decoder (BE-70)"},
		{"unicode kept", "café ⚙ ✓ 日本語", "café ⚙ ✓ 日本語"},
		{"ESC dropped", "safe" + esc + "evil", "safeevil"},
		{"OSC 52 clipboard neutralized", "t" + esc + "]52;c;ZXZpbA==" + bel, "t]52;c;ZXZpbA=="},
		{"whitespace controls become spaces", "a" + cr + "b" + lf + "c" + tab + "d" + vt + "e" + ff + "f", "a b c d e f"},
		{"C1 control dropped", "x" + c1 + "y", "xy"},
		{"DEL dropped", "a" + del + "b", "ab"},
		{"bidi override dropped", "safe" + rlo + "evil", "safeevil"},
		{"bidi isolate dropped", "a" + lri + "b", "ab"},
		{"directional mark dropped", "a" + rlm + "b", "ab"},
		{"ZWJ kept for emoji", "👩" + zwj + "💻", "👩" + zwj + "💻"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeField(tc.in); got != tc.want {
				t.Errorf("sanitizeField(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
