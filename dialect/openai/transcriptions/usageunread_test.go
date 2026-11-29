package transcriptions

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadCounts are the counts the unread names stand for.
var unreadCounts = map[string]neutral.UsageCount{
	"input_tokens": neutral.CountOf(neutral.UsageInputTokens), "output_tokens": neutral.CountOf(neutral.UsageOutputTokens),
	"input_token_details.audio_tokens": neutral.CountIn(neutral.UsageInputByModality, "audio"),
	"input_token_details.text_tokens":  neutral.CountIn(neutral.UsageInputByModality, "text"),
	"seconds":                          neutral.CountIn(neutral.UsageUnits, UnitAudioIn), "duration": neutral.CountIn(neutral.UsageUnits, UnitAudioIn),
	"cost": neutral.CountIn(neutral.UsageCost, ""),
}

// TestUsageUnread: a known count, the usage's seconds or cost, or the answer's duration that is none is
// left out (Seconds nil) and named in Unread through every path (answer, done event, DecodeUsage,
// ScanBody, ScanEvent), the others read, and written back as it came; unknown members never make the
// usage unreadable; only a usage that is no object does.
func TestUsageUnread(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
	)
	for _, tc := range []struct {
		name, members string // the answer's members but text
		in, out       int
		reported      neutral.UsageFields
		modality      map[string]int
		units         map[string]neutral.Decimal
		seconds       string // "" for none
		unread        []string
	}{
		{"unknown members", `"duration":3.5,"usage":{"type":"tokens","input_tokens":14,"input_token_details":{"text_tokens":10,"audio_tokens":4,"foo":"bar","odd":{"a":1}},"output_tokens":45,"total_tokens":59,"foo":"bar","x":{"y":1}}`,
			14, 45, in | out, map[string]int{"text": 10, "audio": 4}, nil, "3.5", nil},
		{"string count", `"usage":{"type":"tokens","input_tokens":"800","output_tokens":45,"total_tokens":845}`, 0, 45, out, nil, nil, "", []string{"input_tokens"}},
		{"negative detail", `"usage":{"type":"tokens","input_tokens":14,"input_token_details":{"text_tokens":10,"audio_tokens":-4},"output_tokens":45,"total_tokens":59}`,
			14, 45, in | out, map[string]int{"text": 10}, nil, "", []string{"input_token_details.audio_tokens"}},
		{"seconds and cost", `"usage":{"cost":"x","input_tokens":83,"output_tokens":30,"seconds":"9.2","total_tokens":113}`, 83, 30, in | out, nil, nil, "", []string{"seconds", "cost"}},
		{"fraction", `"usage":{"type":"tokens","input_tokens":14.5,"output_tokens":45}`, 0, 45, out, nil, nil, "", []string{"input_tokens"}},
		{"duration no number", `"duration":"x","usage":{"type":"duration","seconds":3}`, 0, 0, 0, nil, map[string]neutral.Decimal{UnitAudioIn: "3"}, "", []string{"duration"}},
		{"negative duration, no usage", `"duration":-1`, 0, 0, 0, nil, nil, "", []string{"duration"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"text":"hi",` + tc.members + `}`)
			check := func(path string, u *neutral.Usage, unread []string) {
				t.Helper()
				if u == nil {
					t.Fatalf("%s: no usage", path)
				}
				var names []string
				for _, x := range u.Unread {
					names = append(names, x.Name)
					if x.Count != unreadCounts[x.Name] {
						t.Errorf("%s: %s stands for %+v, want %+v", path, x.Name, x.Count, unreadCounts[x.Name])
					}
				}
				if u.InputTokens != tc.in || u.OutputTokens != tc.out || u.Reported != tc.reported || !reflect.DeepEqual(u.InputByModality, tc.modality) ||
					!reflect.DeepEqual(u.Units, tc.units) || strings.Join(names, ",") != strings.Join(unread, ",") {
					t.Errorf("%s: %+v, unread %v", path, u, names)
				}
			}
			r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
			if err != nil {
				t.Fatal(err)
			}
			check("answer", r.Usage, tc.unread)
			if got := ""; r.Seconds != nil {
				got = string(*r.Seconds)
				if got != tc.seconds {
					t.Errorf("Seconds %s, want %s", got, tc.seconds)
				}
			} else if tc.seconds != "" {
				t.Errorf("no Seconds, want %s", tc.seconds)
			}
			w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range r.Usage.Unread {
				if !bytes.Contains(w.Body, x.Value) {
					t.Errorf("%s not written back as it came: %s", x.Name, w.Body)
				}
			}
			back, err := codec{}.DecodeResponse(w)
			if err != nil {
				t.Fatal(err)
			}
			check("written back", back.Usage, tc.unread)
			bs, err := codec{}.ScanBody(body)
			if err != nil || bs.UsageErr != nil {
				t.Fatal(err, bs.UsageErr)
			}
			check("ScanBody", bs.Usage, tc.unread)
			// the done event: the usage alone (it carries no duration)
			i := bytes.Index(body, []byte(`"usage":`))
			if i < 0 {
				return
			}
			usage := body[i+len(`"usage":`) : len(body)-1]
			var inUsage []string // the names but the answer's duration
			for _, n := range tc.unread {
				if n != "duration" {
					inUsage = append(inUsage, n)
				}
			}
			u, _, err := codec{}.DecodeUsage(usage)
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeUsage", u, inUsage)
			done := []byte(`{"type":"transcript.text.done","text":"hi","usage":` + string(usage) + `}`)
			var sc wire.Scan
			if err := (transcriber{}).ScanEvent(wire.RawEvent{Data: done}, nil, &sc); err != nil || sc.UsageErr != nil {
				t.Fatal(err, sc.UsageErr)
			}
			check("ScanEvent", sc.Usage, inUsage)
			dec := transcriber{}.NewEventDecoder(strings.NewReader("data: "+string(done)+"\n\n"), wire.StreamContext{})
			var end *neutral.Usage
			var out bytes.Buffer
			enc := transcriber{}.NewEventEncoder(&out, wire.ResponseOptions{}, wire.Events)
			for {
				e, err := dec.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if e.Type == neutral.TranscriptEnd {
					end = e.Usage
				}
				_ = enc.Write(e) // a usage the done event has no place for is refused: its counts are checked below
			}
			_ = enc.Close()
			check("stream", end, inUsage)
			// the done event written: a token count that came as none is written as it came, never as 0
			// (the event writes no members but its counts)
			if tc.units == nil {
				for _, x := range end.Unread {
					if (x.Name == "input_tokens" || x.Name == "output_tokens") && !bytes.Contains(out.Bytes(), x.Value) {
						t.Errorf("%s not written back as it came: %s", x.Name, out.Bytes())
					}
				}
			}
		})
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := []byte(`{"text":"hi","usage":` + usage + `}`)
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body)); err == nil {
			t.Errorf("%s: read", usage)
		}
		if bs, _ := (codec{}).ScanBody(body); bs.UsageErr == nil {
			t.Errorf("%s: ScanBody read it: %+v", usage, bs.Usage)
		}
	}
}

// TestUnstatedNotWritten: a usage of another dialect whose input is unread, its other counts 0 and not
// reported, is written with no input count, no total and no 0 for a count nobody stated, in the answer
// and in the done event.
func TestUnstatedNotWritten(t *testing.T) {
	u := &neutral.Usage{OutputTokens: 7, CacheReadTokens: 0, Reported: neutral.UsageOutputTokens,
		Unread: []neutral.UnreadCount{{Name: "promptTokenCount", Value: []byte(`"9"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}}
	got := string(codec{}.encodeUsage(u, wire.ResponseOptions{}))
	if got != `{"type":"tokens","output_tokens":7}` {
		t.Errorf("answer usage %s", got)
	}
	var out bytes.Buffer
	// the input and the total, required, are left out: refused unless allowed (usageunstated_test.go)
	enc := transcriber{}.NewEventEncoder(&out, wire.ResponseOptions{AllowLoss: []string{wire.LossUsageUnstated}}, wire.Events)
	if err := enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, TextSource: neutral.TextFromText}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Usage: u, Response: &neutral.TranscriptionResponse{Text: "hi"}}); err != nil {
		t.Fatal(err)
	}
	_ = enc.Close()
	if s := out.String(); !strings.Contains(s, `"usage":{"type":"tokens","output_tokens":7}`) {
		t.Errorf("done event %s", s)
	}
	// nothing stated: no usage at all, never zeros
	if got := string(codec{}.encodeUsage(&neutral.Usage{}, wire.ResponseOptions{})); got != `{}` {
		t.Errorf("empty usage %s", got)
	}
}
