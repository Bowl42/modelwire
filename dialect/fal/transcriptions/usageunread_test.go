package transcriptions

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

// TestUsageUnread: a billable units header that is no number leaves only the units out; the answer is
// read all the same, its usage partial, and the header is written again as it came.
func TestUsageUnread(t *testing.T) {
	res := wire.JSONResponse(read(t, "whisper_result.json"))
	res.Headers.Set("X-Fal-Billable-Units", "eight")
	r, err := codec{}.DecodeResponse(res)
	if err != nil {
		t.Fatal(err)
	}
	if u := r.Usage; u == nil || u.Units != nil || len(u.Unread) != 1 || u.Unread[0].Name != "X-Fal-Billable-Units" || string(u.Unread[0].Value) != `"eight"` {
		t.Fatalf("%+v", r.Usage)
	}
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil || w.Headers.Get("X-Fal-Billable-Units") != "eight" {
		t.Error(err, w.Headers)
	}
}
