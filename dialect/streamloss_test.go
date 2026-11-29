package dialect_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// write writes events through a fresh stream writer, and returns how many it took before refusing.
func write(t *testing.T, api *dialect.Chat, es []neutral.Event, opts ...dialect.ResponseOption) (int, string, error) {
	t.Helper()
	var out bytes.Buffer
	sw := api.NewStreamWriter(&out, describe(t, api), opts...)
	for i, e := range es {
		before := out.Len()
		if err := sw.Write(e); err != nil {
			if out.Len() != before {
				t.Errorf("the refused event %d was written", i)
			}
			return i, out.String(), err
		}
	}
	return len(es), out.String(), sw.Close()
}

// reasoningStream is a Chat Completions reasoning part, signed, that a marker sends to field.
func reasoningStream(field string) []neutral.Event {
	var x neutral.Extra
	x.Set("openai.chat_completions", "@field", json.RawMessage(`"`+field+`"`))
	return []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}},
		{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartReasoning, Origin: "openai.chat_completions",
			Signature: "sig", Reasoning: &neutral.Reasoning{}, Extra: x}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "thinking"}}}
}

// What a part loses is found once per exact loss signature: two parts that differ only in the value of a
// marker the encoder reads (the field Chat Completions writes reasoning in) are decided apart, whichever
// filled the cache first.
func TestStreamLossSignature(t *testing.T) {
	api := lookupChat(t, "openai.chat_completions")
	for i := 0; i < 2; i++ { // the second round reads what the first cached
		if n, _, err := write(t, api, reasoningStream("reasoning_details")); err != nil || n != 3 {
			t.Fatalf("reasoning_details keeps the signature: %d %v", n, err)
		}
		var ie *dialect.IssueError
		n, _, err := write(t, api, reasoningStream("reasoning_content"))
		if !errors.As(err, &ie) || n != 1 || ie.Issues[0].Code != "signature" {
			t.Fatalf("reasoning_content drops the signature: %d %v", n, err)
		}
	}
}

// A loss across parts is refused as the part that makes it starts, before anything of it is written: a
// second text part joined to the first in a completion's one text.
func TestStreamLossAcrossParts(t *testing.T) {
	api := lookupChat(t, "openai.completions")
	es := []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}},
		{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartText}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "one"}},
		{Type: neutral.EventPartEnd, Index: 0},
		{Type: neutral.EventPartStart, Index: 1, Part: &neutral.Part{Type: neutral.PartText}},
		{Type: neutral.EventDelta, Index: 1, Delta: &neutral.Delta{Text: "two"}}}
	for i := 0; i < 2; i++ {
		var ie *dialect.IssueError
		n, out, err := write(t, api, es)
		if !errors.As(err, &ie) || n != 4 || ie.Issues[0].Code != "text_joined" || bytes.Contains([]byte(out), []byte("two")) {
			t.Fatalf("round %d: wrote %d events, %v\n%s", i, n, err, out)
		}
	}
	if n, _, err := write(t, api, es, dialect.WithResponseLoss("text_joined")); err != nil || n != len(es) {
		t.Errorf("allowed: %d %v", n, err)
	}
}

// Chat Completions holds one content text, one refusal and one reasoning text per field: a second part
// of each is refused as it starts, or (a reasoning part, which may come with no text) at its first text,
// before any of it is written.
func TestStreamLossJoinsChat(t *testing.T) {
	api := lookupChat(t, "openai.chat_completions")
	for _, typ := range []neutral.PartType{neutral.PartText, neutral.PartReasoning, neutral.PartRefusal} {
		part := func() *neutral.Part {
			p := &neutral.Part{Type: typ}
			if typ == neutral.PartReasoning {
				p.Reasoning = &neutral.Reasoning{}
			}
			return p
		}
		es := []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}},
			{Type: neutral.EventPartStart, Index: 0, Part: part()},
			{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "one"}},
			{Type: neutral.EventPartEnd, Index: 0},
			{Type: neutral.EventPartStart, Index: 1, Part: part()},
			{Type: neutral.EventDelta, Index: 1, Delta: &neutral.Delta{Text: "two"}}}
		var ie *dialect.IssueError
		n, out, err := write(t, api, es, dialect.WithReasoningField("reasoning_content"))
		if !errors.As(err, &ie) || n < 4 || n > 5 || bytes.Contains([]byte(out), []byte("two")) {
			t.Errorf("%s: wrote %d events, %v\n%s", typ, n, err, out)
		}
	}
}

