package pending

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DisplayText returns s with terminal control characters, bidi controls and
// invisible characters rendered as visible escapes, so untrusted agent text
// cannot hide or rewrite anything during review. Other text is unchanged.
//
// Escaped: C0 except \n and \t, DEL, C1, everything hiddenRune reports, and
// invalid UTF-8 bytes. A \r before \n (Windows line endings) is dropped.
func DisplayText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\r':
			if !strings.HasPrefix(s[i+size:], "\n") {
				b.WriteString(`\r`)
			}
		case (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case hiddenRune(r) && r > 0xffff:
			fmt.Fprintf(&b, `\U%08x`, r)
		case hiddenRune(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// hiddenRune reports characters a person cannot see but a model still reads,
// or that reorder the text around them: C1 controls, format characters (bidi
// controls, zero-width space, BOM, tag characters), line and paragraph
// separators, blank fillers, and variation selectors other than the two emoji
// use. Joiners and direction marks that Arabic, Persian and emoji need, and the
// visible Arabic signs that Unicode files under "format", stay as they are.
func hiddenRune(r rune) bool {
	switch {
	case r == 0x200c, r == 0x200d, r == 0x200e, r == 0x200f, r == 0x061c,
		r >= 0x0600 && r <= 0x0605, r == 0x06dd, r == 0x0890, r == 0x0891, r == 0x08e2:
		return false
	case r >= 0x80 && r <= 0x9f, r == 0x2028, r == 0x2029,
		r == 0x034f, r == 0x115f, r == 0x1160, r == 0x3164, r == 0xffa0,
		r >= 0xfe00 && r <= 0xfe0d, r >= 0xe0000 && r <= 0xe0fff:
		return true
	}
	return unicode.Is(unicode.Cf, r)
}
