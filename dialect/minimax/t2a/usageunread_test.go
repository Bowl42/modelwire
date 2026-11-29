package t2a

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadNames is the names of a usage's unread counts.
func unreadNames(u *neutral.Usage) []string {
	if u == nil {
		return nil
	}
	var s []string
	for _, c := range u.Unread {
		s = append(s, c.Name)
	}
	return s
}

// A count of extra_info written as none (audio_length, usage_characters, usage_voice_count) is left out
// and named in Unread, the others read, the same by every path: the whole answer, the stream, the usage
// object alone, the raw answer and the raw stream. Members the codec does not read as counts never make
// one. An extra_info that is not an object is unreadable.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, info string
		seconds    string // "" for none
		chars      string // Units["text_in_characters"], "" for none
		unread     []string
	}{
		{"unknown members", `{"audio_length":800,"usage_characters":12,"word_count":"many","foo":{"bar":"x"},"invisible_character_ratio":"x"}`, "0.8", "12", nil},
		{"length a string", `{"audio_length":"800","usage_characters":12}`, "", "12", []string{"audio_length"}},
		{"length a fraction", `{"audio_length":800.5,"usage_characters":12}`, "", "12", []string{"audio_length"}},
		{"length negative", `{"audio_length":-800,"usage_characters":12}`, "", "12", []string{"audio_length"}},
		{"characters a string", `{"audio_length":800,"usage_characters":"12"}`, "0.8", "", []string{"usage_characters"}},
		{"characters a fraction", `{"audio_length":800,"usage_characters":12.5}`, "0.8", "", []string{"usage_characters"}},
		{"voices a fraction", `{"audio_length":800,"usage_characters":12,"usage_voice_count":1.0}`, "0.8", "12", []string{"usage_voice_count"}},
		{"characters negative", `{"audio_length":800,"usage_characters":-12}`, "0.8", "", []string{"usage_characters"}},
		{"both", `{"audio_length":"800","usage_characters":"12","usage_voice_count":1}`, "", "", []string{"audio_length", "usage_characters"}},
	} {
		body := fmt.Appendf(nil, `{"data":{"audio":"0a0b","status":2},"extra_info":%s,"trace_id":"t","base_resp":{"status_code":0,"status_msg":"success"}}`, c.info)
		check := func(path string, u *neutral.Usage, seconds *neutral.Decimal) {
			t.Helper()
			if got := unreadNames(u); !slices.Equal(got, c.unread) {
				t.Errorf("%s: %s: Unread %v, want %v", c.name, path, got, c.unread)
			}
			var chars neutral.Decimal
			if u != nil {
				chars = u.Units["text_in_characters"]
			}
			if string(chars) != c.chars {
				t.Errorf("%s: %s: characters %q, want %q", c.name, path, chars, c.chars)
			}
			if seconds != nil && string(*seconds) != c.seconds || seconds == nil && path != "usage" && path != "raw" && c.seconds != "" {
				t.Errorf("%s: %s: seconds %v, want %q", c.name, path, seconds, c.seconds)
			}
		}
		r, err := T2A.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		check("response", r.Usage, r.Seconds)
		// written again, an unread count is as it came, never 0
		out, _, err := T2A.EncodeResponse(http.Header{}, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range c.unread {
			if v := r.Usage.Unread[slices.Index(unreadNames(r.Usage), k)].Value; !bytes.Contains(out, fmt.Appendf(nil, `"%s":%s`, k, v)) {
				t.Errorf("%s: encoded %s", c.name, out)
			}
		}
		es, err := events(t, append(append([]byte("data: "), body...), "\n\n"...), nil)
		if err != nil || len(es) == 0 || es[len(es)-1].Type != neutral.SpeechEnd {
			t.Fatalf("%s: stream: %v %v", c.name, es, err)
		}
		end := es[len(es)-1]
		check("stream", end.Usage, end.Response.Seconds)
		rep, err := T2A.DecodeUsage([]byte(c.info))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		check("usage", &rep.Usage, nil)
		rr, err := T2A.ScanResponse(body)
		if err != nil || rr.UsageErr() != nil {
			t.Fatalf("%s: ScanResponse: %v %v", c.name, err, rr.UsageErr())
		}
		u := rr.Usage()
		check("raw", &u, nil)
		want := neutral.UsageReported
		if len(c.unread) > 0 {
			want = neutral.UsagePartial
		}
		if rr.UsageStatus() != want || (rr.UsageCountErr() != nil) != (len(c.unread) > 0) {
			t.Errorf("%s: raw status %v, %v", c.name, rr.UsageStatus(), rr.UsageCountErr())
		}
		s := T2A.ReadRaw(sseResponse(append(append([]byte("data: "), body...), "\n\n"...)))
		for s.Next() {
		}
		if s.Err() != nil || s.UsageErr() != nil {
			t.Fatalf("%s: raw stream: %v %v", c.name, s.Err(), s.UsageErr())
		}
		su := s.Usage()
		check("raw", &su, nil)
		if s.UsageStatus() != want {
			t.Errorf("%s: raw stream status %v", c.name, s.UsageStatus())
		}
	}
}

// An extra_info that is not an object cannot be read at all.
func TestUsageNotObject(t *testing.T) {
	for _, info := range []string{`"x"`, `[1]`} {
		body := fmt.Appendf(nil, `{"data":{"audio":"0a0b","status":2},"extra_info":%s,"base_resp":{"status_code":0,"status_msg":"success"}}`, info)
		if _, err := T2A.DecodeResponse(http.Header{}, body); err == nil {
			t.Errorf("%s: decoded", info)
		}
		if _, err := T2A.DecodeUsage([]byte(info)); err == nil {
			t.Errorf("%s: DecodeUsage read it", info)
		}
		rr, err := T2A.ScanResponse(body)
		if err != nil || rr.UsageErr() == nil || rr.UsageStatus() != neutral.UsageUnreadable {
			t.Errorf("%s: ScanResponse: %v %v", info, err, rr.UsageErr())
		}
	}
}

// BenchmarkUsage reads extra_info on its own, and the answer's usage by ScanResponse.
func BenchmarkUsage(b *testing.B) {
	info := []byte(`{"audio_length":11124,"audio_sample_rate":32000,"audio_size":179926,"bitrate":128000,"word_count":163,"invisible_character_ratio":0,"usage_characters":163,"audio_format":"mp3","audio_channel":1}`)
	body := read(b, "response.json")
	b.Run("DecodeUsage", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := T2A.DecodeUsage(info); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("ScanResponse", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := T2A.ScanResponse(body); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// A usage of another dialect is written with only the units it states: one unread or negative is left
// out, never 0 or negative.
func TestWriteInfoForeign(t *testing.T) {
	u := &neutral.Usage{Units: map[string]neutral.Decimal{"text_in_characters": "-1"}}
	u.AddUnread("usage_voice_count", []byte(`"x"`), neutral.CountIn(neutral.UsageUnits, "voices_created"))
	var b wirejson.Builder
	writeInfo(&b, neutral.AudioFormat{}, nil, u, nil)
	if got := string(b.Bytes()); got != `{}` {
		t.Errorf("written %s", got)
	}
}
