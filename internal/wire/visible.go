package wire

import (
	"unicode"
	"unicode/utf8"
)

// What a client sees of an event (Facts.Visible): text counts when it holds a character that, unescaped,
// is not white space (unicode.IsSpace), a control character (unicode.IsControl) or a format character
// (Cf: a zero-width space, a byte order mark, a bidirectional mark). Text is decided on as written, without
// decoding it: the first byte is enough for nearly all of it, and an escape or a multi-byte character is
// decoded in place, allocating nothing.

// VisibleText reports whether the text of a JSON string, as written (escaped, between its quotes), holds a
// character a client sees. Text that is not valid JSON string content is taken as seen (what a decoder
// would make of it is not blank).
func VisibleText(s []byte) bool {
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c < utf8.RuneSelf && c != '\\':
			if c > ' ' && c != 0x7f {
				return true
			}
			i++
		case c == '\\':
			if i+1 >= len(s) {
				return true
			}
			switch s[i+1] {
			case 'b', 'f', 'n', 'r', 't':
				i += 2
			case 'u':
				r, n := escapedRune(s[i:])
				if n == 0 || shown(r) {
					return true
				}
				i += n
			default: // \" \\ \/, or not an escape
				return true
			}
		default:
			r, n := utf8.DecodeRune(s[i:])
			if shown(r) {
				return true
			}
			i += n
		}
	}
	return false
}

// VisibleString reports whether text, decoded, holds a character a client sees (as VisibleText says of
// text as written).
func VisibleString(s string) bool {
	for _, r := range s {
		if shown(r) {
			return true
		}
	}
	return false
}

// shown reports whether a character is seen: not white space, a control or a format character. Invalid
// UTF-8 decodes as utf8.RuneError, which is seen (a decoder writes it as U+FFFD).
func shown(r rune) bool {
	switch {
	case r < utf8.RuneSelf:
		return r > ' ' && r != 0x7f
	case r > 0xa0 && r < 0x600 && r != 0xad, r >= 0x2070 && r < 0xfff9 && r != 0x3000 && r != 0xfeff:
		// Latin to Hebrew, and superscripts to the CJK, Hangul and fullwidth forms but the ideographic
		// space and the byte order mark: no other space, control or format character among them (the text
		// of most answers, decided without a table lookup)
		return true
	}
	return !unicode.IsSpace(r) && !unicode.IsControl(r) && !unicode.Is(unicode.Cf, r)
}

// escapedRune decodes the \uXXXX escape s begins with, with the low surrogate escape that follows a high
// one (a lone surrogate is U+FFFD, as a decoder makes it); n is the bytes it spans, 0 where s does not
// begin with one.
func escapedRune(s []byte) (r rune, n int) {
	r, ok := hex4(s)
	if !ok {
		return 0, 0
	}
	if r < 0xd800 || r > 0xdfff {
		return r, 6
	}
	if r < 0xdc00 {
		if lo, ok := hex4(s[6:]); ok && lo >= 0xdc00 && lo <= 0xdfff {
			return 0x10000 + (r-0xd800)<<10 + (lo - 0xdc00), 12
		}
	}
	return utf8.RuneError, 6
}

// hex4 reads a \uXXXX escape at the start of s.
func hex4(s []byte) (rune, bool) {
	if len(s) < 6 || s[0] != '\\' || s[1] != 'u' {
		return 0, false
	}
	var r rune
	for _, c := range s[2:6] {
		switch {
		case '0' <= c && c <= '9':
			c -= '0'
		case 'a' <= c && c <= 'f':
			c -= 'a' - 10
		case 'A' <= c && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		r = r<<4 | rune(c)
	}
	return r, true
}
