package transcriptions_test

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
)

// The passthrough of the documented stream: every delta's text spanned, the final usage, nothing patched.
func TestRawStream(t *testing.T) {
	body, err := os.ReadFile("testdata/stream_openai.sse")
	if err != nil {
		t.Fatal(err)
	}
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(bytes.NewReader(body))}
	rs := transcriptions.Transcriptions.ReadRaw(resp)
	var out bytes.Buffer
	w := transcriptions.Transcriptions.NewRawWriter(&out)
	texts := 0
	for rs.Next() {
		texts += rs.Facts().Texts
		if err := w.Write(rs.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	if u := rs.Usage(); u.InputTokens != 14 || u.OutputTokens != 45 {
		t.Errorf("usage %+v", u)
	}
	if texts != 31 || out.String() != string(body) {
		t.Errorf("%d texts; written\n%s", texts, out.String())
	}
}
