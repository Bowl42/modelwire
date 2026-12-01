package jsonscan

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
)

// skipStringByQuotes is the search skipString does past its first 16 bytes, over the whole string: the
// next quote with an even run of backslashes before it.
func skipStringByQuotes(b []byte, i int) (int, error) {
	for j := i + 1; j <= len(b); {
		k := bytes.IndexByte(b[j:], '"')
		if k < 0 {
			return 0, ErrSyntax
		}
		q := j + k
		n := 0
		for p := q - 1; p > i && b[p] == '\\'; p-- {
			n++
		}
		if n%2 == 0 {
			return q + 1, nil
		}
		j = q + 1
	}
	return 0, ErrSyntax
}

// skipString's eight-at-a-time head ends a string where the search by quotes does, for every string of
// quotes, backslashes and letters up to 11 bytes, and for such strings placed across the 16-byte head's
// end and the eight-byte words' edges.
func TestSkipStringAsByQuotes(t *testing.T) {
	check := func(b []byte) {
		t.Helper()
		got, gerr := skipString(b, 0)
		want, werr := skipStringByQuotes(b, 0)
		if got != want || (gerr == nil) != (werr == nil) {
			t.Fatalf("%q: %d %v, want %d %v", b, got, gerr, want, werr)
		}
	}
	alphabet := []byte{'a', '\\', '"'}
	var walk func(prefix []byte, n int)
	walk = func(prefix []byte, n int) {
		check(append([]byte{'"'}, prefix...))
		if n == 0 {
			return
		}
		for _, c := range alphabet {
			walk(append(prefix[:len(prefix):len(prefix)], c), n-1)
		}
	}
	walk(nil, 11)
	for pad := 0; pad <= 80; pad++ {
		for _, tail := range []string{`"`, `\\"`, `\\\\"`, `\\\\\\"x"`, `\\`, `a\\`, `\\\\`, ``, `\\"\\\\"`} {
			check([]byte(`"` + strings.Repeat("a", pad) + tail))
			check([]byte(`"` + strings.Repeat(`\\\\`, pad/2) + tail))
		}
	}
}

// Odd runs of backslashes at the head's end (an escaped quote, a lone trailing backslash), escaped quotes
// across it, and a string further in, its opening quote after other bytes.
func TestSkipStringAtTheHeadsEnd(t *testing.T) {
	for pad := 0; pad <= 80; pad++ {
		for _, tail := range []string{`\"x"`, `\\\"x"`, `\\\\"`, `\"`, `a\"`, `\"\`, `\`, `a\`} {
			for _, body := range []string{strings.Repeat("a", pad), strings.Repeat(`\"`, pad/2), strings.Repeat(`\\`, pad/2)} {
				b := []byte(`"` + body + tail)
				got, gerr := skipString(b, 0)
				want, werr := skipStringByQuotes(b, 0)
				if got != want || (gerr == nil) != (werr == nil) {
					t.Fatalf("%q: %d %v, want %d %v", b, got, gerr, want, werr)
				}
			}
		}
	}
	b := []byte(`{"k":"` + strings.Repeat(`a\"`, 30) + `"}`)
	if got, err := skipString(b, 5); err != nil || got != len(b)-1 {
		t.Errorf("offset: %d %v, want %d", got, err, len(b)-1)
	}
}

// Find2 finds each name as Find does: the last member of the name, read before a syntax error, a key with
// escapes read unescaped.
func TestFind2AsFind(t *testing.T) {
	for _, b := range []string{
		`{"a":1,"c":2}`, `{"c":2,"a":1,"a":3}`, `{"a":1,"c":2,"c":[4],}`, `{"a":1,"x":?,"c":2}`, `{"\u0061":5,"c":6}`,
		`{"b":1}`, `[1]`, `{"a":{"c":1},"c":"x"}`, ``,
	} {
		va, oka, vc, okc := Find2([]byte(b), "a", "c")
		wa, wka := Find([]byte(b), "a")
		wc, wkc := Find([]byte(b), "c")
		if string(va) != string(wa) || oka != wka || string(vc) != string(wc) || okc != wkc {
			t.Errorf("%s: %q %v %q %v, want %q %v %q %v", b, va, oka, vc, okc, wa, wka, wc, wkc)
		}
	}
}

// BenchmarkSkipString skips strings of the lengths a request and a stream hold: keys and short values,
// a sentence, a long message.
func BenchmarkSkipString(b *testing.B) {
	for _, n := range []int{4, 12, 40, 200, 700, 4000} {
		s := []byte(`"` + strings.Repeat("é", n/2) + `"`)
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			b.SetBytes(int64(len(s)))
			for b.Loop() {
				if end, err := skipString(s, 0); err != nil || end != len(s) {
					b.Fatal(end, err)
				}
			}
		})
	}
}
