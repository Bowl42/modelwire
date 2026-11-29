package dialect_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/speech"
	"github.com/Bowl42/modelwire/neutral"
)

// A refusal reads as an invalid request naming each issue's code and path, in order, with the
// *IssueError as its cause: a request NewRequest refuses, and a stream DescribeStream refuses before any
// header.
func TestErrorOfIssueError(t *testing.T) {
	_, _, err := speech.Speech.NewRequest(context.Background(), &neutral.SpeechRequest{Model: "tts", Seed: new(int64)},
		dialect.WithBaseURL("https://api.openai.com/v1"))
	var ie *dialect.IssueError
	if !errors.As(err, &ie) {
		t.Fatalf("not refused: %v", err)
	}
	e := dialect.ErrorOf(err)
	want := "the request cannot be served as it is: "
	for i, is := range ie.Issues {
		if i > 0 {
			want += "; "
		}
		want += is.Code + " at " + is.Path
	}
	if e.Kind != neutral.ErrInvalidRequest || e.Status != http.StatusBadRequest || e.Message != want || e.Cause != ie {
		t.Errorf("%+v, want message %q", e, want)
	}
	h := http.Header{}
	if status, body := speech.Speech.EncodeError(h, e); status != http.StatusBadRequest || !bytes.Contains(body, []byte("field_required at text")) {
		t.Errorf("%d %s", status, body)
	}

	// the upstream sends mp3, the caller fixed opus: refused before any header
	up := speech.Speech.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"audio/mpeg"}},
		Body: io.NopCloser(bytes.NewReader([]byte{1, 2, 3}))}, dialect.ForRequest(&neutral.SpeechRequest{Stream: neutral.FramingRaw}))
	start, err := up.Start()
	if err != nil {
		t.Fatal(err)
	}
	_, err = speech.Speech.DescribeStream(&neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "opus"}, Stream: neutral.FramingRaw}, &start)
	e = dialect.ErrorOf(err)
	if e.Kind != neutral.ErrInvalidRequest || e.Status != http.StatusBadRequest || e.Message != "the request cannot be served as it is: output_format_mismatch at stream" {
		t.Errorf("%+v (%v)", e, err)
	}
}
