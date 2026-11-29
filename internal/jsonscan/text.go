package jsonscan

import (
	"bytes"
	"unicode/utf16"
	"unicode/utf8"
)

// SameText reports whether two pieces of JSON string text, as written between the quotes, are the same
// text decoded: escapes are read where either has one, allocating nothing; text without escapes is
// compared as it is. Text that is not valid string content is compared as written.
func SameText(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if bytes.IndexByte(a, '\\') < 0 && bytes.IndexByte(b, '\\') < 0 {
		return false
	}
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		ra, na := textRune(a[i:])
		rb, nb := textRune(b[j:])
		if na == 0 || nb == 0 || ra != rb {
			return false
		}
		i, j = i+na, j+nb
	}
	return i == len(a) && j == len(b)
}

// textRune decodes the first character of escaped string text: an escape (\uXXXX with the low surrogate
// that follows a high one), or a UTF-8 sequence; n is 0 for text that is not valid string content.
func textRune(s []byte) (r rune, n int) {
	if s[0] != '\\' {
		if s[0] < utf8.RuneSelf {
			return rune(s[0]), 1
		}
		return utf8.DecodeRune(s)
	}
	if len(s) < 2 {
		return 0, 0
	}
	switch s[1] {
	case '"', '\\', '/':
		return rune(s[1]), 2
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	case 'u':
		r, ok := hex4at(s, 2)
		if !ok {
			return 0, 0
		}
		if utf16.IsSurrogate(r) {
			if len(s) >= 12 && s[6] == '\\' && s[7] == 'u' {
				if lo, ok := hex4at(s, 8); ok {
					if d := utf16.DecodeRune(r, lo); d != utf8.RuneError {
						return d, 12
					}
				}
			}
			return utf8.RuneError, 6
		}
		return r, 6
	}
	return 0, 0
}

// hex4at reads the four hex digits at b[i:].
func hex4at(b []byte, i int) (rune, bool) {
	if i+4 > len(b) {
		return 0, false
	}
	var r rune
	for _, c := range b[i : i+4] {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}

// IsName reports whether a key as written names name, escapes read: "\u0063ontent" is content. A key no
// longer than name, or without a backslash, is compared as written, allocating nothing; Is compares as
// written only (a Cursor's keys come unescaped).
func IsName(key []byte, name string) bool {
	if string(key) == name {
		return true
	}
	if len(key) <= len(name) || bytes.IndexByte(key, '\\') < 0 {
		return false
	}
	return SameText(key, []byte(name))
}
