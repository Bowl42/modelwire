package jsonscan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
)

// windowOf is a window of n bytes over b.
func windowOf(b []byte, n int) *Window {
	return &Window{src: bytes.NewReader(b), size: int64(len(b)), buf: make([]byte, n)}
}

type atMember struct {
	key                  string
	start, end, from, to int64
}

func membersAt(w *Window) ([]atMember, int64, error) {
	var out []atMember
	it := w.Members(0)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		out = append(out, atMember{string(m.Key), m.Start, m.End, m.From, m.To})
	}
	return out, it.End(), it.Err()
}

func membersOf(b []byte) ([]atMember, error) {
	var out []atMember
	it := Open(b)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		out = append(out, atMember{string(m.Key), int64(m.Start), int64(m.End), int64(m.From), int64(m.To)})
	}
	return out, it.Err()
}

// A window of any size finds the members a scan of the slice finds, at the same offsets: strings with
// escaped quotes and runs of backslashes cut at every place by the window's edge, nested values, scalars.
func TestWindowMembersAsSlice(t *testing.T) {
	texts := []string{
		`{}`, ` { } `, `{"a":1}`, `{"a":"x\"y","b":[1,{"c":"\\"}],"d":null}`,
		`{"k\"ey":"\\\\\\\"","model":"m","stream":true,"n":-1.5e3}`,
		`{"a":{"b":{"c":["]","}","\\\\"]}},"e":"` + strings.Repeat(`\\`, 9) + `\""}`,
		"{\n\t\"a\" :\r\n [ 1 , 2 ] ,\n \"b\" : \"\" }",
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		texts = append(texts, randomObject(r, 3))
	}
	for _, text := range texts {
		want, werr := membersOf([]byte(text))
		for n := 1; n <= 24; n++ {
			got, end, err := membersAt(windowOf([]byte(text), n))
			if (err != nil) != (werr != nil) || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("window %d over %s:\n got %v %v\nwant %v %v", n, text, got, err, want, werr)
			}
			if err == nil && (end == 0 || text[end-1] != '}') {
				t.Fatalf("window %d over %s: End %d", n, text, end)
			}
		}
	}
}

func randomString(r *rand.Rand) string {
	alpha := []string{"a", "b", `\\`, `\"`, `\n`, "]", "}", "{", "[", ",", ":", " ", `\u00e9`}
	var b strings.Builder
	b.WriteByte('"')
	for range r.IntN(12) {
		b.WriteString(alpha[r.IntN(len(alpha))])
	}
	b.WriteByte('"')
	return b.String()
}

func randomValue(r *rand.Rand, depth int) string {
	switch k := r.IntN(6); {
	case k == 0 && depth > 0:
		return randomObject(r, depth-1)
	case k == 1 && depth > 0:
		var parts []string
		for range r.IntN(4) {
			parts = append(parts, randomValue(r, depth-1))
		}
		return "[" + strings.Join(parts, " , ") + "]"
	case k == 2:
		return "true"
	case k == 3:
		return fmt.Sprint(r.IntN(1000) - 500)
	}
	return randomString(r)
}

func randomObject(r *rand.Rand, depth int) string {
	var parts []string
	for range r.IntN(5) {
		parts = append(parts, randomString(r)+":"+randomValue(r, depth))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// Malformed text is an error, never a member past it.
func TestWindowMalformed(t *testing.T) {
	for _, text := range []string{``, `[]`, `{"a"}`, `{"a":}`, `{"a":1,}`, `{"a":"x`, `{"a":[1,2}`, `{"a":1 "b":2}`} {
		_, _, err := membersAt(windowOf([]byte(text), 3))
		if err == nil {
			t.Errorf("%q: no error", text)
		}
	}
	// a reader shorter than the size it was given
	w := &Window{src: strings.NewReader(`{"a":"bcdef`), size: 20, buf: make([]byte, 4)}
	if _, _, err := membersAt(w); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("short reader: %v", err)
	}
}

// Elements and Append read through the window as through the slice.
func TestWindowElementsAndAppend(t *testing.T) {
	text := []byte(`{"messages":[{"role":"user"} , "x\"]" ,[1,[2]],3]}`)
	for n := 1; n <= 16; n++ {
		w := windowOf(text, n)
		it := w.Members(0)
		m, ok := it.Next()
		if !ok {
			t.Fatal(it.Err())
		}
		var got []string
		el := w.Elements(m.Start)
		for {
			s, e, ok := el.Next()
			if !ok {
				break
			}
			v, err := w.Append(nil, s, e)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, string(v))
		}
		if el.Err() != nil || strings.Join(got, "|") != `{"role":"user"}|"x\"]"|[1,[2]]|3` {
			t.Fatalf("window %d: %q %v", n, got, el.Err())
		}
	}
}
