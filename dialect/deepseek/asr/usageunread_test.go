package asr

import (
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread: a duration_ms that is no count of milliseconds leaves the length out (no Seconds, no
// units), names it in the usage's Unread on every path, and is written again as it came; the answer is
// read all the same.
func TestUsageUnread(t *testing.T) {
	for _, v := range []string{`"800"`, `1.5`, `-1`, `{"ms":1}`} {
		body := `{"request_id":"r","text":"x","duration_ms":` + v + `}`
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: []byte(body)})
		if err != nil {
			t.Fatal(v, err)
		}
		if r.Seconds != nil || r.Usage == nil || r.Usage.Units != nil || len(r.Usage.Unread) != 1 ||
			r.Usage.Unread[0].Name != "duration_ms" || string(r.Usage.Unread[0].Value) != v || r.Text != "x" {
			t.Errorf("%s: %+v", v, r)
		}
		bs, err := codec{}.ScanBody([]byte(body))
		if err != nil || bs.UsageErr != nil || bs.Usage == nil || bs.Usage.Units != nil ||
			len(bs.Usage.Unread) != 1 || bs.Usage.Unread[0].Name != "duration_ms" {
			t.Errorf("%s: scan %+v %v", v, bs, err)
		}
		raw, err := ASR.ScanResponse([]byte(body))
		if err != nil || raw.UsageStatus() != neutral.UsagePartial || raw.UsageErr() != nil || raw.UsageCountErr() == nil {
			t.Errorf("%s: raw %v %v %v", v, raw.UsageStatus(), raw.UsageErr(), err)
		}
		// written again as it came, never as 0
		b, _, err := ASR.EncodeResponse(http.Header{}, r)
		if err != nil {
			t.Fatal(v, err)
		}
		jsontest.Same(t, v, []byte(body), b)
	}
	// unknown members are no counts
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: []byte(`{"request_id":"r","text":"x","duration_ms":1500,"foo":"bar","x":{"y":"z"}}`)})
	if err != nil || r.Usage == nil || len(r.Usage.Unread) != 0 || r.Usage.Units["audio_in_duration"] != "1.5" {
		t.Errorf("%+v %v", r, err)
	}
}
