package jsonscan

import (
	"bytes"
	"errors"
	"fmt"
)

var (
	errUnbalanced   = errors.New("unbalanced JSON")
	errUnterminated = errors.New("unterminated string")
)

// UniqueMembers reports an object in b, valid JSON, that names a member twice, names compared unescaped
// ("a" and "\u0061" are one name). Decoders disagree on such a document (Go's keeps the last, others the
// first or both), so it means different things to different readers. One pass over b; it allocates
// nothing for documents nesting at most 16 containers and holding at most 64 names in the objects open
// at once, of at most 32 names an object, none of them escaped.
func UniqueMembers(b []byte) error {
	type name struct {
		s, e int32 // the name's text, between its quotes
		esc  bool  // the text has escapes
	}
	type level struct {
		obj   bool
		first int                 // the level's first name in names
		set   map[string]struct{} // the names of an object past 32 of them
	}
	var fixedNames [64]name
	var fixedLevels [16]level
	names, levels := fixedNames[:0], fixedLevels[:0]
	for i := 0; i < len(b); i++ {
		if !structural[b[i]] {
			continue
		}
		switch b[i] {
		case '{', '[':
			levels = append(levels, level{obj: b[i] == '{', first: len(names)})
		case '}', ']':
			if len(levels) == 0 {
				return errUnbalanced
			}
			names = names[:levels[len(levels)-1].first]
			levels = levels[:len(levels)-1]
		case '"':
			end, err := skipString(b, i)
			if err != nil {
				return errUnterminated
			}
			j := end - 1 // the closing quote
			k := SkipSpace(b, j+1)
			if k < len(b) && b[k] == ':' && len(levels) > 0 && levels[len(levels)-1].obj {
				l := &levels[len(levels)-1]
				n := name{int32(i + 1), int32(j), bytes.IndexByte(b[i+1:j], '\\') >= 0}
				if l.set != nil {
					key := unescaped(b, n.s, n.e)
					if _, dup := l.set[key]; dup {
						return fmt.Errorf("member %q named twice in one object", key)
					}
					l.set[key] = struct{}{}
				} else {
					for _, m := range names[l.first:] {
						if same := !m.esc && !n.esc; same && m.e-m.s == n.e-n.s && bytes.Equal(b[m.s:m.e], b[n.s:n.e]) ||
							!same && unescaped(b, m.s, m.e) == unescaped(b, n.s, n.e) {
							return fmt.Errorf("member %q named twice in one object", unescaped(b, n.s, n.e))
						}
					}
					names = append(names, n)
					if len(names)-l.first == 32 {
						l.set = make(map[string]struct{}, 64)
						for _, m := range names[l.first:] {
							l.set[unescaped(b, m.s, m.e)] = struct{}{}
						}
						names = names[:l.first]
					}
				}
			}
			i = j
		}
	}
	return nil
}

// EscapedNames reports whether b, valid JSON, names a member with an escape in the name.
func EscapedNames(b []byte) bool {
	if bytes.IndexByte(b, '\\') < 0 {
		return false
	}
	for i := 0; i < len(b); i++ {
		if b[i] != '"' {
			continue
		}
		end, err := skipString(b, i)
		if err != nil {
			return false
		}
		j := end - 1 // the closing quote
		if k := SkipSpace(b, end); k < len(b) && b[k] == ':' && bytes.IndexByte(b[i+1:j], '\\') >= 0 {
			return true
		}
		i = j
	}
	return false
}

// unescaped is a member name, the text of b between its quotes, unescaped.
func unescaped(b []byte, s, e int32) string {
	if bytes.IndexByte(b[s:e], '\\') < 0 {
		return string(b[s:e])
	}
	v, _ := String(b[s-1 : e+1])
	return v
}
