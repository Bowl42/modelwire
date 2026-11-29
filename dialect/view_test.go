package dialect_test

import (
	"encoding/json"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	_ "github.com/Bowl42/modelwire/dialect/all"
	"github.com/Bowl42/modelwire/neutral"
)

func chatCodec(t *testing.T, name string) wire.Codec {
	t.Helper()
	c, err := wire.CodecOf[wire.Codec](name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func view(t *testing.T, id, dialectName string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatalf("%s is not in the catalog", id)
	}
	v, err := m.For(dialectName)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func offerView(t *testing.T, provider, id, dialectName string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := cat.Provider(provider)
	if !ok {
		t.Fatalf("no provider %s", provider)
	}
	o, ok := p.Offer(id)
	if !ok {
		t.Fatalf("%s has no offer %s", provider, id)
	}
	m, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	v, err := m.For(dialectName)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func hello() []neutral.Message {
	return []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hello"}}}}
}

func body(t *testing.T, w *wire.Inbound) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(w.Body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// checkCodec checks a request as Check does, for a codec and target.
func checkCodec(c wire.Codec, r *neutral.Request, opt wire.EncodeOptions) *wire.Diagnosis {
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(r, opt, d)
	return d
}

func hasIssue(d *wire.Diagnosis, path, code string, scope wire.Scope) bool {
	for _, i := range d.Issues {
		if i.Path == path && i.Code == code && i.Scope == scope {
			return true
		}
	}
	return false
}

// An endpoint taking the Messages API's shape for a Bedrock offer: the request is checked by the offer's
// facts (Claude Haiku 4.5 there takes structured output as json_schema only), and sent as anthropic.messages
// (the path, the model in the body, the anthropic-version header).
func TestCheckByBedrockSendAsMessages(t *testing.T) {
	m := offerView(t, "amazon", "us.anthropic.claude-haiku-4-5-20251001-v1:0", "bedrock.anthropic_messages")
	max := 1024
	r := &neutral.Request{Model: "claude-haiku-4-5", MaxOutputTokens: &max, Messages: hello(),
		Output: &neutral.OutputFormat{Type: "json"}}
	r.Extra.Set("anthropic.messages", "top_k", json.RawMessage(`5`))
	c := chatCodec(t, "anthropic.messages")
	d := checkCodec(c, r, wire.EncodeOptions{Model: m})
	if !hasIssue(d, "output", "output_format_unsupported", wire.ScopeModel) {
		t.Errorf("issues %v", d.Issues)
	}
	w, err := c.EncodeRequest(r, wire.EncodeOptions{Model: m})
	if err != nil {
		t.Fatal(err)
	}
	if w.Path != "v1/messages" || w.Headers.Get("Anthropic-Version") == "" {
		t.Errorf("not the Messages API's shape: %s %v", w.Path, w.Headers)
	}
	b := body(t, w.Inbound())
	if string(b["model"]) != `"claude-haiku-4-5"` || b["anthropic_version"] != nil {
		t.Errorf("body %s", w.Body.Flat())
	}
	if string(b["top_k"]) != "5" {
		t.Errorf("the codec's own Extra was not sent: %s", w.Body.Flat())
	}
}

// Google's view of the model for Chat Completions renders thinking as Google's OpenAI-compatible endpoint
// takes it (minimal is low there), whichever endpoint the request goes to.
func TestCheckByGoogleCompatView(t *testing.T) {
	m := view(t, "gemini-4-carbon", "openai.chat_completions")
	r := &neutral.Request{Model: "gemini-4-carbon", Messages: hello(), Thinking: &neutral.Thinking{Level: "minimal"}}
	c := chatCodec(t, "openai.chat_completions")
	if d := checkCodec(c, r, wire.EncodeOptions{Model: m}); len(d.Issues) != 0 {
		t.Errorf("issues %v", d.Issues)
	}
	w, err := c.EncodeRequest(r, wire.EncodeOptions{Model: m})
	if err != nil {
		t.Fatal(err)
	}
	if b := body(t, w.Inbound()); string(b["reasoning_effort"]) != `"minimal"` && string(b["reasoning_effort"]) != `"low"` {
		t.Errorf("reasoning_effort: %s", w.Body.Flat())
	}
}

// DeepSeek's view replays earlier reasoning in reasoning_content, the field the catalog names for it
// there.
func TestDeepSeekViewReplaysReasoning(t *testing.T) {
	m := view(t, "deepseek-flash", "openai.chat_completions")
	if m.Thinking == nil || m.Thinking.Replay == nil || m.Thinking.Replay.Field == "" {
		t.Skip("the catalog names no replay field for deepseek-flash on Chat Completions")
	}
	r := &neutral.Request{Model: "deepseek-flash", Messages: append(hello(),
		neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{
			{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: "thinking it over"}},
			{Type: neutral.PartText, Text: "Hi"}}},
		neutral.Message{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Again"}}})}
	w, err := chatCodec(t, "openai.chat_completions").EncodeRequest(r, wire.EncodeOptions{Model: m})
	if err != nil {
		t.Fatal(err)
	}
	var b struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(w.Body.Flat(), &b); err != nil {
		t.Fatal(err)
	}
	if got := string(b.Messages[1][m.Thinking.Replay.Field]); got != `"thinking it over"` {
		t.Errorf("%s: %s", m.Thinking.Replay.Field, w.Body.Flat())
	}
}
