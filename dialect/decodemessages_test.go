package dialect_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/responses"
	"github.com/Bowl42/modelwire/neutral"
)

// whole decodes a request body through Inbound, as a server would.
func whole(t *testing.T, api *dialect.Chat, path string, body []byte) *neutral.Request {
	t.Helper()
	in, err := api.Inbound(httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	r, err := in.Decode()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// list is the members of a JSON array, each its own bytes.
func list(t *testing.T, raw json.RawMessage) [][]byte {
	t.Helper()
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	out := make([][]byte, len(items))
	for i := range items {
		out[i] = items[i]
	}
	return out
}

// Messages given one by one decode to what a request holding them decodes to, with the index of the
// raw each part came from.
func TestDecodeMessagesAsInARequest(t *testing.T) {
	const messages = `[
		{"role":"user","content":"Read the file."},
		{"role":"assistant","content":[
			{"type":"thinking","thinking":"I will read it.","signature":"sig1"},
			{"type":"text","text":"Reading."},
			{"type":"tool_use","id":"toolu_1","name":"read","input":{"path":"a.txt"}}]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"toolu_1","is_error":true,"content":[{"type":"text","text":"not found"}]},
			{"type":"text","text":"Try b.txt."}]},
		{"role":"assistant","content":[{"type":"text","text":"Done."}]}]`
	body := []byte(`{"model":"claude-x","max_tokens":100,"messages":` + messages + `}`)
	r := whole(t, anthropic.Messages, "/v1/messages", body)
	m, err := anthropic.Messages.DecodeMessages(list(t, json.RawMessage(messages)))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.Messages, r.Messages) || m.System != nil {
		t.Fatalf("messages:\n%+v\nrequest:\n%+v", m.Messages, r.Messages)
	}
	// the user message with a tool result splits in two, both from raw 2
	if want := [][]int{{0}, {1, 1, 1}, {2}, {2}, {3}}; !reflect.DeepEqual(m.From, want) {
		t.Errorf("from %v, want %v", m.From, want)
	}
	for i, msg := range m.Messages {
		if len(m.From[i]) != len(msg.Parts) {
			t.Fatalf("message %d: %d parts, from %v", i, len(msg.Parts), m.From[i])
		}
	}
	if tr := m.Messages[2].Parts[0].ToolResult; m.Messages[2].Role != neutral.RoleTool || !tr.IsError || tr.CallID != "toolu_1" {
		t.Errorf("tool result %+v", m.Messages[2])
	}

	const items = `[
		{"type":"message","role":"developer","content":"Be brief."},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"Run it."}]},
		{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Plan."}],"encrypted_content":"enc"},
		{"type":"function_call","id":"fc_1","call_id":"call_1","name":"run","arguments":"{\"x\":1}"},
		{"type":"function_call_output","call_id":"call_1","output":"ok"},
		{"type":"custom_tool_call","id":"ctc_1","call_id":"call_2","name":"patch","input":"*** Begin"},
		{"type":"custom_tool_call_output","call_id":"call_2","output":"applied"},
		{"type":"message","role":"assistant","id":"msg_1","content":[{"type":"output_text","text":"Ran.","annotations":[]}]},
		{"role":"assistant","content":"No id."}]`
	body = []byte(`{"model":"gpt-x","input":` + items + `}`)
	r = whole(t, responses.Responses, "/v1/responses", body)
	m, err = responses.Responses.DecodeMessages(list(t, json.RawMessage(items)))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.System, r.System) || !reflect.DeepEqual(m.Messages, r.Messages) {
		t.Fatalf("system %+v messages:\n%+v\nrequest %+v:\n%+v", m.System, m.Messages, r.System, r.Messages)
	}
	if !reflect.DeepEqual(m.SystemFrom, []int{0}) {
		t.Errorf("system from %v", m.SystemFrom)
	}
	// the reasoning and the call join one assistant message; the outputs a tool message; each part
	// knows its item
	for i, msg := range m.Messages {
		if len(m.From[i]) != len(msg.Parts) {
			t.Fatalf("message %d: %d parts, from %v", i, len(msg.Parts), m.From[i])
		}
	}
	if want := [][]int{{1}, {2, 3}, {4}, {5}, {6}, {7, 8}}; !reflect.DeepEqual(m.From, want) {
		t.Errorf("from %v, want %v", m.From, want)
	}
	if p := m.Messages[1].Parts[0]; p.Reasoning == nil || p.Reasoning.Encrypted != "enc" || p.ID != "rs_1" {
		t.Errorf("reasoning %+v", p)
	}

	// more branches: two leading system items, an opaque item after a tool output (a tool message's), a
	// later developer item (a system message), an empty user message
	const more = `[
		{"type":"message","role":"system","content":[{"type":"input_text","text":"A."},{"type":"input_text","text":"B."}]},
		{"type":"message","role":"developer","content":"C."},
		{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":"x"},
		{"type":"some_future_item","id":"x_1","data":{"a":[1,2]}},
		{"type":"message","role":"developer","content":"Later."},
		{"type":"message","role":"user","content":[]}]`
	body = []byte(`{"model":"gpt-x","input":` + more + `}`)
	r = whole(t, responses.Responses, "/v1/responses", body)
	lines := list(t, json.RawMessage(more))
	for i := range lines {
		lines[i] = append(lines[i], '\r', '\n') // a line as read, with its end
	}
	m, err = responses.Responses.DecodeMessages(lines)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.System, r.System) || !reflect.DeepEqual(m.Messages, r.Messages) {
		t.Fatalf("system %+v messages:\n%+v\nrequest %+v:\n%+v", m.System, m.Messages, r.System, r.Messages)
	}
	if !reflect.DeepEqual(m.SystemFrom, []int{0, 0, 1}) || !reflect.DeepEqual(m.From, [][]int{{2}, {3, 4}, {5}, {}}) {
		t.Errorf("system from %v, from %v", m.SystemFrom, m.From)
	}

	// as a request: bounded, malformed input named by its index (nested too, and after the value), and
	// a dialect that does not do it says so
	for _, bad := range []string{`{`, `{"role":"user","content":"hi","x":bogus}`, `{"role":"user","content":"hi"} more`} {
		if _, err := anthropic.Messages.DecodeMessages([][]byte{[]byte(`{"role":"user","content":"a"}`), []byte(bad)}); err == nil {
			t.Errorf("malformed message accepted: %s", bad)
		}
	}
	if _, err := responses.Responses.DecodeMessages([][]byte{[]byte(`{"type":"x","a":[1,,2]}`)}); err == nil {
		t.Error("malformed item accepted")
	}
	if _, err := anthropic.Messages.DecodeMessages([][]byte{make([]byte, dialect.DefaultMaxBody+1)}); err == nil {
		t.Error("over the bound")
	}
	if _, err := chat.Completions.DecodeMessages([][]byte{[]byte(`{}`)}); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("unsupported: %v", err)
	}
}

