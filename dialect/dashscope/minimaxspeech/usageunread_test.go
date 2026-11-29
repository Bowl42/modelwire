package minimaxspeech

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// answer is an answer of status 2 whose extra_info states the audio_length length and whose usage member
// is usage ("" for none).
func answer(length, usage string) []byte {
	b := `{"output":{"base_resp":{"status_code":0,"status_msg":"success"},"data":{"audio":"fffb9064","ced":"","status":2},` +
		`"extra_info":{"audio_format":"mp3","audio_length":` + length + `,"audio_sample_rate":32000,"usage_characters":34,"foo":"x"},"trace_id":"t"}`
	if usage != "" {
		b += `,"usage":` + usage
	}
	return []byte(b + `,"request_id":"r"}`)
}

// TestUsageUnread pins how usage and the billed audio length are read when a member is not what the codec
// reads, through every path: the answer decoder, the stream decoder, ScanBody, ScanEvent and (for the
// usage object) DecodeUsage. Members it does not read are kept and never unread; an amount, or a length,
// that is no number is left out and named in Unread, the others read; only a usage member that is no
// object makes the usage unreadable.
func TestUsageUnread(t *testing.T) {
	for _, tc := range []struct {
		name, length, usage string
		units               map[string]neutral.Decimal // nil: no usage
		secs                string                     // "": none
		unread              []string
	}{
		{"unknown members", `4536`, `{"characters":34,"foo":"bar","bar":{"a":"b"}}`, map[string]neutral.Decimal{"text_in_characters": "34"}, "4.536", nil},
		{"characters a string", `4536`, `{"characters":"800","count":1}`, map[string]neutral.Decimal{"voices_created": "1"}, "4.536", []string{"characters"}},
		{"characters negative", `4536`, `{"characters":-3,"count":1}`, map[string]neutral.Decimal{"voices_created": "1"}, "4.536", []string{"characters"}},
		{"characters a fraction", `4536`, `{"characters":3.5,"count":1}`, map[string]neutral.Decimal{"voices_created": "1"}, "4.536", []string{"characters"}},
		{"characters whole fraction", `4536`, `{"characters":34.0,"count":1}`, map[string]neutral.Decimal{"voices_created": "1"}, "4.536", []string{"characters"}},
		{"length whole fraction", `4536.0`, `{"characters":34}`, map[string]neutral.Decimal{"text_in_characters": "34"}, "", []string{lengthName}},
		{"count an object", `4536`, `{"characters":34,"count":{"n":1}}`, map[string]neutral.Decimal{"text_in_characters": "34"}, "4.536", []string{"count"}},
		{"length a string", `"4536"`, `{"characters":34}`, map[string]neutral.Decimal{"text_in_characters": "34"}, "", []string{lengthName}},
		{"length a fraction", `45.36`, `{"characters":34}`, map[string]neutral.Decimal{"text_in_characters": "34"}, "", []string{lengthName}},
		{"length negative", `-1`, `{"characters":34}`, map[string]neutral.Decimal{"text_in_characters": "34"}, "", []string{lengthName}},
		{"length bad, no usage", `"x"`, ``, map[string]neutral.Decimal{}, "", []string{lengthName}},
		{"both bad", `"x"`, `{"characters":"34","count":1}`, map[string]neutral.Decimal{"voices_created": "1"}, "", []string{"characters", lengthName}},
	} {
		body := answer(tc.length, tc.usage)
		check := func(path string, u *neutral.Usage, err error) {
			t.Helper()
			if err != nil {
				t.Errorf("%s: %s: %v", tc.name, path, err)
				return
			}
			if u == nil {
				t.Errorf("%s: %s: no usage", tc.name, path)
				return
			}
			var names []string
			for _, x := range u.Unread {
				names = append(names, x.Name)
			}
			if strings.Join(names, " ") != strings.Join(tc.unread, " ") {
				t.Errorf("%s: %s: unread %v, want %v", tc.name, path, names, tc.unread)
			}
			for _, x := range u.Unread {
				if x.Count != unreadCounts[x.Name] {
					t.Errorf("%s: %s: %s stands for %+v, want %+v", tc.name, path, x.Name, x.Count, unreadCounts[x.Name])
				}
				if x.Count != (neutral.UsageCount{}) && u.States(x.Count) {
					t.Errorf("%s: %s: %s both stated and unread", tc.name, path, x.Name)
				}
			}
			if len(u.Units) != len(tc.units) {
				t.Errorf("%s: %s: units %v, want %v", tc.name, path, u.Units, tc.units)
			}
			for k, v := range tc.units {
				if got, ok := u.Units[k]; !ok || got != v {
					t.Errorf("%s: %s: units %v, want %v", tc.name, path, u.Units, tc.units)
				}
			}
		}
		secs := func(path string, s *neutral.Decimal) {
			t.Helper()
			if got := ""; s != nil {
				got = string(*s)
				if got != tc.secs {
					t.Errorf("%s: %s: seconds %s, want %q", tc.name, path, got, tc.secs)
				}
			} else if tc.secs != "" {
				t.Errorf("%s: %s: no seconds, want %s", tc.name, path, tc.secs)
			}
		}

		r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		check("response", r.Usage, nil)
		secs("response", r.Seconds)
		// written back as it came: never as 0
		w, err := c.EncodeResponse(r, wire.ResponseOptions{AllowLoss: []string{"aggregated_audio"}})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, x := range r.Usage.Unread {
			if !bytes.Contains(w.Body, x.Value) {
				t.Errorf("%s: %s not written back as it came: %s", tc.name, x.Name, w.Body)
			}
		}

		es, err := events(t, []byte("id:1\nevent:result\n:HTTP_STATUS/200\ndata:"+string(body)+"\n\n"), wire.StreamContext{})
		if err != nil || len(es) == 0 || es[len(es)-1].Type != neutral.SpeechEnd {
			t.Fatalf("%s: stream %v %+v", tc.name, err, es)
		}
		end := es[len(es)-1]
		check("stream", end.Usage, nil)
		secs("stream", end.Response.Seconds)

		bs, err := c.ScanBody(body)
		if err == nil {
			err = bs.UsageErr
		}
		check("ScanBody", bs.Usage, err)

		var sc wire.Scan
		s := scanner{sent: true}
		if err := s.ScanEvent(wire.RawEvent{Name: "result", Data: body}, nil, &sc); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		check("ScanEvent", sc.Usage, sc.UsageErr)

		if tc.usage != "" {
			u, _, err := c.DecodeUsage([]byte(tc.usage))
			var want []string
			for _, n := range tc.unread {
				if n != lengthName {
					want = append(want, n)
				}
			}
			var names []string
			for _, x := range u.Unread {
				names = append(names, x.Name)
			}
			if err != nil || strings.Join(names, " ") != strings.Join(want, " ") {
				t.Errorf("%s: DecodeUsage %v %v", tc.name, names, err)
			}
		}
	}
}

