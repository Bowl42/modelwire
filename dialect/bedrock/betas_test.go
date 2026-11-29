package bedrock

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

func betas(t *testing.T, body []byte) []string {
	t.Helper()
	var b struct {
		Betas []string `json:"anthropic_beta"`
		Extra struct {
			Betas []string `json:"anthropic_beta"`
		} `json:"additionalModelRequestFields"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	return append(b.Betas, b.Extra.Betas...)
}

func hi() []neutral.Message {
	return []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}
}

// A request that uses a beta feature gets the header the catalog names for it (in the body's
// anthropic_beta list on Bedrock); a flag the catalog says the API rejects is an issue whose action
// removes it.
func TestBetaHeadersFromCatalog(t *testing.T) {
	max, budget := 4096, 2048
	fn := neutral.Tool{Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}
	for _, tc := range []struct {
		name, offer, dialect string
		req                  neutral.Request
		want, absent, issues []string
	}{
		{name: "interleaved and token-efficient tools", offer: "us.anthropic.claude-sonnet-4-5-20250929-v1:0", dialect: AnthropicMessagesName,
			req: neutral.Request{Thinking: &neutral.Thinking{Mode: "enabled", Budget: &budget}, Tools: []neutral.Tool{fn},
				Features: []string{"thinking.interleaved", "tools.token_efficient"}},
			want: []string{"Interleaved-thinking-2025-05-14", "token-efficient-tools-2025-02-19"}},
		{name: "interleaved needs thinking enabled", offer: "us.anthropic.claude-sonnet-4-5-20250929-v1:0", dialect: AnthropicMessagesName,
			req:    neutral.Request{Tools: []neutral.Tool{fn}, Features: []string{"thinking.interleaved"}},
			absent: []string{"Interleaved-thinking-2025-05-14"}, issues: []string{"features"}},
		{name: "full thinking display", offer: "us.anthropic.claude-sonnet-4-5-20250929-v1:0", dialect: AnthropicMessagesName,
			req:  neutral.Request{Thinking: &neutral.Thinking{Mode: "enabled", Budget: &budget, Display: "full"}},
			want: []string{"dev-full-thinking-2025-05-14"}},
		{name: "tool input examples", offer: "us.anthropic.claude-opus-4-5-20251101-v1:0", dialect: AnthropicMessagesName,
			req: neutral.Request{Tools: []neutral.Tool{{Name: "f", Parameters: json.RawMessage(`{"type":"object"}`),
				Extra: neutral.Extra{"anthropic.messages": {"input_examples": json.RawMessage(`[{"a":1}]`)}}}}},
			want: []string{"tool-examples-2025-10-29"}},
		{name: "fallback credit; a rejected flag from Extra", offer: "anthropic.claude-opus-5", dialect: AnthropicMessagesName,
			req: neutral.Request{Features: []string{"fallback_credit"},
				Extra: neutral.Extra{AnthropicMessagesName: {"anthropic_beta": json.RawMessage(`["server-side-fallback-2026-07-01"]`)}}},
			want: []string{"fallback-credit-2026-07-01"}, absent: []string{"server-side-fallback-2026-07-01"}, issues: []string{"anthropic_beta"}},
		{name: "a feature the model has no header for", offer: "us.anthropic.claude-opus-4-5-20251101-v1:0", dialect: AnthropicMessagesName,
			req: neutral.Request{Features: []string{"fallback_credit"}}, absent: []string{"fallback-credit-2026-07-01"}, issues: []string{"features"}},
	} {
		r := tc.req
		r.Model, r.MaxOutputTokens, r.Messages = "m", &max, hi()
		c := codec(t, tc.dialect)
		w, d := dialecttest.Encode(t, c, &r, wire.EncodeOptions{Model: bedrocktest.Offer(t, tc.offer, tc.dialect)})
		got := strings.Join(betas(t, w.Body.Flat()), ",")
		for _, x := range tc.want {
			if !strings.Contains(got, x) {
				t.Errorf("%s: no %s in %s", tc.name, x, w.Body.Flat())
			}
		}
		for _, x := range tc.absent {
			if strings.Contains(got, x) || strings.Contains(w.Headers.Get("Anthropic-Beta"), x) {
				t.Errorf("%s: %s sent: %s %v", tc.name, x, w.Body.Flat(), w.Headers)
			}
		}
		for _, x := range tc.issues {
			found := false
			for _, is := range d.Issues {
				found = found || strings.Contains(is.Path, x)
			}
			if !found {
				t.Errorf("%s: no issue on %s: %v", tc.name, x, d.Issues)
			}
		}
	}
}

// Built-in tools travel in additionalModelRequestFields.tools on Converse, typed by the registry's tool
// types: they decode to neutral tools and encode in the model's terms, with the beta flag they need.
func TestConverseBuiltinTools(t *testing.T) {
	c := codec(t, ConverseName)
	body := `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"tools":[{"type":"computer_20250124","name":"computer","display_width_px":1024,"display_height_px":768},{"type":"unknown_tool"}],"anthropic_beta":["computer-use-2025-01-24"]}}`
	r, err := c.DecodeRequest(&wire.Inbound{Path: "model/m/converse", Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 1 || r.Tools[0].Builtin != "computer" || !r.Tools[0].Client {
		t.Fatalf("tools %+v", r.Tools)
	}
	w, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	_ = json.Unmarshal(w.Body.Flat(), &got)
	_ = json.Unmarshal([]byte(body), &want)
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if !strings.Contains(string(gb), `"display_width_px":1024`) || !strings.Contains(string(gb), `{"type":"unknown_tool"}`) || len(gb) != len(wb) {
		t.Errorf("encoded again %s\nwant %s", gb, wb)
	}
	// a neutral computer tool for a real offer: the model's type, the API's name, the beta flag
	max := 1024
	req := &neutral.Request{Model: "m", MaxOutputTokens: &max, Messages: hi(), Tools: []neutral.Tool{{Builtin: "computer", Client: true}}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: bedrocktest.Offer(t, "us.anthropic.claude-sonnet-4-5-20250929-v1:0", ConverseName)})
	if !strings.Contains(string(w.Body.Flat()), `"tools":[{"name":"computer","type":"computer_20250124"}]`) || !strings.Contains(strings.Join(betas(t, w.Body.Flat()), ","), "computer-use") {
		t.Errorf("%s %v", w.Body.Flat(), d.Issues)
	}
}
