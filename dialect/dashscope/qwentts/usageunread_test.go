package qwentts

import (
	"bytes"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// answerWith is a whole answer (and the stream's last event) carrying the usage member given.
func answerWith(usage string) []byte {
	return []byte(`{"request_id":"r","output":{"finish_reason":"stop","audio":{"data":"","url":"https://example.com/a.wav","id":"a","expires_at":1}},"usage":` + usage + `}`)
}

// counts is what the paths are compared by.
type counts struct {
	In, Out  int
	Reported neutral.UsageFields
	Units    map[string]neutral.Decimal
	Unread   []string
	Counts   []neutral.UsageCount
}

func countsOf(u *neutral.Usage) counts {
	c := counts{In: u.InputTokens, Out: u.OutputTokens, Reported: u.Reported, Units: u.Units}
	for _, x := range u.Unread {
		c.Unread = append(c.Unread, x.Name)
		c.Counts = append(c.Counts, x.Count)
	}
	return c
}

// TestUsageUnread: members the codec does not read as counts never make usage unreadable; a known count
// that is not one is left out, named in Unread, the others read, through every path alike (the answer
// decoder, the stream decoder, DecodeUsage, ScanBody, ScanEvent), and written back as it came; a usage
// member that is not an object is unreadable.
func TestUsageUnread(t *testing.T) {
	io3 := neutral.UsageInputTokens | neutral.UsageOutputTokens
	chars := map[string]neutral.Decimal{"text_in_characters": "195"}
	cc := []neutral.UsageCount{neutral.CountIn(neutral.UsageUnits, "text_in_characters")}
	ci := []neutral.UsageCount{neutral.CountOf(neutral.UsageInputTokens)}
	co := []neutral.UsageCount{neutral.CountOf(neutral.UsageOutputTokens)}
	for _, tc := range []struct {
		name, usage string
		want        counts
	}{
		{"unknown members", `{"input_tokens":3,"output_tokens":5,"characters":195,"total_tokens":"8","foo":{"a":"b"},"bar":"x"}`,
			counts{In: 3, Out: 5, Reported: io3, Units: chars}},
		{"characters string", `{"input_tokens":3,"output_tokens":5,"characters":"800"}`,
			counts{In: 3, Out: 5, Reported: io3, Unread: []string{"characters"}, Counts: cc}},
		{"characters fraction", `{"input_tokens":3,"output_tokens":5,"characters":195.0}`,
			counts{In: 3, Out: 5, Reported: io3, Unread: []string{"characters"}, Counts: cc}},
		{"characters negative", `{"input_tokens":3,"output_tokens":5,"characters":-1}`,
			counts{In: 3, Out: 5, Reported: io3, Unread: []string{"characters"}, Counts: cc}},
		{"input fraction", `{"input_tokens":1.5,"output_tokens":5,"characters":195}`,
			counts{Out: 5, Reported: neutral.UsageOutputTokens, Units: chars, Unread: []string{"input_tokens"}, Counts: ci}},
		{"output string", `{"input_tokens":3,"output_tokens":"800","characters":195}`,
			counts{In: 3, Reported: neutral.UsageInputTokens, Units: chars, Unread: []string{"output_tokens"}, Counts: co}},
		{"output negative", `{"input_tokens":3,"output_tokens":-2,"characters":195}`,
			counts{In: 3, Reported: neutral.UsageInputTokens, Units: chars, Unread: []string{"output_tokens"}, Counts: co}},
	} {
		body := answerWith(tc.usage)
		r, err := theCodec.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		paths := map[string]*neutral.Usage{"response": r.Usage}
		w, err := theCodec.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		jsontest.Same(t, tc.name, body, w.Body)

		d := theCodec.NewEventDecoder(bytes.NewReader([]byte("event:result\ndata:"+string(body)+"\n\n")), wire.StreamContext{})
		for {
			e, err := d.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s: stream: %v", tc.name, err)
			}
			if e.Type == neutral.SpeechEnd {
				paths["stream"] = e.Response.Usage
			}
		}
		u, _, err := theCodec.DecodeUsage([]byte(tc.usage))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		paths["DecodeUsage"] = u
		rep, err := QwenTTS.DecodeUsage([]byte(tc.usage))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		paths["API.DecodeUsage"] = &rep.Usage
		bs, err := theCodec.ScanBody(body)
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody %v %v", tc.name, err, bs.UsageErr)
		}
		paths["ScanBody"] = bs.Usage
		var sc wire.Scan
		if err := theCodec.ScanEvent(wire.RawEvent{Name: "result", Data: body}, nil, &sc); err != nil || sc.UsageErr != nil {
			t.Fatalf("%s: ScanEvent %v %v", tc.name, err, sc.UsageErr)
		}
		paths["ScanEvent"] = sc.Usage
		for p, u := range paths {
			if u == nil {
				t.Errorf("%s: %s: no usage", tc.name, p)
				continue
			}
			if got := countsOf(u); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: %s: %+v, want %+v", tc.name, p, got, tc.want)
			}
		}
	}
}