// A transcript's assistant turn written one content block to a line, each line the response with the
// turn's id, merges to the response written whole.
func TestMergeTranscriptLines(t *testing.T) {
	line := func(content, stop string) []byte {
		return []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[` + content +
			`],"stop_reason":` + stop + `,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":5}}`)
	}
	blocks := []string{
		`{"type":"thinking","thinking":"Hmm.","signature":"sig"}`,
		`{"type":"text","text":"Calling."}`,
		`{"type":"tool_use","id":"toolu_1","name":"read","input":{"path":"a"}}`,
	}
	var pieces []*neutral.Response
	for i, b := range blocks {
		stop := "null"
		if i == len(blocks)-1 {
			stop = `"tool_use"`
		}
		r, err := anthropic.Messages.DecodeResponse(nil, line(b, stop))
		if err != nil {
			t.Fatal(err)
		}
		pieces = append(pieces, r)
	}
	all, err := anthropic.Messages.DecodeResponse(nil, line(blocks[0]+","+blocks[1]+","+blocks[2], `"tool_use"`))
	if err != nil {
		t.Fatal(err)
	}
	got := neutral.MergeResponses(pieces...)
	if !reflect.DeepEqual(got.Parts, all.Parts) || got.StopReason != all.StopReason || got.ID != all.ID ||
		!reflect.DeepEqual(got.Usage, all.Usage) {
		t.Errorf("merged %+v\nwhole %+v", got, all)
	}
}

