package chat

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// otherReasoning is an answer whose reasoning came from another API (a signed thinking block).
func otherReasoning() *neutral.Response {
	return &neutral.Response{ID: "msg_1", Model: "claude", StopReason: neutral.StopEnd, Parts: []neutral.Part{
		{Type: neutral.PartReasoning, Origin: "anthropic.messages", Signature: "sig",
			Reasoning: &neutral.Reasoning{Text: "Weighing it."}},
		{Type: neutral.PartText, Text: "Yes."}}}
}

func message(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var r struct {
		Choices []struct {
			Message map[string]json.RawMessage `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &r); err != nil || len(r.Choices) == 0 {
		t.Fatalf("%v: %s", err, body)
	}
	return r.Choices[0].Message
}

// ReasoningField writes every reasoning part in the field it names, whatever field it came in and
// whatever the model says: reasoning_details for another API's reasoning, reasoning_content for
// OpenRouter's details.
func TestReasoningFieldResponse(t *testing.T) {
	c := codec{}
	w, err := c.EncodeResponse(otherReasoning(), wire.ResponseOptions{ReasoningField: fieldDetails})
	if err != nil {
		t.Fatal(err)
	}
	m := message(t, w.Body)
	if string(m[fieldDetails]) != `[{"type":"reasoning.text","text":"Weighing it."}]` || m[fieldReasoningContent] != nil {
		t.Errorf("reasoning_details: %s", w.Body)
	}

	resp, err := c.DecodeResponse(wire.JSONResponse(read(t, "testdata/response_openrouter_reasoning.json")))
	if err != nil {
		t.Fatal(err)
	}
	lost := &wire.Diagnosis{}
	w, err = c.EncodeResponse(resp, wire.ResponseOptions{ReasoningField: fieldReasoningContent, Diag: lost})
	if err != nil {
		t.Fatal(err)
	}
	m = message(t, w.Body)
	want := `"Analyzed the problem by breaking it into components` +
		`Let me work through this systematically:\n1. First consideration...\n2. Second consideration..."`
	if string(m[fieldReasoningContent]) != want || m[fieldDetails] != nil {
		t.Errorf("reasoning_content: %s", w.Body)
	}
	if !dialecttest.Has(lost, "parts[1]", "reasoning_joined") {
		t.Error("joining two details into one text was not reported")
	}

	if _, err := c.EncodeResponse(otherReasoning(), wire.ResponseOptions{ReasoningField: "thoughts"}); err == nil {
		t.Error("an unknown reasoning field was taken")
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// streamed encodes events as Chat Completions chunks and returns the deltas' fields that were set.
func streamed(t *testing.T, events []neutral.Event, opt wire.ResponseOptions) []map[string]json.RawMessage {
	t.Helper()
	var buf bytes.Buffer
	enc := codec{}.NewEventEncoder(&buf, opt, wire.Events)
	for _, e := range events {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	var out []map[string]json.RawMessage
	r := sse.NewReader(&buf, wire.Buffers{})
	for {
		ev, err := r.Next()
		if err != nil {
			break
		}
		if ev.Comment || string(ev.Data) == "[DONE]" {
			continue
		}
		var c struct {
			Choices []struct {
				Delta map[string]json.RawMessage `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(ev.Data, &c); err != nil {
			t.Fatalf("%v: %s", err, ev.Data)
		}
		for _, ch := range c.Choices {
			out = append(out, ch.Delta)
		}
	}
	return out
}

func TestReasoningFieldStream(t *testing.T) {
	// another API's reasoning, as reasoning_details
	r := otherReasoning()
	events := []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: r.ID, Model: r.Model}}}
	for i, p := range r.Parts {
		start := p
		start.Reasoning, start.Text = &neutral.Reasoning{}, ""
		events = append(events, neutral.Event{Type: neutral.EventPartStart, Index: i, Part: &start})
		text := p.Text
		if p.Reasoning != nil {
			text = p.Reasoning.Text
		}
		events = append(events, neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Text: text}},
			neutral.Event{Type: neutral.EventPartEnd, Index: i})
	}
	events = append(events, neutral.Event{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: neutral.StopEnd}})
	var details []string
	for _, d := range streamed(t, events, wire.ResponseOptions{ReasoningField: fieldDetails}) {
		if d[fieldReasoningContent] != nil || d[fieldReasoning] != nil {
			t.Errorf("a string reasoning field was written: %v", d)
		}
		if d[fieldDetails] != nil {
			details = append(details, string(d[fieldDetails]))
		}
	}
	if strings.Join(details, "") != `[{"type":"reasoning.text","text":"Weighing it."}]` {
		t.Errorf("reasoning_details deltas: %v", details)
	}

	// OpenRouter's details, as reasoning_content
	var events2 []neutral.Event
	d := codec{}.NewEventDecoder(bytes.NewReader(read(t, "testdata/stream_openrouter_reasoning.sse")), wire.StreamContext{})
	for {
		e, err := d.Next()
		if err != nil {
			break
		}
		events2 = append(events2, e)
	}
	var text strings.Builder
	for _, x := range streamed(t, events2, wire.ResponseOptions{ReasoningField: fieldReasoningContent}) {
		if x[fieldDetails] != nil {
			t.Errorf("reasoning_details was written: %v", x)
		}
		if raw := x[fieldReasoningContent]; raw != nil {
			var s string
			_ = json.Unmarshal(raw, &s)
			text.WriteString(s)
		}
	}
	if text.String() != "Let me think about this step by step... Done." {
		t.Errorf("reasoning_content: %q", text.String())
	}
}
