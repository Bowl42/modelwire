package anthropic

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

func assemble(t *testing.T, stream string, opts ...dialect.ReadOption) (*dialect.RawResponse, error) {
	t.Helper()
	return Messages.AssembleRaw(Messages.NewRawStream(strings.NewReader(stream), opts...))
}

func frames(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		var h struct{ Type string }
		_ = json.Unmarshal([]byte(e), &h)
		b.WriteString("event: " + h.Type + "\ndata: " + e + "\n\n")
	}
	return b.String()
}

// A stream of the documented message assembles into the documented message, byte for byte (but for
// white space between members): the message_start message's members in their order, the blocks by their
// index with their deltas joined, message_delta's stop and usage merged into the start's.
func TestAssembledAsDocumented(t *testing.T) {
	stream, err := os.ReadFile("testdata/stream_response.sse")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("testdata/response.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := assemble(t, string(stream))
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, doc); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.Body(), want.Bytes()) {
		t.Errorf("assembled:\n%s\ndocumented:\n%s", r.Body(), want.Bytes())
	}
	if u := r.Usage(); u.InputTokens == 0 || u.OutputTokens != 85 || string(r.Model()) != "claude-opus-5-5" {
		t.Errorf("usage %+v, model %s", u, r.Model())
	}
}

const start = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":4},"later_member":{"a":1}}}`

// What the library does not know is kept as it came (a message's, a block's members; a server tool's
// blocks whole), citations are appended to their block, escapes stay as written, a delta of an unknown
// type adds nothing, and message_delta's members other than its delta and usage are set on the message.
func TestAssembledKeepsWhatItDoesNotKnow(t *testing.T) {
	r, err := assemble(t, frames(start,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"","later":true}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"café \"q\" "}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","url":"https://example.com","cited_text":"x"}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"👋"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"later_delta","later":"ignored"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"query\": \"x\\ny\"}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://example.com"}]}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"redacted_thinking","data":"EmwKAhgB"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null,"stop_details":{"type":"x"}},"usage":{"output_tokens":20,"input_tokens":null},"context_management":{"applied_edits":[]}}`,
		`{"type":"message_stop"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[` +
		`{"type":"text","text":"café \"q\" 👋","later":true,"citations":[{"type":"web_search_result_location","url":"https://example.com","cited_text":"x"}]},` +
		`{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query": "x\ny"}},` +
		`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","url":"https://example.com"}]},` +
		`{"type":"redacted_thinking","data":"EmwKAhgB"}],` +
		`"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":4},"later_member":{"a":1},` +
		`"stop_details":{"type":"x"},"context_management":{"applied_edits":[]}}`
	if string(r.Body()) != want {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), want)
	}
}

