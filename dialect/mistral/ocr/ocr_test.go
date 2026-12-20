package ocr

import (
	"errors"
	"fmt"
	"testing"
)

func TestWindow(t *testing.T) {
	for _, c := range []struct {
		pages string
		err   error
	}{{"[3,4]", nil}, {"[0,2]", ErrInvalid}, {"[1,1]", ErrInvalid}, {"[-1]", ErrInvalid}, {"[null]", ErrInvalid}, {"[]", ErrInvalid}, {"[0,1,2]", ErrLimit}} {
		raw := fmt.Sprintf(`{"model":"mineru","pages":%s,"document":{"type":"document_url","document_url":"data:application/pdf;base64,JVBERi0="}}`, c.pages)
		in, err := Decode([]byte(raw), 2)
		if !errors.Is(err, c.err) || err == nil && (in.Start != 3 || in.End != 4) {
			t.Fatal(c, err)
		}
	}
	for _, s := range []string{"https://example.org", "data:image/jpeg;base64,JVBERi0=", "data:application/pdf;base64,AA=="} {
		if _, err := Decode([]byte(fmt.Sprintf(`{"model":"m","document":{"type":"document_url","document_url":%q}}`, s)), 50); err == nil {
			t.Fatal(s)
		}
	}
}
