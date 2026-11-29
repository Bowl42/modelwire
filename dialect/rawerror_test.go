package dialect_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/minimax/chat"
	"github.com/Bowl42/modelwire/neutral"
)

// failingReader yields its bytes, then an error.
type failingReader struct{ r io.Reader }

var errCut = errors.New("connection reset")

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, errCut
	}
	return n, err
}

// Every dialect's error reading keeps the error body as it came, whatever its media type: whole within
// the bound (DecodeError aliasing the caller's bytes), its head past it or when the read fails, marked
// truncated, with the cause.
func TestErrorRaw(t *testing.T) {
	bodies := []struct{ ctype, body string }{
		{"application/json", `{"error":{"message":"bad","type":"invalid_request_error"},"code":7}`},
		{"text/plain", "upstream connect error or disconnect/reset before headers"},
		{"text/html", "<html><body><h1>502 Bad Gateway</h1></body></html>"},
	}
	names := dialect.Names()
	if len(names) < 50 {
		t.Fatalf("only %d dialects registered", len(names))
	}
	for _, name := range names {
		d, err := dialect.Lookup[dialect.Dialect](name)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bodies {
			for _, cl := range []int64{int64(len(b.body)), -1} {
				resp := &http.Response{StatusCode: 502, ContentLength: cl, Header: http.Header{"Content-Type": {b.ctype}},
					Body: io.NopCloser(strings.NewReader(b.body))}
				e := d.ReadError(resp)
				if string(e.Raw) != b.body || e.RawTruncated || e.Status != 502 {
					t.Errorf("%s %s (length %d): Raw %q truncated %v status %d", name, b.ctype, cl, e.Raw, e.RawTruncated, e.Status)
				}
			}
			held := []byte(b.body)
			if e := d.DecodeError(400, http.Header{}, held); len(e.Raw) != len(held) || &e.Raw[0] != &held[0] || e.RawTruncated {
				t.Errorf("%s %s: DecodeError's Raw is not the caller's bytes", name, b.ctype)
			}
		}

		// over the bound: the head, as many bytes as the bound, told by Content-Length and by reading alike
		body := strings.Repeat("x", 100)
		for _, cl := range []int64{100, -1} {
			e := d.ReadError(&http.Response{StatusCode: 500, ContentLength: cl, Header: http.Header{},
				Body: io.NopCloser(strings.NewReader(body))}, dialect.WithMaxBody(40))
			if string(e.Raw) != body[:40] || !e.RawTruncated || !errors.Is(e, dialect.ErrBodyTooLarge) || e.Kind != neutral.ErrServer {
				t.Errorf("%s over the bound (length %d): Raw %q truncated %v cause %v", name, cl, e.Raw, e.RawTruncated, e.Cause)
			}
		}
		// a failed read: what was read, truncated, the read's error as the cause
		for _, cl := range []int64{100, -1} {
			e := d.ReadError(&http.Response{StatusCode: 503, ContentLength: cl, Header: http.Header{},
				Body: io.NopCloser(&failingReader{strings.NewReader(body[:30])})})
			if string(e.Raw) != body[:30] || !e.RawTruncated || e.Cause == nil || e.Kind != neutral.ErrOverloaded {
				t.Errorf("%s failed read (length %d): Raw %q truncated %v cause %v", name, cl, e.Raw, e.RawTruncated, e.Cause)
			}
		}
	}
}

// An error a 2xx answer reports (MiniMax's base_resp) keeps that body as its Raw, through ReadResponse.
func TestErrorRawOfSuccessfulAnswer(t *testing.T) {
	body := `{"base_resp":{"status_code":1008,"status_msg":"insufficient balance"}}`
	_, err := chat.Completions.ReadResponse(&http.Response{StatusCode: 200, ContentLength: int64(len(body)),
		Header: http.Header{}, Body: io.NopCloser(bytes.NewReader([]byte(body)))})
	var ne *neutral.Error
	if !errors.As(err, &ne) || string(ne.Raw) != body || ne.RawTruncated {
		t.Fatalf("%v: %+v", err, ne)
	}
}
