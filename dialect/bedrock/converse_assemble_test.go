package bedrock

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/eventstream"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// sameJSON reports whether two JSON texts are the same value, members in any order.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("%v: %s", err, a)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return reflect.DeepEqual(x, y)
}

// assembleConverse assembles ConverseStream events (event type, payload) with AssembleRaw.
func assembleConverse(t *testing.T, events [][2]string) ([]byte, error) {
	t.Helper()
	var b bytes.Buffer
	for _, e := range events {
		f, err := eventstream.Encode(runtime.EventFrame(e[0], []byte(e[1])))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(f)
	}
	r, err := Converse.AssembleRaw(Converse.NewRawStream(bytes.NewReader(b.Bytes())))
	if err != nil {
		return nil, err
	}
	return r.Body(), nil
}

// The sample stream assembles into the sample Converse response of the same answer (a tool call after
// reasoning and text, the same usage), but for what the two samples say apart: the stream's reasoning
// text, and the response's cacheDetails, additionalModelResponseFields and serviceTier, which the stream
// does not carry.
func TestConverseAssembledAsTheResponseSample(t *testing.T) {
	var b bytes.Buffer
	for _, f := range converseFrames(t, "testdata/converse_stream.jsonl") {
		b.Write(f)
	}
	r, err := Converse.AssembleRaw(Converse.NewRawStream(&b))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(dialecttest.Read(t, "testdata/converse_response_tools.json"), &want); err != nil {
		t.Fatal(err)
	}
	msg := want["output"].(map[string]any)["message"].(map[string]any)
	rt := msg["content"].([]any)[0].(map[string]any)["reasoningContent"].(map[string]any)["reasoningText"].(map[string]any)
	rt["text"] = "The user asks for the top song."
	delete(want["usage"].(map[string]any), "cacheDetails")
	delete(want, "additionalModelResponseFields")
	delete(want, "serviceTier")
	w, _ := json.Marshal(want)
	if !sameJSON(t, r.Body(), w) {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), w)
	}
	if u := r.Usage(); u.InputTokens != 3512 || u.OutputTokens != 70 || u.CacheReadTokens != 2000 {
		t.Errorf("usage %+v", u)
	}
}

