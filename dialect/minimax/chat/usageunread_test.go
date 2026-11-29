package chat

import (
	"bytes"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The usage is read by the Chat Completions reader: a count written as none is left out and named in
// Unread, the others read, by the decoder, DecodeUsage and the raw scan alike; total_characters, a member
// it does not read as a count, never makes one. A usage that is not an object cannot be read.
func TestUsageUnread(t *testing.T) {
	good, err := os.ReadFile("testdata/response.json")
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Replace(good, []byte(`"reasoning_tokens":214`), []byte(`"reasoning_tokens":"214"`), 1)
	body = bytes.Replace(body, []byte(`"total_characters":0`), []byte(`"total_characters":"none"`), 1)
	if bytes.Equal(body, good) || !bytes.Contains(body, []byte(`"none"`)) {
		t.Fatal("fixture changed")
	}
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	check := func(path string, u *neutral.Usage) {
		t.Helper()
		if u.InputTokens != 26 || u.OutputTokens != 223 || u.Reported.Has(neutral.UsageReasoningTokens) || u.ReasoningTokens != 0 ||
			len(u.Unread) != 1 || u.Unread[0].Name != "completion_tokens_details.reasoning_tokens" {
			t.Errorf("%s: %+v", path, u)
		}
	}
	check("response", r.Usage)
	rep, err := Completions.DecodeUsage(r.Usage.Raw)
	if err != nil {
		t.Fatal(err)
	}
	check("usage", &rep.Usage)
	rr, err := Completions.ScanResponse(body)
	if err != nil || rr.UsageErr() != nil || rr.UsageStatus() != neutral.UsagePartial {
		t.Fatal(err, rr.UsageErr(), rr.UsageStatus())
	}
	u := rr.Usage()
	check("raw", &u)
	bad := bytes.Replace(good, []byte(`"usage":{`), []byte(`"usage":"x","was":{`), 1)
	if _, err := (codec{}).DecodeResponse(wire.JSONResponse(bad)); err == nil {
		t.Error("a usage that is not an object decoded")
	}
	if rr, err := Completions.ScanResponse(bad); err != nil || rr.UsageErr() == nil {
		t.Error(err, rr.UsageErr())
	}
}
