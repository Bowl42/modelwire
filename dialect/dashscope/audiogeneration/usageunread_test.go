package audiogeneration

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// BenchmarkUsage reads the sample answer's usage and length as the decoder and the passthrough scan do.
func BenchmarkUsage(b *testing.B) {
	body, err := os.ReadFile("testdata/response.json")
	if err != nil {
		b.Fatal(err)
	}
	b.Run("decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := decodeResponse(body); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("scanbody", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := (codec{}).ScanBody(body); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// TestUsageUnread: an output.audio.duration that is no length (a string, a negative number) is left out
// (Seconds nil), named in the usage's Unread (a usage holding only it where the answer has none), and
// written back as it came, by the decoder and ScanBody alike; unknown usage members unread nothing; a
// usage that is not an object is unreadable.
func TestUsageUnread(t *testing.T) {
	for _, tc := range []struct {
		duration, usage string
		seconds         neutral.Decimal
		unread          string
	}{
		{`1.12`, `,"usage":{"duration":1,"foo":"x","bar":{"a":1}}`, "1.12", ""},
		{`"1.12"`, `,"usage":{"duration":1}`, "", "output.audio.duration"},
		{`-1`, `,"usage":{"duration":1}`, "", "output.audio.duration"},
		{`"x"`, ``, "", "output.audio.duration"},
		{`null`, `,"usage":{"duration":1}`, "", ""},
	} {
		body := []byte(`{"request_id":"r","output":{"finish_reason":"stop","audio":{"data":"","url":"https://example.com/a.wav","duration":` + tc.duration + `}}` + tc.usage + `}`)
		r, err := AudioGeneration.DecodeResponse(nil, body)
		if err != nil {
			t.Fatalf("%s: %v", tc.duration, err)
		}
		if got := r.Seconds; (got == nil) != (tc.seconds == "") || got != nil && *got != tc.seconds {
			t.Errorf("%s: Seconds %v", tc.duration, got)
		}
		w, err := (codec{}).EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, tc.duration, body, w.Body)
		bs, err := (codec{}).ScanBody(body)
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: %v %v", tc.duration, err, bs.UsageErr)
		}
		for p, u := range map[string]*neutral.Usage{"response": r.Usage, "ScanBody": bs.Usage} {
			if u == nil {
				if tc.usage != "" || tc.unread != "" {
					t.Errorf("%s: %s: no usage", tc.duration, p)
				}
				continue
			}
			unread := ""
			for _, x := range u.Unread {
				unread += x.Name
			}
			if unread != tc.unread {
				t.Errorf("%s: %s: unread %q", tc.duration, p, unread)
			}
			if unread != "" && u.Unread[0].Count != durationCount {
				t.Errorf("%s: %s: count %+v", tc.duration, p, u.Unread[0].Count)
			}
		}
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := []byte(`{"request_id":"r","output":{"finish_reason":"stop","audio":{"url":"https://example.com/a.wav","duration":"x"}},"usage":` + usage + `}`)
		if _, err := decodeResponse(body); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if bs, err := (codec{}).ScanBody(body); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody %+v %v", usage, bs, err)
		}
		if _, err := AudioGeneration.DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("%s: DecodeUsage read it", usage)
		}
	}
}

// TestEncodeNegativeSeconds: a negative length is never written.
func TestEncodeNegativeSeconds(t *testing.T) {
	s := neutral.Decimal("-1.5")
	w, err := (codec{}).EncodeResponse(&neutral.SpeechResponse{Audio: neutral.Media{URL: "https://example.com/a.wav"}, Seconds: &s}, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "negative", []byte(`{"output":{"audio":{"url":"https://example.com/a.wav"}}}`), w.Body)
}

// TestSampleRoundTrip: the sample answer, decoded and written back, is the same and raises nothing (no
// usage_unstated: the page requires no usage member).
func TestSampleRoundTrip(t *testing.T) {
	body, err := os.ReadFile("testdata/response.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := decodeResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	d := &wire.Diagnosis{}
	w, err := (codec{}).EncodeResponse(r, wire.ResponseOptions{Diag: d})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "sample", body, w.Body)
	if len(d.Issues) > 0 {
		t.Error(d.Issues)
	}
}