// Each kind of block, as the ConverseStream reference's events carry it, in the form the Converse
// reference gives the response's blocks.
func TestConverseAssembledBlocks(t *testing.T) {
	start := [2]string{"messageStart", `{"role":"assistant","p":"abc"}`}
	stop := [2]string{"messageStop", `{"stopReason":"end_turn","additionalModelResponseFields":{"stop_sequence":null},"p":"ab"}`}
	meta := [2]string{"metadata", `{"usage":{"inputTokens":3,"outputTokens":4,"totalTokens":7},"metrics":{"latencyMs":12},` +
		`"trace":{"promptRouter":{"invokedModelId":"m"}},"performanceConfig":{"latency":"optimized"},"serviceTier":{"type":"priority"},"p":"a"}`}
	tail := `"stopReason":"end_turn","additionalModelResponseFields":{"stop_sequence":null},"usage":{"inputTokens":3,"outputTokens":4,"totalTokens":7},` +
		`"metrics":{"latencyMs":12},"trace":{"promptRouter":{"invokedModelId":"m"}},"performanceConfig":{"latency":"optimized"},"serviceTier":{"type":"priority"}`
	for _, c := range []struct {
		name   string
		events [][2]string
		want   string // the message's content
	}{
		{"a tool call without input", [][2]string{
			{"contentBlockStart", `{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"t1","name":"now"}},"p":"a"}`},
			{"contentBlockStop", `{"contentBlockIndex":0}`},
		}, `[{"toolUse":{"toolUseId":"t1","name":"now","input":{}}}]`},
		{"a server tool call, its input in pieces", [][2]string{
			{"contentBlockStart", `{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"t1","name":"search","type":"server_tool_use"}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{\"q\":"}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"\"x\"}"}}}`},
		}, `[{"toolUse":{"toolUseId":"t1","name":"search","type":"server_tool_use","input":{"q":"x"}}}]`},
		{"redacted reasoning, then text", [][2]string{
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"redactedContent":"AAEC"}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"a"}}`},
			{"contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"b"}}`},
		}, `[{"reasoningContent":{"redactedContent":"AAEC"}},{"text":"ab"}]`},
		{"a cited text: a citationsContent block", [][2]string{
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Paris "}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"citation":{"title":"doc","sourceContent":[{"text":"Paris is"}],"location":{"documentChar":{"documentIndex":0,"start":0,"end":8}}}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"is the capital."}}`},
		}, `[{"citationsContent":{"content":[{"text":"Paris is the capital."}],"citations":[{"title":"doc","sourceContent":[{"text":"Paris is"}],"location":{"documentChar":{"documentIndex":0,"start":0,"end":8}}}]}}]`},
		{"an image in pieces", [][2]string{
			{"contentBlockStart", `{"contentBlockIndex":0,"start":{"image":{"format":"png"}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"image":{"source":{"bytes":"AAEC"}}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"image":{"source":{"bytes":"AwQF"}}}}`},
		}, `[{"image":{"format":"png","source":{"bytes":"AAECAwQF"}}}]`},
		{"a tool result in pieces", [][2]string{
			{"contentBlockStart", `{"contentBlockIndex":0,"start":{"toolResult":{"toolUseId":"t1","status":"success","type":"web_search"}}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolResult":[{"text":"one "}]}}`},
			{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolResult":[{"text":"two"},{"json":{"n":1}}]}}`},
		}, `[{"toolResult":{"toolUseId":"t1","status":"success","type":"web_search","content":[{"text":"one two"},{"json":{"n":1}}]}}]`},
		{"blocks by their index, a start of a kind not known kept", [][2]string{
			{"contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"b"}}`},
			{"contentBlockStart", `{"contentBlockIndex":0,"start":{"other":{"x":1}}}`},
		}, `[{"other":{"x":1}},{"text":"b"}]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			events := append(append([][2]string{start}, c.events...), stop, meta)
			got, err := assembleConverse(t, events)
			if err != nil {
				t.Fatal(err)
			}
			want := `{"output":{"message":{"role":"assistant","content":` + c.want + `}},` + tail + `}`
			if !sameJSON(t, got, []byte(want)) {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// A stream that ends before messageStop has no body; one whose first event is not messageStart makes
// none.
func TestConverseAssembledIncomplete(t *testing.T) {
	_, err := assembleConverse(t, [][2]string{{"messageStart", `{"role":"assistant"}`}, {"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"a"}}`}})
	if !errors.Is(err, dialect.ErrTruncated) {
		t.Errorf("cut: %v, want ErrTruncated", err)
	}
	_, err = assembleConverse(t, [][2]string{{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"a"}}`}, {"messageStop", `{"stopReason":"end_turn"}`}})
	if err == nil {
		t.Error("no messageStart: assembled")
	}
}

// A text block with citations (citationsContent, as CitationsContentBlock, Citation and CitationsDelta
// give it in the Converse and ConverseStream references, checked 2026-11-22): the stream assembles into
// the sample response of the same answer, and the response's decoder reads it as the stream's decoder
// does, a text part of this dialect with a document citation, written back as citationsContent.
func TestConverseCitationsAgree(t *testing.T) {
	var b bytes.Buffer
	for _, f := range converseFrames(t, "testdata/converse_stream_citations.jsonl") {
		b.Write(f)
	}
	all := b.Bytes()
	r, err := Converse.AssembleRaw(Converse.NewRawStream(bytes.NewReader(all)))
	if err != nil {
		t.Fatal(err)
	}
	sample := dialecttest.Read(t, "testdata/converse_response_citations.json")
	if !sameJSON(t, r.Body(), sample) {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), sample)
	}
	c := codec(t, ConverseName)
	body, err := c.DecodeResponse(&wire.Response{Status: 200, Body: sample})
	if err != nil {
		t.Fatal(err)
	}
	var acc neutral.Accumulator
	es, err := drain(c.NewEventDecoder(bytes.NewReader(all), wire.StreamContext{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	stream, _ := acc.Response()
	for name, resp := range map[string]*neutral.Response{"body": body, "stream": stream} {
		if len(resp.Parts) != 1 {
			t.Fatalf("%s: %+v", name, resp.Parts)
		}
		p := resp.Parts[0]
		if p.Type != neutral.PartText || p.Origin != ConverseName || p.Text != "The report finds revenue grew 12%." ||
			len(p.Citations) != 1 || p.Citations[0].Type != "document" {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if !sameJSON(t, body.Parts[0].Citations[0].Raw, stream.Parts[0].Citations[0].Raw) {
		t.Errorf("citation raw: body %s, stream %s", body.Parts[0].Citations[0].Raw, stream.Parts[0].Citations[0].Raw)
	}
	back, err := c.EncodeResponse(body, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(t, back.Body, sample) {
		t.Errorf("written back:\n%s\nwant:\n%s", back.Body, sample)
	}
}
