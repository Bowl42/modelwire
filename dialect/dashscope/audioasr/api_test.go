package audioasr

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// TestAPI drives the codec through its dialect.API: a stream read, described, written; a passthrough.
func TestAPI(t *testing.T) {
	stream := read(t, "stream_partial.txt")
	resp := func() *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(bytes.NewReader(stream))}
	}
	req := &neutral.TranscriptionRequest{Model: "m", Audio: neutral.Media{URL: "u"}, Stream: neutral.FramingEvents}
	s := AudioASR.ReadStream(resp(), dialect.ForRequest(req))
	start, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	d, err := AudioASR.DescribeStream(req, &start)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w := AudioASR.NewStreamWriter(&out, d, dialect.WithResponseLoss("response_field"))
	var acc neutral.TranscriptionAccumulator
	for s.Next() {
		if err := w.Write(s.Event()); err != nil {
			t.Fatal(err)
		}
		_ = acc.Add(s.Event())
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	want, _ := acc.Response()
	back := AudioASR.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(&out)})
	var acc2 neutral.TranscriptionAccumulator
	for back.Next() {
		_ = acc2.Add(back.Event())
	}
	if err := back.Err(); err != nil {
		t.Fatal(err)
	}
	got, _ := acc2.Response()
	if got.Text != want.Text || got.Text == "" {
		t.Errorf("%q, want %q", got.Text, want.Text)
	}

	raw := AudioASR.ReadRaw(resp(), dialect.ForRequest(req))
	texts := 0
	for raw.Next() {
		texts += raw.Facts().Texts
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	if texts == 0 {
		t.Error("no text spans")
	}
}
