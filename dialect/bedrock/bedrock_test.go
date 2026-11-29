package bedrock

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/eventstream"
	"github.com/Bowl42/modelwire/neutral"
)

// The simple Converse request and response are the samples of the Converse API reference; the others
// follow the shapes the API reference and the user guide (prompt caching, tool use) document.

func codec(t *testing.T, name string) wire.Codec {
	t.Helper()
	c, err := wire.CodecOf[wire.Codec](name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConverseRequestSimple(t *testing.T) {
	c := codec(t, ConverseName)
	w := &wire.Inbound{Path: "model/anthropic.claude-3-sonnet-20240229-v1:0/converse",
		Body: dialecttest.Read(t, "testdata/converse_request_simple.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, nil)
	if r.Model != "anthropic.claude-3-sonnet-20240229-v1:0" || r.Stream || *r.MaxOutputTokens != 1000 || *r.Temperature != 0.5 {
		t.Errorf("request %+v", r)
	}
	if len(r.System) != 1 || r.System[0].Text != "You are an economist with access to lots of data" {
		t.Errorf("system %+v", r.System)
	}
}

func TestConverseRequestTools(t *testing.T) {
	c := codec(t, ConverseName)
	w := &wire.Inbound{Path: "/model/us.anthropic.claude-sonnet-4-5-20250929-v1:0/converse-stream",
		Body: dialecttest.Read(t, "testdata/converse_request_tools.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, nil)
	if !r.Stream || r.ServiceMode != "priority" || r.Metadata["project"] != "radio" {
		t.Errorf("stream %v mode %q metadata %v", r.Stream, r.ServiceMode, r.Metadata)
	}
	if len(r.System) != 1 || r.System[0].Cache == nil || r.System[0].Cache.TTL != "" {
		t.Errorf("system %+v", r.System)
	}
	var roles []string
	for _, m := range r.Messages {
		roles = append(roles, string(m.Role))
	}
	if strings.Join(roles, ",") != "user,assistant,tool,user" {
		t.Fatalf("roles %v", roles)
	}
	u := r.Messages[0].Parts
	if u[0].Type != neutral.PartImage || u[0].Media.MIMEType != "image/png" || len(u[0].Media.Data) == 0 {
		t.Errorf("image %+v", u[0])
	}
	if u[1].Type != neutral.PartDocument || u[1].Media.URL != "s3://amzn-s3-demo-bucket/report.pdf" || u[1].Media.Title != "Quarterly report" {
		t.Errorf("document %+v", u[1])
	}
	if u[2].Cache == nil || u[2].Cache.TTL != "1h" || u[3].Type != neutral.PartOpaque {
		t.Errorf("cache point or guardContent %+v %+v", u[2], u[3])
	}
	a := r.Messages[1].Parts
	if a[0].Type != neutral.PartReasoning || a[0].Signature != "EqoBCkgIARABGAIiQL" || a[0].Origin != ConverseName ||
		a[1].Reasoning.Encrypted != "RXhhbXBsZSByZWRhY3RlZA==" || a[2].ToolCall.Name != "top_song" {
		t.Errorf("assistant %+v", a)
	}
	tr := r.Messages[2].Parts
	if len(tr) != 2 || tr[0].ToolResult.Content[0].Text != `{"song":"Elemental Hotel","artist":"8 Storey Hike"}` || !tr[1].ToolResult.IsError {
		t.Errorf("tool results %+v", tr)
	}
	if len(r.Tools) != 1 || r.Tools[0].Cache == nil || r.ToolChoice.Mode != neutral.ToolAuto {
		t.Errorf("tools %+v choice %+v", r.Tools, r.ToolChoice)
	}
	if r.Output == nil || r.Output.Name != "song" || !json.Valid(r.Output.Schema) {
		t.Errorf("output %+v", r.Output)
	}
	x := r.Extra.Of(ConverseName)
	if x["additionalModelRequestFields"] == nil || x["performanceConfig"] == nil || x["additionalModelResponseFieldPaths"] == nil {
		t.Errorf("extra %v", x)
	}
	bedrocktest.NoAllocs(t, c, r, wire.EncodeOptions{})
}

func TestConversePath(t *testing.T) {
	c := codec(t, ConverseName)
	arn := "arn:aws:bedrock:us-east-1:111122223333:inference-profile/us.anthropic.claude-sonnet-4-5-20250929-v1:0"
	w, err := c.EncodeRequest(&neutral.Request{Model: arn, Messages: []neutral.Message{{Role: neutral.RoleUser,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}}, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if w.Path != "model/arn:aws:bedrock:us-east-1:111122223333:inference-profile%2Fus.anthropic.claude-sonnet-4-5-20250929-v1:0/converse" {
		t.Errorf("path %s", w.Path)
	}
	p, err := c.Peek(w.Inbound())
	if err != nil || p.Model != arn || p.Stream {
		t.Errorf("peek %+v %v", p, err)
	}
}

func TestConverseForeignParts(t *testing.T) {
	c := codec(t, ConverseName)
	req := &neutral.Request{Model: "m", Messages: []neutral.Message{{Role: neutral.RoleAssistant, Parts: []neutral.Part{
		{Type: neutral.PartReasoning, Origin: "anthropic.messages", Signature: "sig", Reasoning: &neutral.Reasoning{Text: "t"}},
		{Type: neutral.PartText, Text: "ok"},
	}}}, Thinking: &neutral.Thinking{Level: "high"}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	// the signature, the reasoning only Anthropic takes back, and the level (Converse has no thinking
	// control of its own: without a model's, the level goes)
	if len(d.Issues) != 3 || !dialecttest.Has(d, "messages[0].parts[0].signature", "foreign_signature") ||
		!dialecttest.Has(d, "messages[0].parts[0]", "part_reasoning") || !dialecttest.Has(d, "thinking", "") ||
		strings.Contains(string(w.Body.Flat()), "reasoningContent") || strings.Contains(string(w.Body.Flat()), "additionalModelRequestFields") {
		t.Errorf("issues %v body %s", d.Issues, w.Body.Flat())
	}
	if req.Messages[0].Parts[0].Signature != "sig" || req.Thinking == nil {
		t.Error("the request changed")
	}
}

func TestConverseResponses(t *testing.T) {
	c := codec(t, ConverseName)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/converse_response_simple.json"), nil)
	if r.StopReason != neutral.StopEnd || r.Usage.InputTokens != 30 || r.Usage.OutputTokens != 628 || r.Parts[0].Text != "<text generated by the model>" {
		t.Errorf("response %+v", r)
	}
	r = dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/converse_response_tools.json"), nil)
	u := r.Usage
	if u.InputTokens != 3512 || u.CacheReadTokens != 2000 || u.CacheWriteTokens["1h"] != 1000 || u.CacheWriteTokens["5m"] != 500 {
		t.Errorf("usage %+v", u)
	}
	if r.StopReason != neutral.StopToolCall || r.ServiceMode != "priority" || len(r.Parts) != 3 || r.Parts[2].ToolCall.ID != "tooluse_kZJMlvQmRJ6eAyJE5GIl7Q" {
		t.Errorf("response %+v", r)
	}
}

func TestErrors(t *testing.T) {
	for _, name := range []string{ConverseName, AnthropicMessagesName} {
		c := codec(t, name)
		e := c.DecodeError(&wire.Response{Status: 400, Headers: http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/"}},
			Body: []byte(`{"message":"Malformed input request, please reformat your input and try again."}`)})
		if e.Kind != neutral.ErrInvalidRequest || e.Type != "ValidationException" || !strings.HasPrefix(e.Message, "Malformed") || e.Origin != name {
			t.Errorf("%s: %+v", name, e)
		}
		if e := c.DecodeError(wire.JSONError(429, []byte(`{"message":"Too many requests, please wait before trying again."}`))); e.Kind != neutral.ErrRateLimit {
			t.Errorf("%s: %+v", name, e)
		}
		w := c.EncodeError(&neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down"})
		if w.Status != 429 || string(w.Body) != `{"message":"slow down"}` || w.Headers.Get("X-Amzn-Errortype") != "ThrottlingException" {
			t.Errorf("%s: %+v", name, w)
		}
	}
}

// ---------------------------------------------------------------- streams

// frames builds an event stream from lines of {"event": type, "payload": object}.
func converseFrames(t *testing.T, path string) [][]byte {
	t.Helper()
	var out [][]byte
	sc := bufio.NewScanner(bytes.NewReader(dialecttest.Read(t, path)))
	for sc.Scan() {
		var l struct {
			Event   string          `json:"event"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		b, err := eventstream.Encode(runtime.EventFrame(l.Event, l.Payload))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

// invokeFrames builds an InvokeModelWithResponseStream stream from lines of Messages API events.
func invokeFrames(t *testing.T, path string) [][]byte {
	t.Helper()
	var out [][]byte
	sc := bufio.NewScanner(bytes.NewReader(dialecttest.Read(t, path)))
	for sc.Scan() {
		payload := runtime.MustJSON(map[string]string{"bytes": base64.StdEncoding.EncodeToString(sc.Bytes()), "p": "abcdefghijklmnopqrstuvwxyzABCDEFGH"})
		b, err := eventstream.Encode(runtime.EventFrame("chunk", payload))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func exception(t *testing.T, typ, msg string) []byte {
	b, err := eventstream.Encode(eventstream.Message{Headers: []eventstream.Header{
		{Name: ":exception-type", Value: eventstream.StringValue(typ)},
		{Name: ":content-type", Value: eventstream.StringValue("application/json")},
		{Name: ":message-type", Value: eventstream.StringValue("exception")},
	}, Payload: runtime.MustJSON(map[string]string{"message": msg})})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// drain reads a stream to its end; it returns the events and the final error (nil at io.EOF).
func drain(d wire.EventDecoder[neutral.Event]) ([]neutral.Event, error) {
	var es []neutral.Event
	for {
		e, err := d.Next()
		if err == io.EOF {
			return es, nil
		}
		if err != nil {
			return es, err
		}
		es = append(es, e)
	}
}

func TestConverseStream(t *testing.T) {
	c := codec(t, ConverseName)
	frames := converseFrames(t, "testdata/converse_stream.jsonl")
	all := bytes.Join(frames, nil)
	r := dialecttest.StreamRoundTrip(t, c, all)
	if len(r.Parts) != 3 || r.Parts[0].Reasoning.Text != "The user asks for the top song." || r.Parts[0].Signature != "EqoBCkgIARABGAIiQL" ||
		r.Parts[1].Text != "Let me check." || string(r.Parts[2].ToolCall.Arguments) != `{"sign": "WZPZ"}` {
		t.Errorf("parts %+v", r.Parts)
	}
	if r.StopReason != neutral.StopToolCall || r.Usage.InputTokens != 3512 || r.Extra.Of(ConverseName)["metrics"] == nil {
		t.Errorf("response %+v", r)
	}

	d := c.NewEventDecoder(bytes.NewReader(all), wire.StreamContext{})
	e, _ := d.Next()
	if raw := d.Raw(); e.Type != neutral.EventStart || raw.Name != "messageStart" || !strings.Contains(string(raw.Data), `"role":"assistant"`) {
		t.Errorf("raw %+v", raw)
	}

	// cut inside a frame, and cut before metadata
	for _, cut := range [][]byte{all[:len(all)-7], bytes.Join(frames[:len(frames)-1], nil), bytes.Join(frames[:5], nil)} {
		es, err := drain(c.NewEventDecoder(bytes.NewReader(cut), wire.StreamContext{}))
		if !errors.Is(err, wire.ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("cut stream: %v", err)
		}
		if len(es) == 0 || es[len(es)-1].Type == neutral.EventEnd {
			t.Errorf("cut stream events %d", len(es))
		}
	}

	// an exception ends the stream with an error event
	withExc := append(bytes.Join(frames[:5], nil), exception(t, "throttlingException", "Too many tokens")...)
	es, err := drain(c.NewEventDecoder(bytes.NewReader(withExc), wire.StreamContext{}))
	if err != nil {
		t.Fatal(err)
	}
	last := es[len(es)-1]
	if last.Type != neutral.EventError || last.Error.Kind != neutral.ErrRateLimit || last.Error.Type != "ThrottlingException" {
		t.Errorf("last event %+v", last.Error)
	}
	// and the encoder writes one
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	_ = enc.Write(neutral.Event{Type: neutral.EventStart})
	_ = enc.Write(last)
	es, err = drain(c.NewEventDecoder(&buf, wire.StreamContext{}))
	if err != nil || es[len(es)-1].Error == nil || es[len(es)-1].Error.Kind != neutral.ErrRateLimit {
		t.Errorf("encoded exception: %v %+v", err, es)
	}
}

func TestInvokeRequest(t *testing.T) {
	c := codec(t, AnthropicMessagesName)
	w := &wire.Inbound{Path: "model/us.anthropic.claude-opus-4-5-20251101-v1:0/invoke-with-response-stream",
		Body: dialecttest.Read(t, "testdata/invoke_request.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, func(v any) any {
		if m, ok := v.(map[string]any); ok {
			if s, ok := m["system"].(string); ok {
				m["system"] = []any{map[string]any{"type": "text", "text": s}}
			}
		}
		return v
	})
	if r.Model != "us.anthropic.claude-opus-4-5-20251101-v1:0" || !r.Stream || r.Thinking == nil || r.Thinking.Level != "medium" {
		t.Errorf("request %+v", r)
	}
	if r.Messages[0].Parts[0].Cache == nil || r.Messages[0].Parts[0].Cache.TTL != "1h" {
		t.Errorf("cache %+v", r.Messages[0].Parts[0])
	}

	// a request written for the Messages API: model and stream leave the body, betas join it
	req := &neutral.Request{Model: "anthropic.claude-sonnet-4-5-20250929-v1:0", Stream: true, MaxOutputTokens: intp(100),
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}}
	out, err := c.EncodeRequest(req, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	_ = json.Unmarshal(out.Body.Flat(), &body)
	if out.Path != "model/anthropic.claude-sonnet-4-5-20250929-v1:0/invoke-with-response-stream" || body["model"] != nil ||
		body["stream"] != nil || string(body["anthropic_version"]) != `"bedrock-2023-05-31"` || out.Headers.Get("Anthropic-Version") != "" {
		t.Errorf("wire %s %s %v", out.Path, out.Body.Flat(), out.Headers)
	}
	if !strings.HasPrefix(string(out.Body.Flat()), `{"anthropic_version":"bedrock-2023-05-31","max_tokens":100,`) {
		t.Errorf("field order %s", out.Body.Flat())
	}
	if b := betaList(json.RawMessage(`["a"]`), []string{"b, a"}); string(b) != `["a","b"]` {
		t.Errorf("betas %s", b)
	}
	// a flag the model's API rejects: the action sends the list without it, or no list
	m := &catalog.Model{ID: "m", RejectedHeaders: []catalog.RejectedHeader{{Name: "anthropic-beta", Value: "a"}}}
	for _, tc := range []struct {
		kept string
		in   bool
		op   wire.Op
		want string
	}{
		{`["a","b"]`, false, wire.OpSet, `["b"]`},
		{`["a"]`, false, wire.OpRemove, ``},
		{`{"anthropic_beta":["a","b"],"k":1}`, true, wire.OpSet, `{"anthropic_beta":["b"],"k":1}`},
		{`{"anthropic_beta":["a"],"k":1}`, true, wire.OpSet, `{"k":1}`},
		{`["b"]`, false, 0, ``},
	} {
		d := &wire.Diagnosis{}
		rejectedBetas(d, "p", json.RawMessage(tc.kept), tc.in, m)
		if tc.op == 0 {
			if len(d.Issues) != 0 {
				t.Errorf("%s: %v", tc.kept, d.Issues)
			}
			continue
		}
		if len(d.Issues) != 1 || d.Issues[0].Code != "beta_flag_rejected" || d.Issues[0].Kind != wire.Unsupported {
			t.Fatalf("%s: %v", tc.kept, d.Issues)
		}
		e := d.Issues[0].Actions[0].Edits[0]
		if e.Op != tc.op || e.Path != "p" || string(e.After) != tc.want {
			t.Errorf("%s: %+v", tc.kept, e)
		}
	}
}

func intp(n int) *int { return &n }

func TestInvokeResponse(t *testing.T) {
	c := codec(t, AnthropicMessagesName)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/invoke_response.json"), nil)
	if r.Origin != AnthropicMessagesName || r.StopReason != neutral.StopToolCall || r.Parts[0].ToolCall.Name != "calculator" {
		t.Errorf("response %+v", r)
	}
}

func TestInvokeStream(t *testing.T) {
	c := codec(t, AnthropicMessagesName)
	frames := invokeFrames(t, "testdata/invoke_stream.jsonl")
	all := bytes.Join(frames, nil)
	r := dialecttest.StreamRoundTrip(t, c, all)
	if r.Parts[0].Text != "Hello!" || r.StopReason != neutral.StopEnd || r.Usage.OutputTokens != 15 || r.Origin != AnthropicMessagesName {
		t.Errorf("response %+v", r)
	}
	if m := r.Extra.Of(AnthropicMessagesName)[metricsField]; !strings.Contains(string(m), `"invocationLatency":512`) {
		t.Errorf("invocation metrics %s", m)
	}
	d := c.NewEventDecoder(bytes.NewReader(all), wire.StreamContext{})
	_, _ = d.Next()
	if raw := d.Raw(); raw.Name != "chunk" || !strings.HasPrefix(string(raw.Data), `{"type":"message_start"`) {
		t.Errorf("raw %+v", raw)
	}
	for _, cut := range [][]byte{all[:len(all)-5], bytes.Join(frames[:len(frames)-1], nil)} {
		_, err := drain(c.NewEventDecoder(bytes.NewReader(cut), wire.StreamContext{}))
		if !errors.Is(err, wire.ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("cut stream: %v", err)
		}
	}
	withExc := append(bytes.Join(frames[:3], nil), exception(t, "modelStreamErrorException", "The model stream failed")...)
	es, err := drain(c.NewEventDecoder(bytes.NewReader(withExc), wire.StreamContext{}))
	if err != nil {
		t.Fatal(err)
	}
	if last := es[len(es)-1]; last.Type != neutral.EventError || last.Error.Kind != neutral.ErrServer || last.Error.Type != "ModelStreamErrorException" {
		t.Errorf("last %+v", last)
	}
}
