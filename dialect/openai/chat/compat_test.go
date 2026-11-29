package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: DeepSeek's API reference (create-chat-completion) and thinking mode guide; OpenRouter's
// reasoning tokens and usage accounting pages.

func TestDeepSeekUsage(t *testing.T) {
	c := codecT(t)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response_deepseek.json"), normalize)
	if u := r.Usage; u.InputTokens != 7 || u.CacheReadTokens != 0 || u.OutputTokens != 11 {
		t.Errorf("usage %+v", u)
	}
	// counts come from the neutral form again
	r.Usage.CacheReadTokens = 3
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Body, []byte(`"prompt_cache_hit_tokens":3`)) || !bytes.Contains(out.Body, []byte(`"prompt_cache_miss_tokens":4`)) {
		t.Errorf("cache counts %s", out.Body)
	}
	u, err := decodeUsage([]byte(`{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4}`))
	if err != nil || u.CacheReadTokens != 6 {
		t.Errorf("hit tokens without cached_tokens: %+v %v", u, err)
	}
}

func TestDeepSeekStream(t *testing.T) {
	c := codecT(t)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream_deepseek.sse"))
	if r.Parts[0].Text != "Hello! 👋 How can I help you today?" || r.StopReason != neutral.StopEnd || r.Usage.InputTokens != 7 {
		t.Errorf("response %+v", r)
	}
}

