package openrouter_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	_ "github.com/Bowl42/modelwire/dialect/all"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/responses"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/dialect/openrouter"
	"github.com/Bowl42/modelwire/patch"
)

// A relayed stream loses OpenRouter's marks, and only them; ids map the same way every time.
func TestUnstamp(t *testing.T) {
	a, err := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	in := `data: {"id":"gen-17","provider":"Azure","model":"m","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null,"native_finish_reason":null}]}` + "\n\n" +
		`data: {"id":"gen-17","provider":"Azure","model":"m","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop","native_finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4,"cost":0.1,"is_byok":false}}` + "\n\ndata: [DONE]\n\n"
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(in))}
	raw := a.ReadRaw(resp, dialect.WithPatch(patch.New(openrouter.Unstamp(), patch.ID(openrouter.IDs{Prefix: "chatcmpl-"}))))
	var out bytes.Buffer
	w := a.NewRawWriter(&out)
	for raw.Next() {
		_ = w.Write(raw.Event())
	}
	var cost string
	if u := raw.Usage(); u.Cost != nil {
		cost = u.Cost.Amount
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, gone := range []string{"provider", "native_finish_reason", "is_byok", "cost", "gen-"} {
		if strings.Contains(s, gone) {
			t.Errorf("%s left in\n%s", gone, s)
		}
	}
	if strings.Count(s, `"id":"chatcmpl-17"`) != 2 || !strings.Contains(s, `"content":"Hi"`) {
		t.Errorf("%s", s)
	}
	if cost != "0.1" { // the facts are read before the patch: billing still sees the charge
		t.Errorf("usage cost in the facts: %v", cost)
	}
	for id, want := range map[string]string{"msg_bdrk_01A": "msg_01A", "toolu_bdrk_9": "toolu_9", "rs_tmp_x": "rs_x", "fc_tmp_cawpoqzocd": "fc_cawpoqzocd",
		"msg_01A": "msg_01A", "gen-9": "chatcmpl-9", "Ab_bdrk_1": "Ab_bdrk_1"} {
		if got := string(openrouter.IDs{Prefix: "chatcmpl-"}.Map(nil, []byte(id))); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
}

// stamped is a body or stream with the provider stamp at the places P (before another member) and Q
// (after one) mark: its text as OpenRouter relays it (stamped) and without the stamp (want).
func stamped(s string) (in, want string) {
	r := strings.NewReplacer("{P}", `"provider":"Up",`, "{Q}", `,"provider":"Up"`)
	return r.Replace(s), strings.NewReplacer("{P}", "", "{Q}", "").Replace(s)
}

// rawAPI is a dialect API forwarding raw streams and patching bodies.
type rawAPI interface {
	ReadRaw(resp *http.Response, opts ...dialect.ReadOption) *dialect.RawStream
	NewRawWriter(w io.Writer) *dialect.RawWriter
	patch.Bodies
}

// forward passes a stream through the API, patched by p (nil: as it came).
func forward(t *testing.T, a rawAPI, stream string, p *patch.Patch) string {
	t.Helper()
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))}
	raw := a.ReadRaw(resp, dialect.WithPatch(p))
	defer raw.Close()
	var out bytes.Buffer
	w := a.NewRawWriter(&out)
	for raw.Next() {
		if err := w.Write(raw.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// The stamp goes from every place OpenRouter puts it, in each dialect it answers in with stream events:
// the top level of a body and of each event (an Anthropic or Responses event as well as a Chat
// Completions chunk or a transcription event), and the response object an event wraps. Nothing else
// changes.
func TestUnstampEverywhere(t *testing.T) {
	for _, c := range []struct {
		name, body, stream string
		api                rawAPI
	}{{
		name: "chat completions", api: chat.Completions,
		body: `{"id":"gen-1",{P}"object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}{Q}}`,
		stream: `data: {{P}"id":"gen-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}` + "\n\n" +
			`data: {"id":"gen-1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}{Q}}` + "\n\ndata: [DONE]\n\n",
	}, {
		name: "anthropic messages", api: anthropic.Messages,
		body: `{{P}"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"Hi"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}{Q}}`,
		stream: "event: message_start\n" + `data: {"type":"message_start",{P}"message":{{P}"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n" +
			"event: ping\n" + `data: {"type":"ping"{Q}}` + "\n\n" +
			"event: content_block_start\n" + `data: {{P}"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,{P}"delta":{"type":"text_delta","text":"Hi"}}` + "\n\n" +
			"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":0{Q}}` + "\n\n" +
			"event: message_delta\n" + `data: {"type":"message_delta",{P}"delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}` + "\n\n" +
			"event: message_stop\n" + `data: {"type":"message_stop"{Q}}` + "\n\n",
	}, {
		name: "responses", api: responses.Responses,
		body: `{{P}"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"m","output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`,
		stream: "event: response.created\n" + `data: {"type":"response.created",{P}"sequence_number":0,"response":{"id":"resp_1","object":"response","created_at":1,"status":"in_progress","model":"m","output":[]{Q}}}` + "\n\n" +
			"event: response.output_item.added\n" + `data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"message","id":"msg_1","status":"in_progress","role":"assistant","content":[]}{Q}}` + "\n\n" +
			"event: response.output_text.delta\n" + `data: {{P}"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hi"}` + "\n\n" +
			"event: response.output_item.done\n" + `data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[]}]}{Q}}` + "\n\n" +
			"event: response.completed\n" + `data: {"type":"response.completed","sequence_number":4,{P}"response":{{P}"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"m","output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n",
	}, {
		name: "transcriptions", api: transcriptions.Transcriptions,
		body: `{"text":"Hi",{P}"usage":{"type":"tokens","input_tokens":1,"output_tokens":1,"total_tokens":2}}`,
		stream: `data: {{P}"type":"transcript.text.delta","delta":"Hi"}` + "\n\n" +
			`data: {"type":"transcript.text.done","text":"Hi","usage":{"type":"tokens","input_tokens":1,"output_tokens":1,"total_tokens":2}{Q}}` + "\n\n",
	}} {
		t.Run(c.name, func(t *testing.T) {
			p := patch.New(openrouter.Unstamp())
			in, want := stamped(c.body)
			got, err := p.Body(c.api, nil, []byte(in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Errorf("body:\n%s\nwant\n%s", got, want)
			}
			in, want = stamped(c.stream)
			if got, want := forward(t, c.api, in, p), forward(t, c.api, want, nil); got != want {
				t.Errorf("stream:\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// A patch of kind event edits each event's own top-level object, whatever it wraps, and with the
// edits of the object's own kind where it is of another (a Chat Completions chunk is the response):
// those first, then the event's. Bodies are not events.
func TestEventKind(t *testing.T) {
	p := patch.New(patch.Set(patch.Event, "relay", []byte(`"gw"`)), patch.Rename(patch.Event, "seq", "n"),
		patch.Set(patch.Response, "relay", []byte(`"resp"`)), patch.Set(patch.Response, "tier", []byte(`1`)),
		patch.Delete(patch.Response, "seq"))
	in := "event: message_start\n" + `data: {"type":"message_start","seq":1,"message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}` + "\n\n" +
		"event: message_delta\n" + `data: {"type":"message_delta","seq":2,"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	want := "event: message_start\n" + `data: {"type":"message_start","n":1,"message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":1,"output_tokens":1},"relay":"resp","tier":1},"relay":"gw"}` + "\n\n" +
		"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"},"relay":"gw"}` + "\n\n" +
		"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1},"relay":"gw","tier":1}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop","relay":"gw"}` + "\n\n"
	if got := forward(t, anthropic.Messages, in, p); got != forward(t, anthropic.Messages, want, nil) {
		t.Errorf("stream:\n%s\nwant\n%s", got, want)
	}
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"seq":1}`
	got, err := p.Body(anthropic.Messages, nil, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"relay":"resp","tier":1}`; string(got) != want {
		t.Errorf("body: %s, want %s", got, want)
	}
}