// TestUsageNotObject: a usage member that is not an object cannot be read at all.
func TestUsageNotObject(t *testing.T) {
	for _, usage := range []string{`"x"`, `[1]`, `3`} {
		body := answerWith(usage)
		if _, err := theCodec.DecodeResponse(&wire.Response{Status: 200, Body: body}); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if _, _, err := theCodec.DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("%s: DecodeUsage read it", usage)
		}
		if bs, err := theCodec.ScanBody(body); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody %+v %v", usage, bs, err)
		}
		var sc wire.Scan
		if err := theCodec.ScanEvent(wire.RawEvent{Name: "result", Data: body}, nil, &sc); err != nil || sc.UsageErr == nil {
			t.Errorf("%s: ScanEvent %v %v", usage, err, sc.UsageErr)
		}
		d := theCodec.NewEventDecoder(strings.NewReader("event:result\ndata:"+string(body)+"\n\n"), wire.StreamContext{})
		var err error
		for err == nil {
			_, err = d.Next()
		}
		if err == io.EOF {
			t.Errorf("%s: stream read", usage)
		}
	}
}

// TestUsageEncodeUnstated: a usage of another dialect writes only the counts it states: an unread count,
// a zero count it does not report and a negative one are left out, never written as 0.
func TestUsageEncodeUnstated(t *testing.T) {
	u := &neutral.Usage{OutputTokens: -3, Units: map[string]neutral.Decimal{"text_in_characters": "-1"}}
	u.AddUnread("usage.prompt_tokens", []byte(`"8"`), neutral.CountOf(neutral.UsageInputTokens))
	r := &neutral.SpeechResponse{Audio: neutral.Media{URL: "https://example.com/a.wav"}, Usage: u}
	w, err := theCodec.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "unstated", []byte(`{"output":{"audio":{"url":"https://example.com/a.wav"}},"usage":{}}`), w.Body)
	u = &neutral.Usage{Reported: neutral.UsageInputTokens}
	w, err = theCodec.EncodeResponse(&neutral.SpeechResponse{Usage: u}, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(w.Body, []byte(`"usage":{"input_tokens":0}`)) {
		t.Errorf("a reported 0: %s", w.Body)
	}
}

// TestUsageStreamLater: each event's usage is the usage so far; a later event that states a count
// unreadably leaves it out of the stream's usage (never Reported beside its unread entry), in the decoded
// stream and the forwarded one alike.
func TestUsageStreamLater(t *testing.T) {
	first := `{"request_id":"r","output":{"finish_reason":"null","audio":{"data":"AAECAw=="}},"usage":{"input_tokens":3,"output_tokens":1,"characters":10}}`
	last := string(answerWith(`{"input_tokens":"3","output_tokens":5,"characters":10}`))
	stream := "event:result\ndata:" + first + "\n\nevent:result\ndata:" + last + "\n\n"
	check := func(path string, u *neutral.Usage) {
		t.Helper()
		if u.Reported.Has(neutral.UsageInputTokens) || u.InputTokens != 0 || u.OutputTokens != 5 ||
			len(u.Unread) != 1 || u.Unread[0].Name != "input_tokens" || u.Unread[0].Count != neutral.CountOf(neutral.UsageInputTokens) {
			t.Errorf("%s: %+v", path, u)
		}
	}
	d := theCodec.NewEventDecoder(strings.NewReader(stream), wire.StreamContext{})
	var end *neutral.Usage
	for {
		e, err := d.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if e.Type == neutral.SpeechEnd {
			end = e.Response.Usage
		}
	}
	check("stream", end)
	rs := QwenTTS.NewRawStream(strings.NewReader(stream))
	for rs.Next() {
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	u := rs.Usage()
	check("raw stream", &u)
	if rs.UsageStatus() != neutral.UsagePartial || rs.UsageCountErr() == nil {
		t.Errorf("raw stream: %v %v", rs.UsageStatus(), rs.UsageCountErr())
	}
}

// TestUsageEncodeStates: a count is written where the usage states it (neutral.Usage.States): a non-zero
// count an unread entry stands for is not, a reported one is, a reported 0 is.
func TestUsageEncodeStates(t *testing.T) {
	u := &neutral.Usage{InputTokens: 7, OutputTokens: 4, Reported: neutral.UsageOutputTokens}
	u.AddUnread("usage.prompt_tokens", []byte(`"7"`), neutral.CountOf(neutral.UsageInputTokens))
	d := &wire.Diagnosis{}
	w, err := theCodec.EncodeResponse(&neutral.SpeechResponse{Usage: u}, wire.ResponseOptions{Diag: d})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(w.Body, []byte(`"usage":{"output_tokens":4}`)) {
		t.Errorf("%s", w.Body)
	}
	for _, is := range d.Issues {
		if is.Code == wire.LossUsageUnstated {
			t.Errorf("the pages require no usage member: %v", is)
		}
	}
}
