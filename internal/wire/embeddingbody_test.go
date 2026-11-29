package wire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"
)

// readers are the ways a body arrives: whole, a byte at a time, half of what is asked.
var readers = map[string]func(io.Reader) io.Reader{
	"whole": func(r io.Reader) io.Reader { return r }, "one byte": iotest.OneByteReader, "half": iotest.HalfReader,
}

// Raw copies every kind of value as written, whatever the reads it arrives in.
func TestJSONReaderRaw(t *testing.T) {
	const body = `{"s":"a\"b\\\\","n":-1.5e3,"t":true,"f":false,"z":null,"o":{"a":[1,{"b":"}]"}],"c":"\\"},"e":[],"q":"\\\\\""}`
	for name, wrap := range readers {
		s := NewJSONReader(wrap(strings.NewReader(body)), "test")
		if err := s.Expect('{'); err != nil {
			t.Fatal(err)
		}
		m := NewMemberBuffer(0)
		first := true
		for {
			more, err := s.More('}', &first)
			if err != nil {
				t.Fatal(name, err)
			}
			if !more {
				break
			}
			key, err := s.Key()
			if err != nil {
				t.Fatal(name, err)
			}
			if err := m.Add(s, key); err != nil {
				t.Fatal(name, err)
			}
		}
		if err := s.End(); err != nil {
			t.Fatal(name, err)
		}
		got, err := m.Object()
		if err != nil || string(got) != body {
			t.Errorf("%s: %s %v\nwant %s", name, got, err, body)
		}
	}
	if empty := NewMemberBuffer(0); func() error { _, err := empty.Object(); return err }() != nil {
		t.Error("no members")
	}
	m := NewMemberBuffer(0)
	s := NewJSONReader(strings.NewReader(`"k":tru}`), "test")
	key, _ := s.Key()
	if err := m.Add(s, key); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Object(); err == nil {
		t.Error("an invalid literal kept")
	}
}

// Member names are unescaped.
func TestJSONReaderKey(t *testing.T) {
	for name, wrap := range readers {
		s := NewJSONReader(wrap(strings.NewReader(`"aé\n\"b":`)), "test")
		key, err := s.Key()
		if err != nil || string(key) != "aé\n\"b" {
			t.Errorf("%s: %q %v", name, key, err)
		}
	}
	for _, bad := range []string{"\"a\x01\":", `"a\x":`, `"a\u12g4":`, `"a"`, `"a" 1`} {
		if _, err := NewJSONReader(strings.NewReader(bad), "test").Key(); err == nil {
			t.Errorf("%q read", bad)
		}
	}
}

// Base64 decodes as encoding/base64 does, escapes undone, escaped line breaks ignored.
func TestJSONReaderBase64(t *testing.T) {
	data := make([]byte, 1000)
	for i := range data {
		data[i] = byte(i * 7)
	}
	for n := range 7 {
		enc := base64.StdEncoding.EncodeToString(data[:n*97%1000])
		escaped := strings.ReplaceAll(enc, "/", `\/`)
		if len(escaped) > 76 {
			escaped = escaped[:76] + `\n` + escaped[76:]
		}
		for name, wrap := range readers {
			s := NewJSONReader(wrap(strings.NewReader(`"`+escaped+`"`)), "test")
			got, err := s.Base64(nil, 0)
			if err != nil || !bytes.Equal(got, data[:n*97%1000]) {
				t.Errorf("%s, %d bytes: %v", name, n*97%1000, err)
			}
		}
	}
	if _, err := NewJSONReader(strings.NewReader(`"AAAA"`), "test").Base64(nil, 3); !errors.Is(err, ErrEventTooLarge) {
		t.Errorf("over the bound: %v", err)
	}
}

// Numbers: JSON's grammar, float32's range, the integer ranges.
func TestJSONReaderNumbers(t *testing.T) {
	f, err := NewJSONReader(strings.NewReader(`[ 0, -0.5 ,1e2,3.4028234663852886e38, 1.4e-45 ]`), "test").Floats(nil, 0)
	if err != nil || len(f) != 5 || f[2] != 100 || f[3] != math.MaxFloat32 || f[4] != math.SmallestNonzeroFloat32 {
		t.Errorf("%v %v", f, err)
	}
	for _, bad := range []string{`[1,]`, `[,1]`, `[01]`, `[1.]`, `[.5]`, `[+1]`, `[1e]`, `[1e39]`, `[NaN]`, `[1 2]`, `[1`} {
		if _, err := NewJSONReader(strings.NewReader(bad), "test").Floats(nil, 0); err == nil {
			t.Errorf("%s read", bad)
		}
	}
	b, err := NewJSONReader(strings.NewReader(`[-128,127,0]`), "test").Ints(nil, -128, 127, 0)
	if err != nil || int8(b[0]) != -128 || b[1] != 127 {
		t.Errorf("%v %v", b, err)
	}
	for _, bad := range []string{`[128]`, `[-129]`, `[1.0]`, `[1e2]`, `[-]`, `[0001]`} {
		if _, err := NewJSONReader(strings.NewReader(bad), "test").Ints(nil, -128, 127, 0); err == nil {
			t.Errorf("%s read", bad)
		}
	}
	// what Floats reads is what encoding/json reads
	const nums = `[0.0023064255,-0.009327292,1e-7,123456789,-3.4e38,0.1,0.2,0.30000000000000004]`
	var ref []float32
	json.Unmarshal([]byte(nums), &ref)
	got, _ := NewJSONReader(strings.NewReader(nums), "test").Floats(nil, 0)
	for i := range ref {
		if got[i] != ref[i] {
			t.Errorf("%d: %v, encoding/json %v", i, got[i], ref[i])
		}
	}
}

// A body cut short is a truncation; a failed read is that error.
func TestJSONReaderEnds(t *testing.T) {
	_, err := NewJSONReader(strings.NewReader(`[1,2`), "test").Floats(nil, 0)
	if !errors.Is(err, ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("cut: %v", err)
	}
	reset := errors.New("reset")
	_, err = NewJSONReader(io.MultiReader(strings.NewReader(`[1,2`), iotest.ErrReader(reset)), "test").Floats(nil, 0)
	if !errors.Is(err, reset) || errors.Is(err, ErrTruncated) {
		t.Errorf("failed read: %v", err)
	}
}

// LittleEndianFloats reads what AppendLittleEndianFloats writes; Fit trims a buffer append grew.
func TestFloatsAndFit(t *testing.T) {
	v := []float32{1, -2.5, float32(math.Inf(1)), 3e-40}
	b := AppendLittleEndianFloats(make([]byte, 0, 16), v)
	if got := LittleEndianFloats(b); len(got) != 4 || got[1] != -2.5 || got[3] != 3e-40 {
		t.Errorf("%v", got)
	}
	if len(LittleEndianFloats(nil)) != 0 {
		t.Error("nil")
	}
	s := append(make([]int, 0, 100), 1, 2, 3)
	if f := Fit(s); cap(f) > 4 || len(f) != 3 {
		t.Errorf("cap %d", cap(f))
	}
	s = make([]int, 9, 10)
	if f := Fit(s); &f[0] != &s[0] {
		t.Error("a fitted buffer copied")
	}
}
