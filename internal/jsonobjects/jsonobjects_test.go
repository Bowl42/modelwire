package jsonobjects

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/internal/wire"
)

const body = `{"code":0,"message":"","data":"aGk="}
{"code":0,"message":"","data":null,"sentence":{"text":"a } \" { [","words":[]}}

  {"code":20000000,"message":"ok","data":null,"usage":{"text_words":10}}
`

func objects(t *testing.T, r io.Reader, max int) ([]string, error) {
	t.Helper()
	jr := NewReader(r, wire.Buffers{MaxEvent: max})
	var out []string
	for {
		ev, err := jr.Next()
		if err != nil {
			if jr.buf != nil {
				t.Error("the buffer is held after the end")
			}
			return out, err
		}
		if ev.Frame != nil {
			t.Error("a frame")
		}
		out = append(out, string(ev.Data))
	}
}

func TestReader(t *testing.T) {
	want := []string{`{"code":0,"message":"","data":"aGk="}`,
		`{"code":0,"message":"","data":null,"sentence":{"text":"a } \" { [","words":[]}}`,
		`{"code":20000000,"message":"ok","data":null,"usage":{"text_words":10}}`}
	for name, r := range map[string]io.Reader{"whole": strings.NewReader(body), "bytes": iotest.OneByteReader(strings.NewReader(body)),
		"halves": iotest.HalfReader(strings.NewReader(body))} {
		got, err := objects(t, r, 0)
		if err != io.EOF || strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	// cut inside an object: the objects before it, then io.EOF
	got, err := objects(t, strings.NewReader(body[:len(body)-20]), 0)
	if err != io.EOF || len(got) != 2 {
		t.Error(got, err)
	}
	// anything but white space between objects
	got, err = objects(t, strings.NewReader(`{"a":1} x {"b":2}`), 0)
	if err == nil || err == io.EOF || len(got) != 1 {
		t.Error(got, err)
	}
	// an object over the bound
	big := `{"data":"` + strings.Repeat("A", 20000) + `"}`
	if _, err := objects(t, strings.NewReader(`{"a":1}`+big), 10000); !errors.Is(err, wire.ErrEventTooLarge) {
		t.Error(err)
	}
	// an object over the bound that fits the first buffer: the bound is the object's, not the buffer's
	for _, in := range []string{`{"a":1}{"b":"0123456789"}`, `{"a":1}{"b":"0123456789"`} {
		if got, err := objects(t, strings.NewReader(in), 10); !errors.Is(err, wire.ErrEventTooLarge) || len(got) != 1 {
			t.Error(in, got, err)
		}
	}
	// a read error is reported after the objects before it
	got, err = objects(t, io.MultiReader(strings.NewReader(`{"a":1}{"b"`), iotest.ErrReader(io.ErrClosedPipe)), 0)
	if !errors.Is(err, io.ErrClosedPipe) || len(got) != 1 {
		t.Error(got, err)
	}
}

func TestReady(t *testing.T) {
	r := NewReader(strings.NewReader(`{"a":1}{"b":`), wire.Buffers{})
	if r.Ready() {
		t.Error("ready before reading")
	}
	if ev, err := r.Next(); err != nil || string(ev.Data) != `{"a":1}` {
		t.Fatal(string(ev.Data), err)
	}
	if r.Buffered() != 5 || r.Ready() {
		t.Error(r.Buffered(), r.Ready())
	}
}

// The buffer policy: doubling to fit the largest object, no regrowth for small objects between large
// ones, a transient under 3L, released at the end.
func TestBufferHighWater(t *testing.T) {
	l := 100 << 10
	large := `{"data":"` + strings.Repeat("A", l-11) + `"}`
	var b bytes.Buffer
	for range 20 {
		b.WriteString(large + "\n" + `{"a":1}` + "\n")
	}
	r := NewReader(&b, wire.Buffers{})
	n := 0
	for {
		if _, err := r.Next(); err != nil {
			break
		}
		n++
	}
	if n != 40 {
		t.Fatal(n)
	}
	if r.grows != 7 { // 1 KB -> 128 KB
		t.Errorf("%d growths", r.grows)
	}
	if r.transient >= 3*l {
		t.Errorf("transient %d", r.transient)
	}
}

func TestWriter(t *testing.T) {
	var out bytes.Buffer
	w := &Writer{W: &out}
	_ = w.Write(wire.RawEvent{Data: []byte(`{"a":1}`)})
	_ = w.Write(wire.RawEvent{Frame: []byte("{\"b\":2}\n")})
	if out.String() != "{\"a\":1}\n{\"b\":2}\n" {
		t.Error(out.String())
	}
}

// An array's elements are read as objects are; its brackets and commas are passed over, its closing
// bracket ends it, and anything else between elements is an error.
func TestArrayReader(t *testing.T) {
	read := func(in string, max int) ([]string, error) {
		jr := NewArrayReader(strings.NewReader(in), wire.Buffers{MaxEvent: max})
		var out []string
		for {
			ev, err := jr.Next()
			if err != nil {
				return out, err
			}
			out = append(out, string(ev.Data))
		}
	}
	for in, want := range map[string]string{
		`[{"a":1},{"b":[2,{"c":"]"}]}]`:        `{"a":1}|{"b":[2,{"c":"]"}]}`,
		" [\r\n {\"a\":1} ,\r\n{\"b\":2}\n]\n": `{"a":1}|{"b":2}`,
		`[]`:                                   ``,
		`[{"a":1},{"b"`:                        `{"a":1}`, // cut: io.EOF, the caller tells a truncation
	} {
		got, err := read(in, 0)
		if err != io.EOF || strings.Join(got, "|") != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{`[{"a":1}{"b":2}]`, `[{"a":1},]`, `{"a":1}`, `[1]`} {
		if _, err := read(in, 0); err == nil || err == io.EOF {
			t.Errorf("%q: %v", in, err)
		}
	}
	if got, err := read(`[{"a":1},{"b":"0123456789"}]`, 10); !errors.Is(err, wire.ErrEventTooLarge) || len(got) != 1 {
		t.Error(got, err)
	}
}
