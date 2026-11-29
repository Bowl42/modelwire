package responses

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
)

// The web search guide's response (https://platform.openai.com/docs/guides/tools-web-search, checked
// 2026-11-19, with the guide's usage numbers): OpenAI's usage does not count searches, the
// web_search_call item does, and the count is billed per call; encoding again writes no count of its own.
func TestWebSearchCallsCounted(t *testing.T) {
	body := dialecttest.Read(t, "testdata/response_web_search.json")
	r := dialecttest.ResponseRoundTrip(t, codec{}, body, nil)
	if r.Usage == nil || r.Usage.ToolUses["web_search"] != 1 {
		t.Fatalf("tool uses %v, want one web_search", r.Usage)
	}
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if wire.JSONEqual(w.Body, body) == false {
		t.Errorf("encoding again changed the body:\n%s", w.Body)
	}
}