func TestReasoningContent(t *testing.T) {
	c := codecT(t)
	body := []byte(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"9.8 is greater.","reasoning_content":"9.8 is 9.80."},"logprobs":null,"finish_reason":"stop"}]}`)
	r := dialecttest.ResponseRoundTrip(t, c, body, normalize)
	if len(r.Parts) != 2 || r.Parts[0].Type != neutral.PartReasoning || r.Parts[0].Reasoning.Text != "9.8 is 9.80." || r.Parts[0].Origin != Name {
		t.Fatalf("parts %+v", r.Parts)
	}

	stream := "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":null,\"reasoning_content\":\"9.8\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\" is 9.80.\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"9.8\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	sr := dialecttest.StreamRoundTrip(t, c, []byte(stream))
	if sr.Parts[0].Reasoning.Text != "9.8 is 9.80." || sr.Parts[1].Text != "9.8" {
		t.Errorf("stream parts %+v", sr.Parts)
	}
	// the stream encoder writes it back in its field
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range dialecttest.Events(t, c, strings.NewReader(stream)) {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = enc.Close()
	if !strings.Contains(buf.String(), `"reasoning_content":"9.8"`) {
		t.Errorf("stream encoder: %s", buf.String())
	}
}

func TestReasoningRequest(t *testing.T) {
	c := codecT(t)
	w := &wire.Inbound{Path: Path, Body: dialecttest.Read(t, "testdata/request_reasoning.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)
	if p := r.Messages[1].Parts[0]; p.Type != neutral.PartReasoning || !strings.HasPrefix(p.Reasoning.Text, "Compare") {
		t.Errorf("reasoning_content %+v", p)
	}
	ps := r.Messages[3].Parts
	if len(ps) != 4 || !ps[0].Reasoning.Summary || ps[1].Reasoning.Encrypted == "" || ps[2].Signature != "sha256:abc123def456..." || ps[3].Type != neutral.PartText {
		t.Errorf("reasoning_details %+v", ps)
	}
	if r.Messages[3].Extra.Of(Name)["reasoning"] == nil {
		t.Error("reasoning beside reasoning_details is kept as it came")
	}

	// reasoning of another API goes back only where the options say, never encrypted or signed
	foreign := &neutral.Request{Model: "m", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{
			{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: "Thinking."}, Signature: "sig", Origin: "anthropic.messages"},
			{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Encrypted: "opaque"}, Origin: "anthropic.messages"},
			{Type: neutral.PartText, Text: "Hello."}}},
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "More"}}}}}
	out, diag := dialecttest.Encode(t, c, foreign, wire.EncodeOptions{})
	// the signature, the encrypted part and the reasoning the API takes no field for: each an issue
	if bytes.Contains(out.Body.Flat(), []byte("Thinking")) || len(diag.Issues) != 3 || !dialecttest.Has(diag, "messages[1].parts[0].signature", "foreign_signature") ||
		!dialecttest.Has(diag, "messages[1].parts[1]", "foreign_encrypted_reasoning") || !dialecttest.Has(diag, "messages[1].parts[0]", "part_reasoning") {
		t.Errorf("without a field: %s %v", out.Body.Flat(), diag.Issues)
	}
	out, diag = dialecttest.Encode(t, c, foreign, wire.EncodeOptions{Model: replayModel(t, "reasoning_content")})
	if !bytes.Contains(out.Body.Flat(), []byte(`"reasoning_content":"Thinking."`)) || bytes.Contains(out.Body.Flat(), []byte("opaque")) || len(diag.Issues) != 2 {
		t.Errorf("reasoning_content: %s %v", out.Body.Flat(), diag.Issues)
	}
	out, _ = dialecttest.Encode(t, c, foreign, wire.EncodeOptions{Model: replayModel(t, "reasoning_details")})
	if !bytes.Contains(out.Body.Flat(), []byte(`"reasoning_details":[{"type":"reasoning.text","text":"Thinking."}]`)) {
		t.Errorf("reasoning_details: %s", out.Body.Flat())
	}
}

func TestReasoningDetailsResponse(t *testing.T) {
	c := codecT(t)
	r, err := c.DecodeResponse(wire.JSONResponse(dialecttest.Read(t, "testdata/response_openrouter_reasoning.json")))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Parts) != 3 || !r.Parts[0].Reasoning.Summary || r.Parts[0].Reasoning.Text != "Analyzed the problem by breaking it into components" ||
		!strings.HasPrefix(r.Parts[1].Reasoning.Text, "Let me work") || r.Parts[1].Signature != "" {
		t.Fatalf("parts %+v", r.Parts)
	}
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Choices []struct {
			Message struct {
				Details json.RawMessage `json:"reasoning_details"`
			} `json:"message"`
		} `json:"choices"`
	}
	_ = json.Unmarshal(out.Body, &back)
	var want struct {
		Choices []struct {
			Message struct {
				Details json.RawMessage `json:"reasoning_details"`
			} `json:"message"`
		} `json:"choices"`
	}
	_ = json.Unmarshal(dialecttest.Read(t, "testdata/response_openrouter_reasoning.json"), &want)
	if !wire.JSONEqual(back.Choices[0].Message.Details, want.Choices[0].Message.Details) {
		t.Errorf("details back\n%s\nwant\n%s", back.Choices[0].Message.Details, want.Choices[0].Message.Details)
	}
}

func TestReasoningDetailsStream(t *testing.T) {
	c := codecT(t)
	// the sample ends after its finish_reason, without [DONE]: a clean end
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream_openrouter_reasoning.sse"))
	if len(r.Parts) != 3 {
		t.Fatalf("parts %+v", r.Parts)
	}
	if p := r.Parts[0]; p.Reasoning.Text != "Let me think about this step by step... Done." || p.Signature != "sha256:abc123def456..." {
		t.Errorf("text detail %+v", p)
	}
	if p := r.Parts[1]; p.Reasoning.Encrypted == "" {
		t.Errorf("encrypted detail %+v", p)
	}
	u := r.Usage
	if u.Cost == nil || u.Cost.Amount != "0.95" || u.Cost.Currency != "credits" || u.CacheWriteTokens[""] != 100 {
		t.Errorf("usage %+v", u)
	}
}

func TestOpenRouterUsage(t *testing.T) {
	// the usage accounting page's Chat Completions sample
	raw := []byte(`{"completion_tokens":2,"completion_tokens_details":{"reasoning_tokens":0},"cost":0.95,` +
		`"cost_details":{"upstream_inference_cost":19},"prompt_tokens":194,` +
		`"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":100,"audio_tokens":0},"total_tokens":196}`)
	u, err := decodeUsage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Cost == nil || u.Cost.Amount != "0.95" || u.InputTokens != 194 || u.CacheWriteTokens[""] != 100 {
		t.Errorf("usage %+v", u)
	}
	if !wire.JSONEqual(usageBytes(u), raw) {
		t.Errorf("usage back %s", usageBytes(u))
	}
	// a cost in another currency has no place here
	u.Cost = &neutral.Cost{Amount: "0.95", Currency: "USD"}
	if bytes.Contains(usageBytes(u), []byte(`"cost":`)) {
		t.Errorf("USD cost written as credits")
	}
}

func TestTruncation(t *testing.T) {
	c := codecT(t)
	full := string(dialecttest.Read(t, "testdata/stream_deepseek.sse"))
	cut := full[:strings.Index(full, `{"content":" can"}`)]
	cut = cut[:strings.LastIndex(cut, "data:")]
	partial := full[:strings.Index(full, `{"content":" can"}`)]
	for name, s := range map[string]string{"cut between events": cut, "cut inside an event": partial} {
		d := c.NewEventDecoder(strings.NewReader(s), wire.StreamContext{})
		var err error
		n := 0
		for err == nil {
			_, err = d.Next()
			n++
		}
		if !errors.Is(err, wire.ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: %v", name, err)
		}
		if n < 3 {
			t.Errorf("%s: events before the error: %d", name, n-1)
		}
		if _, again := d.Next(); again != err {
			t.Errorf("%s: a second Next: %v", name, again)
		}
	}
	// a finish_reason without [DONE] ends cleanly
	clean := strings.TrimSuffix(full, "data: [DONE]\n\n")
	if es := dialecttest.Events(t, c, strings.NewReader(clean)); es[len(es)-1].Type != neutral.EventEnd {
		t.Errorf("last event %+v", es[len(es)-1])
	}
}

func TestRaw(t *testing.T) {
	c := codecT(t)
	d := c.NewEventDecoder(bytes.NewReader(dialecttest.Read(t, "testdata/stream_deepseek.sse")), wire.StreamContext{})
	e, err := d.Next()
	if err != nil || e.Type != neutral.EventStart || !bytes.Contains(d.Raw().Data, []byte(`"role":"assistant"`)) {
		t.Errorf("first event %+v %v raw %s", e, err, d.Raw().Data)
	}
	for {
		e, err := d.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if e.Type == neutral.EventEnd && string(d.Raw().Data) != "[DONE]" {
			t.Errorf("end raw %q", d.Raw().Data)
		}
	}
}

// replayModel is a catalog model whose Chat Completions API takes earlier reasoning back in field.
func replayModel(t *testing.T, field string) *catalog.Model {
	t.Helper()
	fsys := fstest.MapFS{
		"p/provider.json": {Data: []byte(`{"key":"p","display_name":"P","url":"https://example.com","families":[{"key":"f","display_name":"F"}]}`)},
		"p/models/m.json": {Data: []byte(`{"id":"m","family":"f","display_name":"M","dialects":["openai.chat_completions"],
			"thinking":{"replay":{"field":"` + field + `","rules":[{"send":"required"}]}}}`)},
	}
	c, err := catalog.Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := c.Model("m")
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A server answering as a compatible API writes another API's reasoning in the field the model carries
// it in, as text only: not encrypted, without its signature.
func TestResponseReasoningField(t *testing.T) {
	c := codecT(t)
	opt := wire.ResponseOptions{Model: &catalog.Model{ID: "m", Thinking: &catalog.Thinking{Replay: &catalog.Replay{Field: "reasoning_content"}}}}
	resp := &neutral.Response{ID: "r", Model: "m", StopReason: neutral.StopEnd, Parts: []neutral.Part{
		{Type: neutral.PartReasoning, Origin: "anthropic.messages", Signature: "sig", Reasoning: &neutral.Reasoning{Text: "think"}},
		{Type: neutral.PartReasoning, Origin: "anthropic.messages", Reasoning: &neutral.Reasoning{Encrypted: "opaque"}},
		{Type: neutral.PartText, Text: "answer"}}}
	w, err := c.EncodeResponse(resp, opt)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(w.Body, []byte(`"reasoning_content":"think"`)) || bytes.Contains(w.Body, []byte("opaque")) || bytes.Contains(w.Body, []byte("sig")) {
		t.Errorf("response %s", w.Body)
	}
	if w, _ := c.EncodeResponse(resp, wire.ResponseOptions{}); bytes.Contains(w.Body, []byte("think")) {
		t.Errorf("reasoning without a field to carry it: %s", w.Body)
	}

	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, opt, wire.Events)
	for _, e := range []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}},
		{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartReasoning, Origin: "anthropic.messages"}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "think"}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Signature: "sig"}},
		{Type: neutral.EventPartEnd, Index: 0},
		{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: neutral.StopEnd}}} {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = enc.Close()
	r := dialecttest.Accumulate(t, dialecttest.Events(t, c, &buf))
	if len(r.Parts) != 1 || r.Parts[0].Reasoning.Text != "think" || r.Parts[0].Signature != "" {
		t.Errorf("stream %+v", r.Parts)
	}
}

// usageBytes is the usage object the encoder writes, its losses aside.
func usageBytes(u *neutral.Usage) json.RawMessage {
	b, _ := encodeUsage(u, wire.ResponseOptions{})
	return b
}
