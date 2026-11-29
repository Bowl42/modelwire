package responses

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

func assemble(stream string) (*dialect.RawResponse, error) {
	return Responses.AssembleRaw(Responses.NewRawStream(strings.NewReader(stream)))
}

// The body is the response object of the stream's terminal event, as written: response.completed's, or
// response.incomplete's; a stream without one has no body; response.failed is the stream's error.
func TestAssembledResponse(t *testing.T) {
	stream, err := os.ReadFile("testdata/stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(stream, []byte("event: response.completed"))
	last := stream[at:]
	want, _ := jsonscan.Find(bytes.TrimSpace(bytes.TrimPrefix(last[bytes.Index(last, []byte("data: ")):], []byte("data: "))), "response")
	r, err := assemble(string(stream))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.Body(), want) {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), want)
	}
	if string(r.Model()) != "gpt-6-sol" || r.Usage().OutputTokens != 89 {
		t.Errorf("model %s, usage %+v", r.Model(), r.Usage())
	}

	incomplete := `event: response.incomplete` + "\n" + `data: {"type":"response.incomplete","response":{"id":"r","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}` + "\n\n"
	r, err = assemble(string(stream[:at]) + incomplete)
	if err != nil || !bytes.Contains(r.Body(), []byte(`"status":"incomplete"`)) {
		t.Errorf("incomplete: %v", err)
	}
	if _, err := assemble(string(stream[:at])); !errors.Is(err, dialect.ErrTruncated) {
		t.Errorf("no terminal event: %v", err)
	}
	failed := `event: response.failed` + "\n" + `data: {"type":"response.failed","response":{"id":"r","object":"response","status":"failed","error":{"code":"server_error","message":"x"},"output":[]}}` + "\n\n"
	var ne *neutral.Error
	if _, err := assemble(string(stream[:at]) + failed); !errors.As(err, &ne) {
		t.Errorf("failed: %v", err)
	}
}