// A list read in pieces: an item without an id is grouped by its position in the whole list, and a
// piece past the start has no leading system items.
func TestDecodeMessagesWithItemOffset(t *testing.T) {
	const items = `[
		{"type":"message","role":"developer","content":"Be brief."},
		{"role":"assistant","content":"First."},
		{"type":"message","role":"user","content":"Go on."},
		{"type":"message","role":"developer","content":"Now terse."},
		{"role":"assistant","content":"Second."}]`
	all := list(t, json.RawMessage(items))
	whole, err := responses.Responses.DecodeMessages(all)
	if err != nil {
		t.Fatal(err)
	}
	head, err := responses.Responses.DecodeMessages(all[:3])
	if err != nil {
		t.Fatal(err)
	}
	tail, err := responses.Responses.DecodeMessages(all[3:], dialect.WithItemOffset(3, len(head.Messages)))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(head.System, whole.System) || !reflect.DeepEqual(append(head.Messages, tail.Messages...), whole.Messages) {
		t.Errorf("pieces %+v %+v\nwhole %+v", head.Messages, tail.Messages, whole.Messages)
	}
	if g := tail.Messages[1].Parts[0].Group; g != "input_4" || tail.System != nil || tail.Messages[0].Role != neutral.RoleSystem {
		t.Errorf("tail %+v group %q", tail, g)
	}
	if !reflect.DeepEqual(tail.From, [][]int{{0}, {1}}) {
		t.Errorf("from %v", tail.From)
	}
	// split inside the leading system items: no message before, so they go on being System
	const system = `[
		{"type":"message","role":"developer","content":"A."},
		{"type":"message","role":"developer","content":"B."},
		{"type":"message","role":"user","content":"Hi."}]`
	all = list(t, json.RawMessage(system))
	whole, _ = responses.Responses.DecodeMessages(all)
	head, _ = responses.Responses.DecodeMessages(all[:1])
	tail, err = responses.Responses.DecodeMessages(all[1:], dialect.WithItemOffset(1, len(head.Messages)))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(append(head.System, tail.System...), whole.System) || !reflect.DeepEqual(tail.Messages, whole.Messages) {
		t.Errorf("system split: %+v %+v\nwhole %+v", head, tail, whole)
	}
	// a negative position is the start
	if m, err := responses.Responses.DecodeMessages(all, dialect.WithItemOffset(-5, -1)); err != nil || !reflect.DeepEqual(m, whole) {
		t.Errorf("negative: %+v %v", m, err)
	}
}

// Messages render as a request's messages list holds them, after the checks its messages get: what
// DecodeMessages read comes back; an issue about them refuses them; the request's own fields are not
// asked for.
func TestEncodeMessages(t *testing.T) {
	const messages = `[
		{"role":"user","content":[{"type":"text","text":"Look."},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"read","input":{"path":"a"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"},{"type":"text","text":"Next."}]}]`
	in := list(t, json.RawMessage(messages))
	m, err := anthropic.Messages.DecodeMessages(in)
	if err != nil {
		t.Fatal(err)
	}
	out, notes, err := anthropic.Messages.EncodeMessages(m.Messages)
	if err != nil || len(notes) != 0 {
		t.Fatal(err, notes)
	}
	if len(out) != len(in) {
		t.Fatalf("%d messages, want %d", len(out), len(in))
	}
	for i := range in {
		var a, b any
		_ = json.Unmarshal(in[i], &a)
		_ = json.Unmarshal(out[i], &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%d: %s\nwant %s", i, out[i], in[i])
		}
	}
	free := neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall,
		ToolCall: &neutral.ToolCall{ID: "c1", Name: "patch", Arguments: []byte(`"x"`), Freeform: true}}}}
	var ie *dialect.IssueError
	if _, _, err := anthropic.Messages.EncodeMessages([]neutral.Message{free}); !errors.As(err, &ie) || len(ie.Issues) == 0 || ie.Issues[0].Path != "messages[0].parts[0]" {
		t.Errorf("refused: %v", err)
	}
	// a namespace the Messages API has no place for refuses them too, as in NewRequest
	ns := neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall,
		ToolCall: &neutral.ToolCall{ID: "c1", Name: "f", Namespace: "crm", Arguments: []byte(`{}`)}}}}
	if _, _, err := anthropic.Messages.EncodeMessages([]neutral.Message{ns}); !errors.As(err, &ie) {
		t.Errorf("namespace: %v", err)
	}
	if _, _, err := responses.Responses.EncodeMessages(m.Messages); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("unsupported: %v", err)
	}
}