// A delta that brings a part's first text with a signature, encrypted reasoning or a citation is checked
// with all it brings: Chat Completions' reasoning_content takes neither a signature nor encrypted
// reasoning, and another API's citations go with no text of Chat Completions.
func TestStreamLossFirstTextWithMore(t *testing.T) {
	api := lookupChat(t, "openai.chat_completions")
	start := neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}}
	cite := neutral.Citation{Type: "url", URL: "https://example.com", Title: "Example"}
	for _, tc := range []struct {
		name string
		part *neutral.Part
		d    *neutral.Delta
		code string
	}{
		{"text+signature", &neutral.Part{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{}}, &neutral.Delta{Text: "thinking", Signature: "sig"}, "signature"},
		{"text+encrypted", &neutral.Part{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{}}, &neutral.Delta{Text: "thinking", Encrypted: "enc"}, "encrypted_reasoning"},
		{"text+citation", &neutral.Part{Type: neutral.PartText, Origin: "anthropic.messages"}, &neutral.Delta{Text: "Hi", Citation: &cite}, "citations"},
	} {
		es := []neutral.Event{start, {Type: neutral.EventPartStart, Index: 0, Part: tc.part}, {Type: neutral.EventDelta, Index: 0, Delta: tc.d}}
		var ie *dialect.IssueError
		n, out, err := write(t, api, es, dialect.WithReasoningField("reasoning_content"))
		if !errors.As(err, &ie) || n != 2 || ie.Issues[0].Code != tc.code || bytes.Contains([]byte(out), []byte("thinking")) {
			t.Errorf("%s: wrote %d events, %v\n%s", tc.name, n, err, out)
		}
	}
}

// A part's text that comes whole with its end event (no delta) is checked there, before the end is
// written: a second text, or a second reasoning, joined to the first.
func TestStreamLossTextAtEnd(t *testing.T) {
	for _, tc := range []struct {
		api  string
		part func(text string) *neutral.Part
	}{
		{"openai.completions", func(text string) *neutral.Part { return &neutral.Part{Type: neutral.PartText, Text: text} }},
		{"openai.chat_completions", func(text string) *neutral.Part {
			return &neutral.Part{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: text}}
		}},
	} {
		api := lookupChat(t, tc.api)
		es := []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}},
			{Type: neutral.EventPartStart, Index: 0, Part: tc.part("")},
			{Type: neutral.EventPartEnd, Index: 0, Part: tc.part("one")},
			{Type: neutral.EventPartStart, Index: 1, Part: tc.part("")},
			{Type: neutral.EventPartEnd, Index: 1, Part: tc.part("two")}}
		var ie *dialect.IssueError
		n, out, err := write(t, api, es, dialect.WithReasoningField("reasoning_content"))
		// refused at the second part's start (an encoder that joins every text part) or at its end, at the
		// latest
		if !errors.As(err, &ie) || n < 3 || n > 4 || bytes.Contains([]byte(out), []byte("two")) {
			t.Errorf("%s: wrote %d events, %v\n%s", tc.api, n, err, out)
		}
	}
}

// describe is the descriptor of a chat stream written to a caller who asked for one.
func describe(t testing.TB, api *dialect.Chat) dialect.StreamDescriptor {
	t.Helper()
	d, err := api.DescribeStream(&neutral.Request{Stream: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
