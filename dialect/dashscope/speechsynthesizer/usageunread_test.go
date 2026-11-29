package speechsynthesizer

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread: characters that are no number are left out of the usage and named in Unread, the token
// counts read, through the answer decoder, DecodeUsage, ScanBody and ScanEvent alike, and written back as
// they came; unknown members are kept and unread nothing; a usage that is not an object is unreadable.
func TestUsageUnread(t *testing.T) {
	for _, tc := range []struct {
		usage  string
		in     int
		chars  neutral.Decimal
		unread string
	}{
		{`{"characters":15,"total_tokens":"x","foo":{"a":1}}`, 0, "15", ""},
		{`{"characters":"15","input_tokens":4}`, 4, "", "characters"},
		{`{"characters":15.5,"input_tokens":4}`, 4, "", "characters"},
		{`{"characters":15,"input_tokens":-4}`, 0, "15", "input_tokens"},
		{`{"characters":15,"input_tokens":4.5}`, 0, "15", "input_tokens"},
	} {
		body := []byte(`{"request_id":"r","output":{"finish_reason":"stop","audio":{"data":"","url":"https://example.com/a.wav"}},"usage":` + tc.usage + `}`)
		r, err := theCodec.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatalf("%s: %v", tc.usage, err)
		}
		w, err := theCodec.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, tc.usage, body, w.Body)
		rep, err := SpeechSynthesizer.DecodeUsage([]byte(tc.usage))
		if err != nil {
			t.Fatalf("%s: %v", tc.usage, err)
		}
		bs, err := theCodec.ScanBody(body)
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: %v %v", tc.usage, err, bs.UsageErr)
		}
		var sc wire.Scan
		if err := theCodec.ScanEvent(wire.RawEvent{Name: "result", Data: body}, nil, &sc); err != nil || sc.UsageErr != nil {
			t.Fatalf("%s: %v %v", tc.usage, err, sc.UsageErr)
		}
		for p, u := range map[string]*neutral.Usage{"response": r.Usage, "DecodeUsage": &rep.Usage, "ScanBody": bs.Usage, "ScanEvent": sc.Usage} {
			unread := ""
			for _, x := range u.Unread {
				unread += x.Name
			}
			if u.InputTokens != tc.in || u.Units["text_in_characters"] != tc.chars || unread != tc.unread ||
				u.Reported.Has(neutral.UsageInputTokens) != (tc.in != 0) {
				t.Errorf("%s: %s: %+v", tc.usage, p, u)
			}
		}
	}
	if bs, err := theCodec.ScanBody([]byte(`{"request_id":"r","output":{"finish_reason":"stop"},"usage":"x"}`)); err != nil || bs.UsageErr == nil {
		t.Errorf("a usage that is no object: %+v %v", bs, err)
	}
}
