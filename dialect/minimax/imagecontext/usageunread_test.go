package imagecontext

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// A token count written as none is left out and named in Unread by the decoder and DecodeUsage alike, the
// answer decoded all the same and written again with the count as it came (mmwire.ReadTokens has the
// table); a usage that is not an object cannot be read.
func TestUsageUnread(t *testing.T) {
	raw := `{"total_tokens":3489,"input_tokens":"3489","foo":"bar"}`
	body := fmt.Appendf(nil, `{"created":1,"revised_prompt":"p","usage":%s}`, raw)
	r, err := ImageContext.DecodeResponse(http.Header{}, body)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ImageContext.DecodeUsage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Usage.Unread) != 1 || r.Usage.Unread[0].Name != "input_tokens" || r.Usage.Reported != 0 ||
		len(rep.Usage.Unread) != 1 || rep.Usage.Unread[0].Name != "input_tokens" || rep.Usage.Reported != 0 {
		t.Fatalf("%+v %+v", r.Usage, rep.Usage)
	}
	out, _, err := ImageContext.EncodeResponse(http.Header{}, r)
	if err != nil || !bytes.Contains(out, []byte(`"input_tokens":"3489"`)) || bytes.Contains(out, []byte(`"input_tokens":0`)) {
		t.Errorf("%s %v", out, err)
	}
	for _, raw := range []string{`"x"`, `[1]`} {
		if _, err := ImageContext.DecodeResponse(http.Header{}, fmt.Appendf(nil, `{"revised_prompt":"p","usage":%s}`, raw)); err == nil {
			t.Errorf("%s: decoded", raw)
		}
		if _, err := ImageContext.DecodeUsage([]byte(raw)); err == nil {
			t.Errorf("%s: DecodeUsage read it", raw)
		}
	}
}

// BenchmarkUsage reads a usage object on its own.
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"total_tokens":3489,"input_tokens":3400,"output_tokens":89}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ImageContext.DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// The schema requires no usage member (H3ImageContextIRUsage, image-generation-h3-context-ir.md, checked
// 2026-11-22): another dialect's usage stating no count is written without a loss and without a 0, and the
// sample answer passes through with no loss.
func TestUsageNoneRequired(t *testing.T) {
	r, err := ImageContext.DecodeResponse(http.Header{}, []byte(`{"revised_prompt":"p","request_id":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Usage = &neutral.Usage{OutputTokens: 5, Reported: neutral.UsageOutputTokens}
	out, issues, err := ImageContext.EncodeResponse(http.Header{}, r)
	if err != nil || len(issues) != 0 || !strings.Contains(string(out), `"usage":{"output_tokens":5}`) {
		t.Errorf("%s %v %v", out, issues, err)
	}
	body, err := os.ReadFile("testdata/response.json")
	if err != nil {
		t.Fatal(err)
	}
	if r, err = ImageContext.DecodeResponse(http.Header{}, body); err != nil {
		t.Fatal(err)
	}
	if _, issues, err := ImageContext.EncodeResponse(http.Header{}, r); err != nil || len(issues) != 0 {
		t.Errorf("sample: %v %v", issues, err)
	}
}