// A patch applies to the body, as to a whole answer read (ReadRawResponse): the model renamed and usage
// members added, while Model and Usage are what the stream said.
func TestAssembledPatched(t *testing.T) {
	stream, err := os.ReadFile("testdata/stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	r, err := assemble(t, string(stream), dialect.WithPatch(patch.New(patch.Model("gateway-model"))))
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Model()) != "claude-opus-5-5" || !bytes.Contains(r.Body(), []byte(`"model":"gateway-model"`)) {
		t.Errorf("model %s, body %s", r.Model(), r.Body())
	}
	if err := r.AddUsage(patch.Member{Name: "charge", Value: json.RawMessage(`1`)}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(r.Body(), []byte(`"output_tokens":89,"charge":1}`)) {
		t.Errorf("AddUsage: %s", r.Body())
	}
	if u := r.Usage(); u.OutputTokens != 89 || r.UsageStatus() != neutral.UsageReported {
		t.Errorf("usage %+v", u)
	}
}

// A stream cut before message_stop has no body; an error event is its error; a delta of a block never
// started is an error; a stream already read is refused.
func TestAssembledFails(t *testing.T) {
	stream, err := os.ReadFile("testdata/stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	cut := string(stream[:bytes.Index(stream, []byte("event: message_delta"))])
	if _, err := assemble(t, cut); !errors.Is(err, dialect.ErrTruncated) {
		t.Errorf("cut: %v", err)
	}
	failed, err := os.ReadFile("testdata/stream_error.sse")
	if err != nil {
		t.Fatal(err)
	}
	var ne *neutral.Error
	if _, err := assemble(t, frames(start)+string(failed)); !errors.As(err, &ne) || ne.Kind != neutral.ErrOverloaded {
		t.Errorf("error event: %v", err)
	}
	// the events after an error event are not assembled: the error is the stream's
	after := frames(start) + string(failed) + frames(`{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"x"}}`)
	if _, err := assemble(t, after); !errors.As(err, &ne) || ne.Kind != neutral.ErrOverloaded {
		t.Errorf("events after an error event: %v", err)
	}
	if _, err := assemble(t, frames(start, `{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"x"}}`,
		`{"type":"message_stop"}`)); err == nil || !strings.Contains(err.Error(), "before its start") {
		t.Errorf("a delta of no block: %v", err)
	}
	raw := Messages.NewRawStream(bytes.NewReader(stream))
	raw.Next()
	if _, err := Messages.AssembleRaw(raw); err == nil {
		t.Error("a stream read: no error")
	}
}

// BodyAssembler, given the events a caller frames, makes what AssembleRaw makes, and reports the error
// event when it is given.
func TestBodyAssembler(t *testing.T) {
	stream, err := os.ReadFile("testdata/stream_response.sse")
	if err != nil {
		t.Fatal(err)
	}
	want, err := assemble(t, string(stream))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Messages.NewBodyAssembler()
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range strings.Split(strings.TrimSpace(string(stream)), "\n\n") {
		name, data, _ := strings.Cut(block, "\ndata: ")
		// the caller's own bytes, reused for the next event: the assembler keeps what it needs
		buf := []byte(data)
		if err := b.Add(dialect.RawEvent{Name: strings.TrimPrefix(name, "event: "), Data: buf}); err != nil {
			t.Fatal(err)
		}
		for i := range buf {
			buf[i] = 'x'
		}
	}
	got, err := b.Response()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Body(), want.Body()) {
		t.Errorf("BodyAssembler:\n%s\nAssembleRaw:\n%s", got.Body(), want.Body())
	}
	b, _ = Messages.NewBodyAssembler()
	_ = b.Add(dialect.RawEvent{Name: "message_start", Data: []byte(start)})
	if _, err := b.Response(); !errors.Is(err, dialect.ErrTruncated) {
		t.Errorf("cut: %v", err)
	}
	var ne *neutral.Error
	if err := b.Add(dialect.RawEvent{Name: "error", Data: []byte(`{"type":"error","error":{"type":"api_error","message":"x"}}`)}); !errors.As(err, &ne) {
		t.Errorf("error event: %v", err)
	}
	if _, err := b.Response(); !errors.As(err, &ne) {
		t.Errorf("after an error event: %v", err)
	}
}

// A member named with other escapes is the same member: text and tool input are joined, and
// message_delta's stop reason and usage counts replace the start's, whatever the spelling of their keys,
// each written once with its first spelling.
func TestAssembledKeySpellings(t *testing.T) {
	r, err := assemble(t, frames(start,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"A"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","\u0074ext":"B"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"C"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"f","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_jso\u006e":":1}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_re\u0061son":"tool_use","stop_sequence":null},"usage":{"output_t\u006fkens":5}}`,
		`{"type":"message_stop"}`))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(r.Body(), []byte(`stop_re`)) != 1 || bytes.Count(r.Body(), []byte(`output_t`)) != 1 ||
		!bytes.Contains(r.Body(), []byte(`"stop_reason":"tool_use"`)) || !bytes.Contains(r.Body(), []byte(`"output_tokens":5`)) {
		t.Errorf("a member written twice, or under its later spelling: %s", r.Body())
	}
	var m struct {
		Content []struct {
			Text  string
			Input map[string]int
		}
	}
	if err := json.Unmarshal(r.Body(), &m); err != nil || len(m.Content) != 2 || m.Content[0].Text != "ABC" || m.Content[1].Input["x"] != 1 {
		t.Errorf("assembled %s (%v)", r.Body(), err)
	}
	if bytes.Contains(r.Body(), []byte(`\u0074ext`)) {
		t.Errorf("a second spelling of text written: %s", r.Body())
	}
}
