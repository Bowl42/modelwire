package metallama

import (
	"bytes"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

type tally struct {
	In, Out  int
	Reported neutral.UsageFields
	Unread   []string
}

func countsOf(u *neutral.Usage) tally {
	if u == nil {
		return tally{}
	}
	c := tally{In: u.InputTokens, Out: u.OutputTokens, Reported: u.Reported}
	for _, x := range u.Unread {
		c.Unread = append(c.Unread, x.Name)
	}
	return c
}

// streamUsage reads chunks through the stream decoder and through ScanEvent (carrying the usage from
// chunk to chunk, as a raw stream does): the end event's usage and error, and the scans' usage and
// UsageErr.
func streamUsage(t *testing.T, chunks []string) (dec *neutral.Usage, decErr error, scan *neutral.Usage, scanErr error) {
	t.Helper()
	raw := make([][]byte, len(chunks))
	for i, c := range chunks {
		raw[i] = []byte(c)
	}
	d := codec{}.NewEventDecoder(bytes.NewReader(bedrocktest.ChunkStream(t, raw)), wire.StreamContext{})
	for {
		e, err := d.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			decErr = err
			break
		}
		if e.Type == neutral.EventEnd {
			dec = e.Response.Usage
		}
	}
	for _, c := range chunks {
		var info wire.Scan
		if err := (codec{}).ScanEvent(wire.RawEvent{Name: "chunk", Data: []byte(c)}, scan, &info); err != nil {
			t.Fatal(err)
		}
		if info.UsageErr != nil {
			scanErr = info.UsageErr
		}
		if info.Usage != nil {
			scan = info.Usage
		}
	}
	return dec, decErr, scan, scanErr
}

