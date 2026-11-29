package eventstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The testdata are the event-stream test vectors AWS publishes with its SDKs (aws-sdk-go-v2,
// aws/protocol/eventstream/testdata; Apache License 2.0): encoded messages and their decoded form.

type decoded struct {
	TotalLength   int `json:"total_length"`
	HeadersLength int `json:"headers_length"`
	Headers       []struct {
		Name  string          `json:"name"`
		Type  ValueType       `json:"type"`
		Value json.RawMessage `json:"value"`
	} `json:"headers"`
	Payload []byte `json:"payload"`
}

func TestPositiveVectors(t *testing.T) {
	files, _ := filepath.Glob("testdata/encoded/positive/*")
	if len(files) == 0 {
		t.Fatal("no vectors")
	}
	for _, f := range files {
		name := filepath.Base(f)
		t.Run(name, func(t *testing.T) {
			enc, _ := os.ReadFile(f)
			raw, _ := os.ReadFile(filepath.Join("testdata/decoded/positive", name))
			var want decoded
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			d := NewDecoder(bytes.NewReader(enc))
			m, err := d.Next()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.Next(); err != io.EOF {
				t.Errorf("after the message: %v", err)
			}
			if !bytes.Equal(m.Payload, want.Payload) {
				t.Errorf("payload %q, want %q", m.Payload, want.Payload)
			}
			if len(m.Headers) != len(want.Headers) {
				t.Fatalf("headers %+v", m.Headers)
			}
			for i, wh := range want.Headers {
				h := m.Headers[i]
				if h.Name != wh.Name || h.Value.Type != wh.Type {
					t.Errorf("header %d: %+v, want %s type %d", i, h, wh.Name, wh.Type)
				}
				var got any
				switch h.Value.Type {
				case TypeTrue, TypeFalse:
					got = h.Value.Bool
				case TypeByte, TypeShort, TypeInt, TypeLong:
					got = h.Value.Int
				case TypeTimestamp:
					got = h.Value.Time.UnixMilli()
				case TypeBytes:
					got = h.Value.Bytes
				case TypeString:
					got = []byte(h.Value.String)
				case TypeUUID:
					got = h.Value.UUID[:]
				}
				gb, _ := json.Marshal(got)
				if string(gb) != string(wh.Value) {
					t.Errorf("header %s: %s, want %s", h.Name, gb, wh.Value)
				}
			}
			// encoding the decoded message gives the same bytes
			again, err := Encode(m)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(again, enc) {
				t.Errorf("encoding differs\nwant %x\ngot  %x", enc, again)
			}
		})
	}
}

func TestNegativeVectors(t *testing.T) {
	files, _ := filepath.Glob("testdata/encoded/negative/*")
	if len(files) == 0 {
		t.Fatal("no vectors")
	}
	for _, f := range files {
		enc, _ := os.ReadFile(f)
		_, err := NewDecoder(bytes.NewReader(enc)).Next()
		if !errors.Is(err, ErrChecksum) {
			t.Errorf("%s: %v, want a checksum error", filepath.Base(f), err)
		}
	}
}

func TestCut(t *testing.T) {
	m := Message{Headers: []Header{{Name: ":event-type", Value: StringValue("chunk")},
		{Name: "when", Value: Value{Type: TypeTimestamp, Time: time.UnixMilli(8675309).UTC()}}}, Payload: []byte(`{"a":1}`)}
	b, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	two := append(append([]byte(nil), b...), b...)
	for _, n := range []int{len(b) + 3, len(b) + 12, len(two) - 1} {
		d := NewDecoder(bytes.NewReader(two[:n]))
		if got, err := d.Next(); err != nil || got.Header(":event-type") != "chunk" || !got.Headers[1].Value.Time.Equal(m.Headers[1].Value.Time) {
			t.Fatalf("first message: %+v %v", got, err)
		}
		if _, err := d.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("cut at %d: %v", n, err)
		}
	}
}

// The buffer policy: the decoder doubles its buffer to fit the largest message, ceil(log2(L/1 KB)) times,
// keeps it through messages large and small (no regrowth), and gives it up at the end of input and at
// Close.
func TestBufferHighWater(t *testing.T) {
	var in bytes.Buffer
	large, err := Encode(Message{Payload: bytes.Repeat([]byte("x"), 100<<10)})
	if err != nil {
		t.Fatal(err)
	}
	small, _ := Encode(Message{Payload: []byte("s")})
	for range 20 {
		in.Write(large)
		in.Write(small)
	}
	d := NewDecoder(bytes.NewReader(in.Bytes()))
	first, peak := -1, 0
	for {
		if _, err := d.Next(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if first < 0 {
			first = d.grows
		}
		peak = max(peak, cap(d.buf))
	}
	// the decoder sizes its buffer to the first power of two from 1 KB that fits the message, in one
	// allocation, and never again
	if d.grows != first || peak >= 2*len(large) {
		t.Errorf("%d growths after the first large message's %d; capacity %d for messages of %d", d.grows, first, peak, len(large))
	}
	if d.transient >= 3*len(large) {
		t.Errorf("%d bytes held during a growth for messages of %d; budget under 3L", d.transient, len(large))
	}
	if d.buf != nil {
		t.Error("the buffer is kept after the end of input")
	}
	d = NewDecoder(bytes.NewReader(in.Bytes()))
	if _, err := d.Next(); err != nil {
		t.Fatal(err)
	}
	d.Close()
	if d.buf != nil {
		t.Error("Close kept the buffer")
	}
}
