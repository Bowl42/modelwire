package form

import (
	"bytes"
	"encoding/base64"
	"testing"
)

// A base64 field is its prefix and the base64 of its data, encoded as the body is read: Scan reads it
// back as a value, and the body's length is what it writes.
func TestAddBase64(t *testing.T) {
	data := bytes.Repeat([]byte{0, 1, 2, 250}, 3000)
	var f Form
	f.Add("model", "m")
	f.AddBase64("ref", "data:audio/wav;base64,", data)
	f.AddBase64("file_base64", "", data[:5])
	b, ct, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	flat := b.Flat()
	if int64(len(flat)) != b.Len() {
		t.Errorf("length %d, writes %d", b.Len(), len(flat))
	}
	parts, err := Scan(nil, ct, flat, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 3 || parts[1].File() || string(parts[1].Value) != "data:audio/wav;base64,"+base64.StdEncoding.EncodeToString(data) ||
		string(parts[2].Value) != base64.StdEncoding.EncodeToString(data[:5]) {
		t.Errorf("%d parts: %+v", len(parts), parts)
	}
}
