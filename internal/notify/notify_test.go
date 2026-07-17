package notify

import "testing"

// The AppleScript is built with %q quoting, which must neutralise characters
// that could break out of the string literal.
func TestNotificationScript(t *testing.T) {
	cases := []struct {
		name, title, body, want string
	}{
		{
			name:  "plain",
			title: "gh-radar", body: "o/r#1: copilot review arrived",
			want: `display notification "o/r#1: copilot review arrived" with title "gh-radar"`,
		},
		{
			name:  "double quotes escaped",
			title: `say "hi"`, body: "x",
			want: `display notification "x" with title "say \"hi\""`,
		},
		{
			name:  "backslashes escaped",
			title: `a\b`, body: `c\d`,
			want: `display notification "c\\d" with title "a\\b"`,
		},
		{
			name:  "newline can't break the literal",
			title: "a\nb", body: "x",
			want: `display notification "x" with title "a\nb"`,
		},
		{
			name:  "unicode passes through",
			title: "レビュー ✓", body: "done",
			want: `display notification "done" with title "レビュー ✓"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := notificationScript(tc.title, tc.body); got != tc.want {
				t.Errorf("notificationScript(%q, %q) =\n  %q\nwant\n  %q", tc.title, tc.body, got, tc.want)
			}
		})
	}
}