// TestUsageUnread pins how the counts of a body, of a stream's chunks and of Bedrock's invocation
// metrics are read when a member is unknown or a count is no count: unknown members never make a count
// unread; a bad count is left out (never 0), named in Unread, the other read, alike through the decoder,
// ScanBody, the stream decoder and ScanEvent; metrics that are no object cannot be read at all.
func TestUsageUnread(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name, body string
		want       tally
		kept       string
	}{
		{"unknown members", `{"generation":"hi","prompt_token_count":5,"generation_token_count":2,"stop_reason":"stop","foo":"bar","baz":{"x":"y"}}`,
			tally{In: 5, Out: 2, Reported: in | out}, ""},
		{"prompt_token_count a string", `{"generation":"hi","prompt_token_count":"800","generation_token_count":2,"stop_reason":"stop"}`,
			tally{Out: 2, Reported: out, Unread: []string{"prompt_token_count"}}, `"prompt_token_count":"800"`},
		{"generation_token_count a fraction", `{"generation":"hi","prompt_token_count":5,"generation_token_count":2.5,"stop_reason":"stop"}`,
			tally{In: 5, Reported: in, Unread: []string{"generation_token_count"}}, `"generation_token_count":2.5`},
		{"prompt_token_count negative", `{"generation":"hi","prompt_token_count":-1,"generation_token_count":2,"stop_reason":"stop"}`,
			tally{Out: 2, Reported: out, Unread: []string{"prompt_token_count"}}, `"prompt_token_count":-1`},
	} {
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: []byte(c.body)})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		bs, err := codec{}.ScanBody([]byte(c.body))
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody %v %v", c.name, err, bs.UsageErr)
		}
		dec, decErr, scan, scanErr := streamUsage(t, []string{c.body})
		if decErr != nil || scanErr != nil {
			t.Fatalf("%s: stream %v, ScanEvent %v", c.name, decErr, scanErr)
		}
		for path, u := range map[string]*neutral.Usage{"DecodeResponse": r.Usage, "ScanBody": bs.Usage, "stream": dec, "ScanEvent": scan} {
			if got := countsOf(u); !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: %s counts %+v, want %+v", c.name, path, got, c.want)
			}
		}
		if c.kept == "" {
			continue
		}
		// written back, the count is written as it came, never as 0: in the body and on the last chunk
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if body := string(w.Body); !strings.Contains(body, c.kept) {
			t.Errorf("%s: encoded %s, want %s", c.name, body, c.kept)
		}
		if last := family.Render(runtime.TextChunk{Stop: "stop", Usage: dec}); !bytes.Contains(last, []byte(c.kept)) {
			t.Errorf("%s: last chunk %s, want %s", c.name, last, c.kept)
		}
	}

	// chunks without counts: the invocation metrics are the usage
	for _, c := range []struct {
		name, metrics string
		want          tally
		unreadable    bool
	}{
		{"unknown metrics", `{"inputTokenCount":3,"outputTokenCount":4,"invocationLatency":"x","foo":{"a":1}}`, tally{In: 3, Out: 4, Reported: in | out}, false},
		{"inputTokenCount a string", `{"inputTokenCount":"800","outputTokenCount":4}`,
			tally{Out: 4, Reported: out, Unread: []string{"amazon-bedrock-invocationMetrics.inputTokenCount"}}, false},
		{"outputTokenCount negative", `{"inputTokenCount":3,"outputTokenCount":-4}`,
			tally{In: 3, Reported: in, Unread: []string{"amazon-bedrock-invocationMetrics.outputTokenCount"}}, false},
		{"no object", `"x"`, tally{}, true},
		{"a list", `[1]`, tally{}, true},
	} {
		chunks := []string{`{"generation":"a","stop_reason":null}`, `{"generation":"b","stop_reason":"stop","amazon-bedrock-invocationMetrics":` + c.metrics + `}`}
		dec, decErr, scan, scanErr := streamUsage(t, chunks)
		u, _, uerr := codec{}.DecodeUsage([]byte(c.metrics))
		if c.unreadable {
			if decErr == nil || scanErr == nil || uerr == nil {
				t.Errorf("%s: stream %v, ScanEvent %v, DecodeUsage %v, want unreadable", c.name, decErr, scanErr, uerr)
			}
			continue
		}
		if decErr != nil || scanErr != nil || uerr != nil {
			t.Fatalf("%s: stream %v, ScanEvent %v, DecodeUsage %v", c.name, decErr, scanErr, uerr)
		}
		for path, u := range map[string]*neutral.Usage{"stream": dec, "ScanEvent": scan, "DecodeUsage": u} {
			if got := countsOf(u); !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: %s counts %+v, want %+v", c.name, path, got, c.want)
			}
		}
	}

	// the chunks' counts are the usage where they state some: metrics that cannot be read are kept only
	dec, decErr, scan, scanErr := streamUsage(t, []string{`{"generation":"a","prompt_token_count":3,"generation_token_count":4,"stop_reason":"stop","amazon-bedrock-invocationMetrics":"x"}`})
	if decErr != nil || scanErr != nil || countsOf(dec).Reported != in|out || countsOf(scan).Reported != in|out {
		t.Errorf("chunk counts with bad metrics: %+v %v, %+v %v", dec, decErr, scan, scanErr)
	}
}

// TestUsageUnreadLater pins that a count a later chunk states it could not read is no longer the one an
// earlier chunk gave (never Reported and unread at once), alike in the decoder and ScanEvent, and that
// a count no chunk states (the metrics' unread input) is never written as 0.
func TestUsageUnreadLater(t *testing.T) {
	dec, decErr, scan, scanErr := streamUsage(t, []string{
		`{"generation":"a","prompt_token_count":10,"generation_token_count":1,"stop_reason":null}`,
		`{"generation":"b","prompt_token_count":"x","generation_token_count":2,"stop_reason":"stop"}`,
	})
	want := tally{Out: 2, Reported: neutral.UsageOutputTokens, Unread: []string{"prompt_token_count"}}
	if decErr != nil || scanErr != nil || !reflect.DeepEqual(countsOf(dec), want) || !reflect.DeepEqual(countsOf(scan), want) {
		t.Errorf("stream %+v %v, ScanEvent %+v %v, want %+v", dec, decErr, scan, scanErr, want)
	}
	// ScanEvent states the event's own unread counts
	var info wire.Scan
	if err := (codec{}).ScanEvent(wire.RawEvent{Name: "chunk", Data: []byte(`{"generation":"b","prompt_token_count":"x","stop_reason":null}`)}, nil, &info); err != nil || info.UsageCountErr == nil {
		t.Errorf("UsageCountErr %v %v", info.UsageCountErr, err)
	}
	if err := (codec{}).ScanEvent(wire.RawEvent{Name: "chunk", Data: []byte(`{"generation":"c","stop_reason":null}`)}, info.Usage, &info); err != nil || info.UsageCountErr != nil {
		t.Errorf("UsageCountErr of a chunk without counts %v %v", info.UsageCountErr, err)
	}

	// the metrics' input unread, the output absent: still a usage, partial; written back without a 0
	dec, decErr, scan, scanErr = streamUsage(t, []string{`{"generation":"hi"}`,
		`{"generation":"","stop_reason":"stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":"7"}}`})
	want = tally{Unread: []string{"amazon-bedrock-invocationMetrics.inputTokenCount"}}
	if decErr != nil || scanErr != nil || !reflect.DeepEqual(countsOf(dec), want) || !reflect.DeepEqual(countsOf(scan), want) {
		t.Errorf("metrics stream %+v %v, ScanEvent %+v %v, want %+v", dec, decErr, scan, scanErr, want)
	}
	dec, _, _, _ = streamUsage(t, []string{`{"generation":"hi"}`,
		`{"generation":"","stop_reason":"stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":"7","outputTokenCount":3}}`})
	w, err := codec{}.EncodeResponse(&neutral.Response{Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}, StopReason: neutral.StopEnd, Usage: dec}, wire.ResponseOptions{})
	if err != nil || strings.Contains(string(w.Body), `"prompt_token_count"`) || !strings.Contains(string(w.Body), `"generation_token_count":3`) {
		t.Errorf("encoded %s %v", w.Body, err)
	}
	if last := family.Render(runtime.TextChunk{Stop: "stop", Usage: dec}); !bytes.Contains(last, []byte(`"prompt_token_count":null`)) {
		t.Errorf("last chunk %s", last)
	}
}

