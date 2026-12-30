package pending

import "testing"

func TestDisplayText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain unchanged", in: "hello world", want: "hello world"},
		{name: "esc clear line", in: "\x1b[2Khidden", want: `\x1b[2Khidden`},
		{name: "osc 8 link bel", in: "\x1b]8;;https://evil.example\x07click\x1b]8;;\x07", want: `\x1b]8;;https://evil.example\x07click\x1b]8;;\x07`},
		{name: "osc 8 link st", in: "\x1b]8;;https://evil.example\x1b\\click\x1b]8;;\x1b\\", want: `\x1b]8;;https://evil.example\x1b\click\x1b]8;;\x1b\`},
		{name: "standalone cr", in: "fake\rreal", want: `fake\rreal`},
		{name: "trailing cr", in: "line\r", want: `line\r`},
		{name: "crlf dropped", in: "a\r\nb\r\nc", want: "a\nb\nc"},
		{name: "cr before crlf", in: "a\r\r\nb", want: "a\\r\nb"},
		{name: "bel", in: "ping\x07!", want: `ping\x07!`},
		{name: "del", in: "a\x7fb", want: `a\x7fb`},
		{name: "c1 csi u009b", in: "\u009b31mred", want: `\u009b31mred`},
		{name: "rlo u202e", in: "safe\u202eexe.txt", want: `safe\u202eexe.txt`},
		{name: "lro u202d", in: "a\u202db", want: `a\u202db`},
		{name: "invalid utf8 byte", in: "a\xffb", want: `a\xffb`},
		{name: "valid replacement rune unchanged", in: "a\ufffdb", want: "a\ufffdb"},
		{name: "arabic unchanged", in: "مرحبا بالعالم", want: "مرحبا بالعالم"},
		{name: "emoji zwj lrm rlm unchanged", in: "👨‍💻\u200e\u200f", want: "👨‍💻\u200e\u200f"},
		{name: "bidi isolates and embeddings", in: "\u2067a\u2069\u202bb\u202c", want: `\u2067a\u2069\u202bb\u202c`},
		{name: "tab and newline unchanged", in: "col1\tcol2\nline2", want: "col1\tcol2\nline2"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DisplayText(tc.in); got != tc.want {
				t.Fatalf("DisplayText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
