package dialect_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/responses"
	"github.com/Bowl42/modelwire/neutral"
)

// frame is one SSE event of a fixture: its name, its data, and its bytes.
type frame struct {
	name, data, raw string
}

// frames splits an SSE fixture into its events (it has no comments and one data line each).
func frames(t *testing.T, path string) []frame {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []frame
	for _, block := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		f := frame{raw: block + "\n\n"}
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "event:"); ok {
				f.name = strings.TrimSpace(v)
			} else if v, ok := strings.CutPrefix(line, "data:"); ok {
				f.data = strings.TrimPrefix(v, " ")
			}
		}
		out = append(out, f)
	}
	return out
}

// rendered is the events as JSON, one each: a copy that outlives the reader's buffers.
func rendered(t *testing.T, evs []neutral.Event) []string {
	t.Helper()
	out := make([]string, len(evs))
	for i, e := range evs {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = string(b)
	}
	return out
}

// Events handed over one at a time decode to what ReadStream yields for the same events in SSE, whole or
// cut short at any point: the same events, then the same error.
func TestEventDecoderAsReadStream(t *testing.T) {
	// a failed response: its error, usage and end come of one event; only the error is yielded
	failed := []frame{
		{name: "response.created", data: `{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"gpt-x","output":[]}}`},
		{name: "response.failed", data: `{"type":"response.failed","sequence_number":1,"response":{"id":"resp_1","object":"response","status":"failed","model":"gpt-x","output":[],` +
			`"error":{"code":"server_error","message":"The model failed."},"usage":{"input_tokens":5,"output_tokens":0,"total_tokens":5}}}`},
	}
	for i := range failed {
		failed[i].raw = "event: " + failed[i].name + "\ndata: " + failed[i].data + "\n\n"
	}
	for _, c := range []struct {
		api  *dialect.Chat
		file string
		fs   []frame
	}{
		{anthropic.Messages, "anthropic/testdata/stream.sse", nil},
		{anthropic.Messages, "anthropic/testdata/stream_error.sse", nil},
		{responses.Responses, "openai/responses/testdata/stream.sse", nil},
		{responses.Responses, "response.failed", failed},
	} {
		fs := c.fs
		if fs == nil {
			fs = frames(t, c.file)
		}
		for cut := 0; cut <= len(fs); cut++ {
			var body strings.Builder
			for _, f := range fs[:cut] {
				body.WriteString(f.raw)
			}
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader(body.String()))}
			s := c.api.ReadStream(resp)
			var want []string
			for s.Next() {
				want = append(want, rendered(t, []neutral.Event{s.Event()})...)
			}
			wantErr := s.Err()
			s.Close()

			d, err := c.api.NewEventDecoder()
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			var gotErr error
			for _, f := range fs[:cut] {
				evs, err := d.Feed(f.name, []byte(f.data))
				got = append(got, rendered(t, evs)...)
				if err != nil {
					gotErr = err
					break
				}
			}
			if gotErr == nil {
				gotErr = d.End()
			}
			if c.file == "response.failed" && cut == len(fs) && (len(got) == 0 || !strings.Contains(got[len(got)-1], `"type":"error"`)) {
				t.Errorf("failed: %v", got)
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("%s cut at %d:\n got %s\nwant %s", c.file, cut, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if (gotErr == nil) != (wantErr == nil) || gotErr != nil && gotErr.Error() != wantErr.Error() {
				t.Errorf("%s cut at %d: error %v, want %v", c.file, cut, gotErr, wantErr)
			}
			if cut < len(fs) && c.file != "anthropic/testdata/stream_error.sse" && c.file != "response.failed" && !errors.Is(gotErr, dialect.ErrTruncated) {
				t.Errorf("%s cut at %d: %v is not a truncation", c.file, cut, gotErr)
			}
		}
	}
}

// The data is bounded as a stream's event is; after the end nothing more is taken; a dialect that does
// not decode so says so.
func TestEventDecoderBounds(t *testing.T) {
	d, err := anthropic.Messages.NewEventDecoder(dialect.WithMaxEvent(64))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Feed("", bytes.Repeat([]byte(" "), 65)); !errors.Is(err, dialect.ErrEventTooLarge) {
		t.Errorf("over the bound: %v", err)
	}
	if err := d.End(); !errors.Is(err, dialect.ErrEventTooLarge) {
		t.Errorf("end after an error: %v", err)
	}
	d, _ = anthropic.Messages.NewEventDecoder()
	for _, ev := range []string{`{"type":"message_start","message":{"id":"m","model":"x","usage":{"input_tokens":1}}}`, `{"type":"message_stop"}`} {
		if _, err := d.Feed("", []byte(ev)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Feed("", []byte(`{"type":"ping"}`)); !errors.Is(err, io.EOF) {
		t.Errorf("after the end: %v", err)
	}
	if err := d.End(); err != nil {
		t.Errorf("end: %v", err)
	}
	// an error event: returned, with its error, which ends the stream
	d, _ = anthropic.Messages.NewEventDecoder()
	evs, err := d.Feed("error", []byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))
	var ne *neutral.Error
	if len(evs) != 1 || evs[0].Type != neutral.EventError || !errors.As(err, &ne) || ne.Kind != neutral.ErrOverloaded || ne.Raw == nil {
		t.Errorf("error event: %+v %v", evs, err)
	}
	if _, again := d.Feed("", []byte(`{"type":"ping"}`)); again != err || d.End() != err {
		t.Errorf("after the error: %v", again)
	}
	if _, err := chat.Completions.NewEventDecoder(); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("unsupported: %v", err)
	}
}