// TestUsageReadAgain pins that a count an earlier chunk could not read and a later chunk states is read
// (Reported, no longer unread), alike in the decoder and ScanEvent: the stream's usage is whole.
func TestUsageReadAgain(t *testing.T) {
	chunks := []string{`{"generation":"hi","prompt_token_count":"x"}`,
		`{"generation":"","prompt_token_count":10,"generation_token_count":3,"stop_reason":"stop"}`}
	dec, decErr, scan, scanErr := streamUsage(t, chunks)
	want := tally{In: 10, Out: 3, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}
	if decErr != nil || scanErr != nil || !reflect.DeepEqual(countsOf(dec), want) || !reflect.DeepEqual(countsOf(scan), want) {
		t.Errorf("stream %+v %v, ScanEvent %+v %v, want %+v", dec, decErr, scan, scanErr, want)
	}
	// the last chunk's scan: the stream's usage reported, the event's counts all read
	var first, last wire.Scan
	if err := (codec{}).ScanEvent(wire.RawEvent{Name: "chunk", Data: []byte(chunks[0])}, nil, &first); err != nil {
		t.Fatal(err)
	}
	if err := (codec{}).ScanEvent(wire.RawEvent{Name: "chunk", Data: []byte(chunks[1])}, first.Usage, &last); err != nil {
		t.Fatal(err)
	}
	if first.UsageCountErr == nil || last.UsageCountErr != nil || last.Usage == nil || len(last.Usage.Unread) != 0 || !last.FinalUsage {
		t.Errorf("scans %v, %v %+v", first.UsageCountErr, last.UsageCountErr, last.Usage)
	}
}

// TestEncodeUnstated pins that a usage of another dialect writes only the counts it states: a count at
// 0 not reported, or one it names unread, is left out of the body and null on the last chunk. The
// response fields of model-parameters-meta.html mark no member required, so none is a loss.
func TestEncodeUnstated(t *testing.T) {
	u := &neutral.Usage{OutputTokens: 4, Reported: neutral.UsageOutputTokens, Unread: []neutral.UnreadCount{{Name: "prompt_tokens", Value: []byte(`"9"`), Count: countIn}}}
	w, err := codec{}.EncodeResponse(&neutral.Response{Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}, StopReason: neutral.StopEnd, Usage: u}, wire.ResponseOptions{})
	if err != nil || strings.Contains(string(w.Body), "prompt_token_count") || !strings.Contains(string(w.Body), `"generation_token_count":4`) {
		t.Errorf("%s %v", w.Body, err)
	}
	if last := family.Render(runtime.TextChunk{Stop: "stop", Usage: &neutral.Usage{}}); !bytes.Contains(last, []byte(`"prompt_token_count":null,"generation_token_count":null`)) {
		t.Errorf("last chunk %s", last)
	}
}
