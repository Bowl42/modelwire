package wire

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/neutral"
)

// Claude Sonnet 4.5 on Bedrock shows full thinking only in the developer mode the anthropic_beta value
// dev-full-thinking-2025-05-14 turns on; the request carries no display value
// (https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-anthropic-claude-messages-request-response.html).
// Fit adds the header and the encoder writes no display field; a request asking only to see reasoning does
// not pick that display.
func TestHeaderOnlyThinkingDisplay(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("claude-sonnet-4-5-20250929")
	if !ok {
		t.Fatal("no claude-sonnet-4-5-20250929")
	}
	const d = "bedrock.anthropic_messages"
	for _, o := range cat.Offers(m) {
		if o.Provider.Key != "amazon" || o.IDs[0].ID != "us.anthropic.claude-sonnet-4-5-20250929-v1:0" {
			continue
		}
		ov, err := o.Model()
		if err != nil {
			t.Fatal(err)
		}
		v, err := ov.For(d)
		if err != nil {
			t.Fatal(err)
		}
		full, ok := displayOf(v.Thinking, "full")
		if !ok || full.Sent() {
			t.Fatalf("display full: %+v %v", full, ok)
		}
		budget := 2048
		req := &neutral.Request{Model: o.IDs[0].ID, Thinking: &neutral.Thinking{Mode: "enabled", Budget: &budget, Display: "full"}}
		hs := FeatureHeaders("", req, EncodeOptions{Model: v}, nil)
		var header bool
		for _, h := range hs {
			header = header || h.Name == "anthropic-beta" && h.Value == "dev-full-thinking-2025-05-14"
		}
		if !header {
			t.Errorf("headers %+v lack dev-full-thinking-2025-05-14", hs)
		}
		diag := &Diagnosis{}
		fs, err := EncodeThinking(d, "", req.Thinking, EncodeOptions{Model: v}, diag)
		if err != nil || len(diag.Issues) > 0 {
			t.Fatal(err, diag.Issues)
		}
		if got := fieldsJSON(fs); strings.Contains(got, "display") || !strings.Contains(got, "budget_tokens") {
			t.Errorf("fields %s", got)
		}
		shown := true
		diag = &Diagnosis{}
		_, _ = EncodeThinking(d, "", &neutral.Thinking{Mode: "enabled", Budget: &budget, Shown: &shown}, EncodeOptions{Model: v}, diag)
		if len(diag.Issues) == 0 {
			t.Error("shown: true picked the header-only display")
		}
		return
	}
	t.Fatal("no Bedrock offer us.anthropic.claude-sonnet-4-5-20250929-v1:0")
}
