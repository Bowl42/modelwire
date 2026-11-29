package images

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// A count of the answer's usage written as none is left out and named in Unread, the others read, the
// same by the usage object alone and the whole answer; written again it is as it came (xaiusage covers
// the counts one by one). A usage that is not an object cannot be read at all.
func TestUsageUnread(t *testing.T) {
	usage := `{"cost_in_usd_ticks":700000000,"input_tokens":"12","output_tokens":1290,"foo":"bar"}`
	rep, err := Images.DecodeUsage([]byte(usage))
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Appendf(nil, `{"data":[{"url":"u"}],"usage":%s}`, usage)
	r, err := Images.DecodeResponse(http.Header{}, body)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []*neutral.Usage{&rep.Usage, r.Usage} {
		if len(u.Unread) != 1 || u.Unread[0].Name != "input_tokens" || u.OutputTokens != 1290 || u.Reported.Has(neutral.UsageInputTokens) || u.Cost == nil {
			t.Errorf("%+v", u)
		}
	}
	if !slices.Equal([]byte(r.Usage.Units["images_out"]), []byte("1")) {
		t.Errorf("images %v", r.Usage.Units)
	}
	out, _, err := Images.EncodeResponse(http.Header{}, r)
	if err != nil || !bytes.Contains(out, []byte(`"input_tokens":"12"`)) {
		t.Errorf("encoded %s %v", out, err)
	}
	for _, u := range []string{`"x"`, `[1]`} {
		if _, err := Images.DecodeResponse(http.Header{}, fmt.Appendf(nil, `{"data":[{"url":"u"}],"usage":%s}`, u)); err == nil {
			t.Errorf("%s: decoded", u)
		}
	}
}
