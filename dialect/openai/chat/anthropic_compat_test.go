package chat

import (
	"encoding/json"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/neutral"
)

// Anthropic's OpenAI SDK compatibility endpoint takes the Messages API's thinking object as a top-level
// body field, {"type": "enabled", "budget_tokens": N} (its documented example); encoding a Claude model
// there writes it through the model's thinking control.
func TestClaudeThinkingOnAnthropicCompatEndpoint(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("claude-sonnet-4-6")
	if !ok {
		t.Fatal("no claude-sonnet-4-6")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	budget, max := 2000, 4096
	req := &neutral.Request{Model: "claude-sonnet-4-6", MaxOutputTokens: &max,
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Who are you?"}}}},
		Thinking: &neutral.Thinking{Mode: "enabled", Budget: &budget}}
	w, diag := dialecttest.Encode(t, codecT(t), req, wire.EncodeOptions{Model: v})
	var body struct {
		Thinking        map[string]any  `json:"thinking"`
		ReasoningEffort json.RawMessage `json:"reasoning_effort"`
	}
	if err := json.Unmarshal(w.Body.Flat(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Thinking["type"] != "enabled" || body.Thinking["budget_tokens"] != float64(2000) || body.ReasoningEffort != nil {
		t.Fatalf("body %s, issues %v", w.Body.Flat(), diag.Issues)
	}
}