// unreadCounts are the counts each unread name stands for: the units, and none for the length (Seconds is
// the answer's, no count of the usage).
var unreadCounts = map[string]neutral.UsageCount{
	"characters": neutral.CountIn(neutral.UsageUnits, "text_in_characters"),
	"count":      neutral.CountIn(neutral.UsageUnits, "voices_created"),
	lengthName:   {},
}

// TestEncodeUnstated: a usage from elsewhere whose counts are unread, or negative, writes no count for
// them: no 0, no negative.
func TestEncodeUnstated(t *testing.T) {
	for _, tc := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"unread", neutral.Usage{Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountIn(neutral.UsageUnits, "text_in_characters")}}}, `{}`},
		{"negative", neutral.Usage{Units: map[string]neutral.Decimal{"text_in_characters": "-3", "voices_created": "1"}}, `{"count":1}`},
		{"stated", neutral.Usage{Units: map[string]neutral.Decimal{"text_in_characters": "0"}}, `{"characters":0}`},
	} {
		if got := string(usageObject(&tc.u)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestRoundTripNoUnstated: the samples, decoded and written back in the dialect, report no usage loss.
func TestRoundTripNoUnstated(t *testing.T) {
	r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: read(t, "response.json")})
	if err != nil {
		t.Fatal(err)
	}
	d := &wire.Diagnosis{}
	if _, err := c.EncodeResponse(r, wire.ResponseOptions{Diag: d}); err != nil {
		t.Fatal(err)
	}
	es, err := events(t, read(t, "stream.txt"), wire.StreamContext{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{Diag: d, AllowLoss: []string{"aggregated_audio"}}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	for _, is := range d.Issues {
		if is.Code == wire.LossUsageUnstated {
			t.Errorf("%+v", is)
		}
	}
}

// TestUsageNotObject: a usage member that is no object cannot be read at all: the decoders refuse the
// answer, the scans report UsageErr.
func TestUsageNotObject(t *testing.T) {
	for _, usage := range []string{`"x"`, `[1]`, `12`} {
		body := answer(`4536`, usage)
		if _, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body}); err == nil {
			t.Errorf("%s: answer decoded", usage)
		}
		if _, err := events(t, []byte("id:1\nevent:result\n:HTTP_STATUS/200\ndata:"+string(body)+"\n\n"), wire.StreamContext{}); err == nil {
			t.Errorf("%s: stream decoded", usage)
		}
		if bs, err := c.ScanBody(body); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody %+v %v", usage, bs, err)
		}
		var sc wire.Scan
		s := scanner{sent: true}
		if err := s.ScanEvent(wire.RawEvent{Name: "result", Data: body}, nil, &sc); err != nil || sc.UsageErr == nil || sc.Usage != nil {
			t.Errorf("%s: ScanEvent %+v %v", usage, sc.Usage, err)
		}
		if _, _, err := c.DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("%s: DecodeUsage read it", usage)
		}
	}
}

// BenchmarkUsage reads the sample answer's usage as DecodeUsage, ScanBody and the final event's ScanEvent do.
func BenchmarkUsage(b *testing.B) {
	body := read(&testing.T{}, "response.json")
	raw := []byte(`{"characters":34}`)
	b.Run("decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := c.DecodeUsage(raw); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("body", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := c.ScanBody(body); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("event", func(b *testing.B) {
		b.ReportAllocs()
		ev := wire.RawEvent{Name: "result", Data: body}
		for b.Loop() {
			var sc wire.Scan
			s := scanner{sent: true}
			if err := s.ScanEvent(ev, nil, &sc); err != nil {
				b.Fatal(err)
			}
		}
	})
}
