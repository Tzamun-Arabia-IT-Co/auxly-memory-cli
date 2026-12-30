package pending

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// DisplayText returns s with terminal control characters and bidi controls
// rendered as visible escapes so untrusted agent text cannot hide or rewrite
// lines during review. Text without such characters is returned unchanged.
//
// Escaped: C0 (U+0000–U+001F) except \n and \t, DEL (U+007F), C1
// (U+0080–U+009F), bidirectional embeddings, overrides and isolates
// (U+202A–U+202E, U+2066–U+2069), and invalid UTF-8 bytes. A trailing \r before \n (Windows line endings) is dropped.
func DisplayText(s string) string {
	var b strings.Builder
	wrote := false

	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if !wrote {
				b.Grow(len(s) + 8)
				b.WriteString(s[:i])
				wrote = true
			}
			fmt.Fprintf(&b, `\x%02x`, s[i])
			i++
			continue
		}

		if r == '\r' {
			if !wrote {
				b.Grow(len(s) + 8)
				b.WriteString(s[:i])
				wrote = true
			}
			if i+1 < len(s) && s[i+1] == '\n' {
				i += size
				continue
			}
			b.WriteString(`\r`)
			i += size
			continue
		}

		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			if !wrote {
				b.Grow(len(s) + 8)
				b.WriteString(s[:i])
				wrote = true
			}
			fmt.Fprintf(&b, `\x%02x`, r)
			i += size
			continue
		}

		if (r >= 0x80 && r <= 0x9f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			if !wrote {
				b.Grow(len(s) + 8)
				b.WriteString(s[:i])
				wrote = true
			}
			fmt.Fprintf(&b, `\u%04x`, r)
			i += size
			continue
		}

		if wrote {
			b.WriteString(s[i : i+size])
		}
		i += size
	}

	if !wrote {
		return s
	}
	return b.String()
}
