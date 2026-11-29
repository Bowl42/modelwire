package images

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A count of the usage written as none is left out and named in Unread, the others read, the same by
// the usage object alone, the whole answer and the stream's completed event; written again it is as it
// came (orusage covers the counts one by one). A usage that is not an object cannot be read at all.
func TestUsageUnread(t *testing.T) {
	usage := `{"completion_tokens":"4175","cost":0.04,"prompt_tokens":0,"total_tokens":4175,"foo":"bar"}`
	rep, err := Images.DecodeUsage([]byte(usage))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Images.DecodeResponse(http.Header{}, fmt.Appendf(nil, `{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}],"usage":%s}`, usage))
	if err != nil {
		t.Fatal(err)
	}
	ev := fmt.Appendf(nil, "data: {\"b64_json\":\"iVBORw0KGgo=\",\"created\":1,\"type\":\"image_generation.completed\",\"usage\":%s}\n\ndata: [DONE]\n\n", usage)
	e, err := codec{}.NewEventDecoder(bytes.NewReader(ev), wire.StreamContext{}).Next()
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []*neutral.Usage{&rep.Usage, r.Usage, e.Usage} {
		if u == nil || len(u.Unread) != 1 || u.Unread[0].Name != "completion_tokens" || u.OutputTokens != 0 || u.Reported != neutral.UsageInputTokens || u.Cost == nil {
			t.Errorf("%+v", u)
		}
	}
	out, _, err := Images.EncodeResponse(http.Header{}, r)
	if err != nil || !bytes.Contains(out, []byte(`"completion_tokens":"4175"`)) {
		t.Errorf("encoded %s %v", out, err)
	}
	for _, u := range []string{`"x"`, `[1]`} {
		if _, err := Images.DecodeResponse(http.Header{}, fmt.Appendf(nil, `{"created":1,"data":[],"usage":%s}`, u)); err == nil {
			t.Errorf("%s: decoded", u)
		}
	}
}
