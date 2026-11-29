package mistralchat

import (
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// The response body AWS documents has choices only, no usage
// (https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-mistral-chat-completion.html,
// the Response tab, checked 2026-11-20): a body carrying a usage member anyway is read alike by the
// decoder and the passthrough scanner, neither taking it for the call's usage; the decoder keeps it in
// Extra as it keeps any member it does not model.
func TestUndocumentedUsageIsNotRead(t *testing.T) {
	body := []byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"stop_reason":"stop"}],` +
		`"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`)
	r, err := ChatCompletion.DecodeResponse(http.Header{}, body)
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage != nil || r.Extra.Of(Name)["usage"] == nil {
		t.Errorf("decoded: usage %+v, extra %v", r.Usage, r.Extra.Of(Name))
	}
	s, err := ChatCompletion.ScanResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if s.UsageStatus() != neutral.UsageUnavailable || s.RawUsage() != nil {
		t.Errorf("scanned: usage %+v (%s), raw %s", s.Usage(), s.UsageStatus(), s.RawUsage())
	}
	if _, err := ChatCompletion.DecodeUsage([]byte(`{"prompt_tokens":5}`)); err == nil {
		t.Error("DecodeUsage reads a usage object the dialect's answers do not carry")
	}
}
