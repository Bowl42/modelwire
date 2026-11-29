package crosstest

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// A usage never fails the event or the body that carries it, and one count of it the dialect cannot read
// never discards the others. A count written as no count (a string, a fraction, a negative number) is
// left out of the usage, named in its Unread (Facts.UsageCountErr, RawResponse.UsageCountErr), the other
// counts read, the status partial; the event's other facts (its end, finish, text, error, model) are
// whole, and the decoders read the answer with the same counts. Only a usage that is no object cannot be
// read at all: its event's Facts.UsageErr, the stream's status unreadable. Every dialect's samples are
// read with one count of their final usage written as a string, and with their final usage written as
// no object, and compared with the samples as they came.

// intLiteral is an integer value of a JSON object: after a colon, a bracket or a comma, before a comma,
// a brace or a bracket.
var intLiteral = regexp.MustCompile(`[:\[,]\s*(-?[0-9]+)\s*[,}\]]`)

// badCounts are a usage object's versions with one integer written as a string ("12"), which no count,
// unit or charge is.
func badCounts(raw []byte) [][]byte {
	var out [][]byte
	for _, m := range intLiteral.FindAllSubmatchIndex(raw, -1) {
		s, e := m[2], m[3]
		b := append(append(append(append([]byte(nil), raw[:s]...), '"'), raw[s:e]...), '"')
		out = append(out, append(b, raw[e:]...))
	}
	return out
}

// readsUnread reports whether the dialect reads a usage object on its own with a count it cannot read
// (DecodeUsage gives it in Unread).
func readsUnread(name string, raw []byte) bool {
	d, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		return false
	}
	r, err := d.DecodeUsage(raw)
	return err == nil && len(r.Usage.Unread) > 0
}

// replaced is text with the last occurrence of old replaced by with; nil where old is not in it.
func replaced(text, old, with []byte) []byte {
	at := bytes.LastIndex(text, old)
	if at < 0 {
		return nil
	}
	return append(append(append([]byte(nil), text[:at]...), with...), text[at+len(old):]...)
}

// finalUsageAt is the index of the last event of a stream that carries its final usage as one object;
// -1 where none does.
func finalUsageAt(fs []dialect.Facts) int {
	k := -1
	for i, f := range fs {
		if f.FinalUsage && f.RawUsage != nil {
			k = i
		}
	}
	return k
}

// rawFacts reads a stream through ReadRaw: each event's facts (bytes copied), and the stream's end.
func rawFacts(a rawReading, stream []byte) ([]dialect.Facts, *dialect.RawStream) {
	raw := a.ReadRaw(upstream(stream))
	var out []dialect.Facts
	for raw.Next() {
		f := *raw.Facts()
		f.Model, f.RawUsage, f.MoreText, f.StopDetail = bytes.Clone(f.Model), bytes.Clone(f.RawUsage), nil, bytes.Clone(f.StopDetail)
		out = append(out, f)
	}
	raw.Close()
	return out, raw
}

// otherFacts reports what of an event's facts other than its usage differs.
func otherFacts(want, got dialect.Facts) string {
	switch {
	case want.Terminal != got.Terminal, want.Complete != got.Complete, want.FinalUsage != got.FinalUsage:
		return fmt.Sprintf("end: terminal %v/%v complete %v/%v final usage %v/%v", want.Terminal, got.Terminal,
			want.Complete, got.Complete, want.FinalUsage, got.FinalUsage)
	case want.Content != got.Content, want.Answer != got.Answer, want.Texts != got.Texts, want.Heartbeat != got.Heartbeat:
		return "content"
	case (want.Error == nil) != (got.Error == nil):
		return "error"
	case !bytes.Equal(want.Model, got.Model):
		return "model"
	case want.Stop != got.Stop, !bytes.Equal(want.StopDetail, got.StopDetail):
		return fmt.Sprintf("stop %q %q/%q %q", want.Stop, want.StopDetail, got.Stop, got.StopDetail)
	case want.ToolCall != got.ToolCall, want.NameOnly != got.NameOnly:
		return "tool call"
	}
	return ""
}

func TestUnreadCountKeepsEvents(t *testing.T) {
	covered := 0
	for _, c := range stackCases(t) {
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		text := read(t, c.sample.file)
		want, wraw := rawFacts(a, framed(t, c.sample, text))
		k := finalUsageAt(want)
		if wraw.Err() != nil || k < 0 {
			continue // no final usage object
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		if replaced(text, want[k].RawUsage, nil) == nil {
			t.Logf("%s: the final usage object is not in the sample's text as it is in the event", what)
			continue
		}
		// the decoder and the raw path read the stream as it came alike: they read it so with a count
		// written as a string too
		du, _, decoded := streamMetering(c.dialect, framed(t, c.sample, text))
		agree := decoded && sameCounts(du, wraw.Usage())
		found := false
		for _, bad := range badCounts(want[k].RawUsage) {
			b := framed(t, c.sample, replaced(text, want[k].RawUsage, bad))
			got, graw := rawFacts(a, b)
			if len(got) != len(want) || got[k].UsageCountErr == nil {
				switch {
				case len(got) == len(want) && got[k].UsageErr != nil:
					t.Errorf("%s: one count written as a string (%s) makes the whole usage unreadable: %v", what, bad, got[k].UsageErr)
				case readsUnread(c.dialect, bad):
					t.Errorf("%s: a count read on its own as unread (%s) is read in the stream", what, bad)
				}
				continue // a number the dialect does not read as a count
			}
			found = true
			if graw.Err() != nil {
				t.Errorf("%s: the stream fails: %v", what, graw.Err())
			}
			for i := range want {
				if d := otherFacts(want[i], got[i]); d != "" {
					t.Errorf("%s: event %d: %s", what, i, d)
				}
			}
			u := graw.Usage()
			if !got[k].Usage || got[k].UsageErr != nil || !bytes.Equal(got[k].RawUsage, bad) || graw.UsageStatus() != neutral.UsagePartial ||
				graw.UsageErr() != nil || graw.UsageCountErr() == nil || len(u.Unread) == 0 || sameCounts(u, wraw.Usage()) {
				t.Errorf("%s: usage %v, raw %s, status %s, stream usage %+v", what, got[k].Usage, got[k].RawUsage, graw.UsageStatus(), u)
			}
			gu, _, ok := streamMetering(c.dialect, b)
			switch {
			case decoded && !ok:
				t.Errorf("%s: the decoder refuses a count written as a string (%s)", what, bad)
			case agree && !sameCounts(gu, u):
				t.Errorf("%s: decoded usage %+v, forwarded %+v", what, gu, u)
			}
			break
		}
		if !found {
			t.Logf("%s: the final usage holds no count to write as a string", what)
			continue
		}
		covered++
	}
	t.Logf("%d streams read with a count of their final usage unread", covered)
}

// rawEvents reads a stream through ReadRaw: each event's data and facts (bytes copied).
func rawEvents(a rawReading, stream []byte) ([][]byte, []dialect.Facts) {
	raw := a.ReadRaw(upstream(stream))
	defer raw.Close()
	var data [][]byte
	var out []dialect.Facts
	for raw.Next() {
		f := *raw.Facts()
		f.Model, f.RawUsage, f.MoreText, f.StopDetail = bytes.Clone(f.Model), bytes.Clone(f.RawUsage), nil, bytes.Clone(f.StopDetail)
		data, out = append(data, bytes.Clone(raw.Event().Data)), append(out, f)
	}
	return data, out
}

// A count of an event's usage before the final one written as a string (each integer of each event
// before the one carrying the final usage, where the usage the decoder or the raw path reads changes with
// it): the decoded stream (its last usage, and the Accumulator's for chat streams) and the forwarded one
// give the same counts, the same unread counts and agreeing statuses, each dialect combining its events'
// reports as it states them. A count a later event reads again is no longer unread (a stream whose final
// usage restates the whole is then reported); one no later event reads stays unread, the stream partial.
func TestUnreadCountBeforeFinalEvent(t *testing.T) {
	covered, cleared := 0, 0
	dialects := map[string]bool{}
	type streamCase struct {
		dialect string
		sample  streamSample
		text    []byte
	}
	var cases []streamCase
	for _, c := range stackCases(t) {
		cases = append(cases, streamCase{c.dialect, c.sample, read(t, c.sample.file)})
	}
	// streams that report usage on every event, cumulative (a compatible API's chunks, Gemini's)
	chunk := func(content, finish string, out int) string {
		return `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{` + content +
			`},"finish_reason":` + finish + `}],"usage":{"prompt_tokens":11,"completion_tokens":` + strconv.Itoa(out) +
			`,"total_tokens":` + strconv.Itoa(11+out) + `,"prompt_tokens_details":{"cached_tokens":4}}}` + "\n\n"
	}
	gemini := func(text, finish string, out int) string {
		return `data: {"candidates":[{"content":{"parts":[{"text":"` + text + `"}],"role":"model"}` + finish + `,"index":0}],` +
			`"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":` + strconv.Itoa(out) + `,"totalTokenCount":` + strconv.Itoa(8+out) +
			`,"promptTokensDetails":[{"modality":"TEXT","tokenCount":8}]},"modelVersion":"gemini-x"}` + "\n\n"
	}
	cases = append(cases,
		streamCase{"openai.chat_completions", streamSample{as: sse}, []byte(chunk(`"content":"Hi"`, "null", 1) + chunk(`"content":" there"`, "null", 2) +
			chunk("", `"stop"`, 3) + "data: [DONE]\n\n")},
		streamCase{"google.generate_content", streamSample{as: sse}, []byte(gemini("Hi", "", 1) + gemini(" there", "", 2) +
			gemini("!", `,"finishReason":"STOP"`, 3))},
		// Llama chunks state their counts, each taken over those before it
		streamCase{"bedrock.meta_llama", streamSample{as: chunks}, []byte(`{"generation":"a","prompt_token_count":31,"generation_token_count":7,"stop_reason":null}
{"generation":"b","prompt_token_count":31,"generation_token_count":12,"stop_reason":null}
{"generation":"c","prompt_token_count":null,"generation_token_count":14,"stop_reason":"stop"}
`)})
	for _, c := range cases {
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		text := c.text
		data, want := rawEvents(a, framed(t, c.sample, text))
		k := -1 // the last event with the final usage, one object or not
		for i, f := range want {
			if f.FinalUsage {
				k = i
			}
		}
		_, wraw := rawFacts(a, framed(t, c.sample, text))
		du, _, decoded := streamMetering(c.dialect, framed(t, c.sample, text))
		if k < 0 || wraw.Err() != nil || !decoded || !sameCounts(du, wraw.Usage()) {
			continue
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		at := 0 // where the events found so far end in the text
		for i := 0; i < k; i++ {
			e := bytes.Index(text[at:], data[i])
			if e < 0 {
				break // the event's data is not in the text as it came (framed otherwise)
			}
			start := at + e
			at = start + len(data[i])
			for _, bad := range badCounts(data[i]) {
				b := framed(t, c.sample, append(append(append([]byte(nil), text[:start]...), bad...), text[at:]...))
				got, graw := rawFacts(a, b)
				gu, _, ok := streamMetering(c.dialect, b)
				ru := graw.Usage()
				unread := len(got) > i && got[i].UsageCountErr != nil
				if graw.Err() != nil || !ok || !unread && sameCounts(gu, du) && sameCounts(ru, du) {
					continue // not a count (or a number either reader refuses otherwise)
				}
				switch {
				case !sameCounts(gu, ru):
					t.Errorf("%s: event %d %s: decoded usage %+v, forwarded %+v", what, i, bad, gu, ru)
				case (graw.UsageStatus() == neutral.UsagePartial) != (len(ru.Unread) > 0) || (graw.UsageCountErr() == nil) != (len(ru.Unread) == 0):
					t.Errorf("%s: event %d %s: status %s, unread %+v", what, i, bad, graw.UsageStatus(), ru.Unread)
				}
				if chat, err := dialect.Lookup[*dialect.Chat](c.dialect); err == nil {
					s := chat.ReadStream(upstream(b))
					var acc neutral.Accumulator
					for s.Next() {
						_ = acc.Add(s.Event())
					}
					s.Close()
					if r, _ := acc.Response(); r.Usage == nil || !sameCounts(*r.Usage, ru) {
						t.Errorf("%s: event %d %s: accumulated usage %+v, forwarded %+v", what, i, bad, r.Usage, ru)
					}
				}
				covered++
				dialects[c.dialect] = true
				if len(ru.Unread) == 0 {
					cleared++
				}
			}
		}
	}
	t.Logf("%d counts of earlier events written as strings, in %d dialects; %d read again by a later event", covered, len(dialects), cleared)
}

// notObjects are values a usage member may come as that are no usage object.
var notObjects = [][]byte{[]byte(`"x"`), []byte(`[1]`)}

func TestUnreadableUsageKeepsEvents(t *testing.T) {
	covered := 0
	for _, c := range stackCases(t) {
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		text := read(t, c.sample.file)
		want, wraw := rawFacts(a, framed(t, c.sample, text))
		k := finalUsageAt(want)
		if wraw.Err() != nil || k < 0 || want[k].RawUsage[0] != '{' || replaced(text, want[k].RawUsage, nil) == nil {
			continue
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		for _, bad := range notObjects {
			got, graw := rawFacts(a, framed(t, c.sample, replaced(text, want[k].RawUsage, bad)))
			if graw.Err() != nil || len(got) != len(want) {
				t.Errorf("%s: usage %s: %d events, err %v", what, bad, len(got), graw.Err())
				continue
			}
			for i := range want {
				if d := otherFacts(want[i], got[i]); d != "" {
					t.Errorf("%s: usage %s: event %d: %s", what, bad, i, d)
				}
			}
			if got[k].Usage || got[k].UsageErr == nil || graw.UsageStatus() != neutral.UsageUnreadable || graw.UsageErr() == nil {
				t.Errorf("%s: usage %s: read %v, error %v, status %s", what, bad, got[k].Usage, got[k].UsageErr, graw.UsageStatus())
			}
		}
		covered++
	}
	t.Logf("%d streams read with a final usage that is no object", covered)
}

// bodyCases are the whole answers of every dialect that forwards them, with the samples they are read
// from.
func bodyCases(t *testing.T) []stackCase {
	var out []stackCase
	for _, d := range chatDialects {
		for _, f := range d.responses {
			out = append(out, stackCase{d.name, streamSample{file: f}})
		}
	}
	for _, ds := range [][]mediaDialect{imageDialects, videoDialects, speechDialects, transcriptionDialects, embeddingDialects, otherDialects["batches"]} {
		for _, d := range ds {
			for _, f := range samples(t, d.pkg, ".json") {
				out = append(out, stackCase{d.name, streamSample{file: f}})
			}
		}
	}
	return out
}

// scanner is a dialect that scans whole answers.
type scanner interface {
	ScanResponse(body []byte, opts ...dialect.ReadOption) (*dialect.RawResponse, error)
}

func TestUnreadCountKeepsBodies(t *testing.T) {
	covered := 0
	for _, c := range bodyCases(t) {
		a, err := dialect.Lookup[dialect.Dialect](c.dialect)
		if err != nil {
			continue
		}
		sr, ok := a.(scanner)
		if !ok {
			continue
		}
		body := read(t, c.sample.file)
		want, err := sr.ScanResponse(body)
		if err != nil || want.RawUsage() == nil {
			continue // not this dialect's answer, or no usage object
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		r, decoded := decodedResponse(c.dialect, body)
		du, _ := metering(r)
		agree := decoded && sameCounts(du, want.Usage())
		found := false
		for _, bad := range badCounts(want.RawUsage()) {
			b := replaced(body, want.RawUsage(), bad)
			got, err := sr.ScanResponse(b)
			if err != nil {
				t.Errorf("%s: the body is refused: %v", what, err)
				break
			}
			if got.UsageCountErr() == nil {
				switch {
				case got.UsageErr() != nil:
					t.Errorf("%s: one count written as a string (%s) makes the whole usage unreadable: %v", what, bad, got.UsageErr())
				case readsUnread(c.dialect, bad):
					t.Errorf("%s: a count read on its own as unread (%s) is read in the body", what, bad)
				}
				continue
			}
			found = true
			u := got.Usage()
			if !bytes.Equal(got.Model(), want.Model()) || got.UsageStatus() != neutral.UsagePartial || got.UsageErr() != nil ||
				!bytes.Equal(got.RawUsage(), bad) || len(u.Unread) == 0 || sameCounts(u, want.Usage()) || !bytes.Equal(got.Body(), b) {
				t.Errorf("%s: model %s/%s, status %s, raw %s, usage %+v", what, got.Model(), want.Model(), got.UsageStatus(), got.RawUsage(), u)
			}
			gr, ok := decodedResponse(c.dialect, b)
			gu, _ := metering(gr)
			switch {
			case decoded && !ok:
				t.Errorf("%s: the decoder refuses a count written as a string (%s)", what, bad)
			case agree && !sameCounts(gu, u):
				t.Errorf("%s: decoded usage %+v, scanned %+v", what, gu, u)
			}
			break
		}
		if !found {
			t.Logf("%s: the usage holds no count to write as a string", what)
			continue
		}
		covered++
	}
	t.Logf("%d bodies read with a count of their usage unread", covered)
}

func TestUnreadableUsageKeepsBodies(t *testing.T) {
	covered := 0
	for _, c := range bodyCases(t) {
		a, err := dialect.Lookup[dialect.Dialect](c.dialect)
		if err != nil {
			continue
		}
		sr, ok := a.(scanner)
		if !ok {
			continue
		}
		body := read(t, c.sample.file)
		want, err := sr.ScanResponse(body)
		if err != nil || want.RawUsage() == nil || want.RawUsage()[0] != '{' {
			continue
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		for _, bad := range notObjects {
			b := replaced(body, want.RawUsage(), bad)
			got, err := sr.ScanResponse(b)
			if err != nil {
				t.Errorf("%s: usage %s: the body is refused: %v", what, bad, err)
				continue
			}
			if !bytes.Equal(got.Model(), want.Model()) || got.UsageStatus() != neutral.UsageUnreadable || got.UsageErr() == nil ||
				!bytes.Equal(got.RawUsage(), bad) || !sameCounts(got.Usage(), neutral.Usage{}) || !bytes.Equal(got.Body(), b) {
				t.Errorf("%s: usage %s: model %s/%s, status %s, raw %s, usage %+v", what, bad, got.Model(), want.Model(), got.UsageStatus(), got.RawUsage(), got.Usage())
			}
		}
		covered++
	}
	t.Logf("%d bodies read with a usage that is no object", covered)
}

// A stream assembled into a whole body (BodyAssembler) whose final usage has a count written as a
// string is assembled and read all the same: its body's usage partial, the count unread.
func TestUnreadCountAssembled(t *testing.T) {
	covered := 0
	for _, c := range stackCases(t) {
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		asm, ok := a.(interface {
			NewBodyAssembler(opts ...dialect.ReadOption) (*dialect.BodyAssembler, error)
			Assembles() bool
		})
		if !ok || !asm.Assembles() {
			continue
		}
		text := read(t, c.sample.file)
		want, _ := rawFacts(a, framed(t, c.sample, text))
		k := finalUsageAt(want)
		if k < 0 || replaced(text, want[k].RawUsage, nil) == nil {
			continue
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		found := false
		for _, bad := range badCounts(want[k].RawUsage) {
			b := framed(t, c.sample, replaced(text, want[k].RawUsage, bad))
			ba, err := asm.NewBodyAssembler()
			if err != nil {
				t.Fatal(err)
			}
			raw := a.NewRawStream(bytes.NewReader(b))
			var addErr error
			for raw.Next() && addErr == nil {
				addErr = ba.Add(*raw.Event())
			}
			raw.Close()
			if addErr != nil {
				t.Errorf("%s: an event is refused: %v", what, addErr)
				break
			}
			r, err := ba.Response()
			if err != nil {
				t.Errorf("%s: no body: %v", what, err)
				break
			}
			if r.UsageCountErr() == nil {
				if r.UsageErr() != nil {
					t.Errorf("%s: one count written as a string (%s) makes the whole usage unreadable: %v", what, bad, r.UsageErr())
				}
				continue
			}
			found = true
			if r.UsageStatus() != neutral.UsagePartial || len(r.Usage().Unread) == 0 {
				t.Errorf("%s: status %s, usage %+v", what, r.UsageStatus(), r.Usage())
			}
			break
		}
		if !found {
			t.Logf("%s: the final usage holds no count to write as a string", what)
			continue
		}
		covered++
	}
	t.Logf("%d streams assembled with a count of their final usage unread", covered)
}

// The gateway's case: a message_delta, and a response.completed, whose output count is written 12.0,
// scanned one at a time (EventScanner): the event comes back with its finish and end, its usage read but
// for the output count, which is named unread, and the stream's usage partial.
func TestUnreadCountScanned(t *testing.T) {
	for name, evs := range map[string][]dialect.RawEvent{
		"anthropic.messages": {
			{Name: "message_start", Data: []byte(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":25,"output_tokens":1}}}`)},
			{Name: "message_delta", Data: []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":12.0,"cache_read_input_tokens":40}}`)},
			{Name: "message_stop", Data: []byte(`{"type":"message_stop"}`)},
		},
		"openai.responses": {
			{Name: "response.completed", Data: []byte(`{"type":"response.completed","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-6-sol","output":[],"usage":{"input_tokens":10,"output_tokens":12.0,"total_tokens":22}}}`)},
		},
	} {
		a, err := dialect.Lookup[rawReading](name)
		if err != nil {
			t.Fatal(err)
		}
		s, err := a.NewEventScanner()
		if err != nil {
			t.Fatal(err)
		}
		var unread dialect.Facts
		for _, ev := range evs {
			if _, err := s.Scan(ev); err != nil {
				t.Fatalf("%s: %s: %v", name, ev.Name, err)
			}
			if f := s.Facts(); f.UsageCountErr != nil {
				unread = *f
			}
		}
		u := s.Usage()
		if unread.UsageCountErr == nil || unread.UsageErr != nil || !unread.Usage || !unread.FinalUsage || !s.Ended() ||
			s.UsageStatus() != neutral.UsagePartial || s.UsageCountErr() == nil || !slices.Equal(unreadNames(u), []string{"output_tokens"}) {
			t.Errorf("%s: %+v, ended %v, status %s, usage %+v", name, unread, s.Ended(), s.UsageStatus(), u)
		}
		if u.InputTokens == 0 || (name == "anthropic.messages") != (u.CacheReadTokens == 40) {
			t.Errorf("%s: the other counts lost: %+v", name, u)
		}
		if name == "openai.responses" && (!unread.Terminal || string(unread.Model) != "gpt-6-sol" || u.Reported.Has(neutral.UsageOutputTokens)) {
			t.Errorf("%s: the event's facts lost: %+v, usage %+v", name, unread, u)
		}
		if err := s.AddUsage(charge); name == "openai.responses" && err != nil {
			t.Errorf("%s: AddUsage to a partial final usage: %v", name, err)
		}
		s.Release()
	}
}

// Every number a dialect meters an answer by, wherever it is read from (the usage object, a top-level
// count, a tool count, a duration, a list of images), is read strictly and alone: written as a string, it
// is left out and named unread on the raw paths and by the decoder alike, the usage partial, the event and
// the body whole, the other counts read; never a count of 0, a fallback, nor the whole usage lost. A
// number is a metering one where the answer's usage changes with it: every member number of every sample
// is changed (a 1 written before it), and where the usage follows, written as a string.

// memberNumber is a number that is the value of an object's member: after a colon, before a comma, a
// brace or a bracket.
var memberNumber = regexp.MustCompile(`:\s*([0-9]+(?:\.[0-9]+)?)\s*[,}\]]`)

// numberEdits are a text's versions with one member number changed (a 1 before it) and the same
// number written as a string.
func numberEdits(text []byte) (changed, quoted [][]byte) {
	edit := func(s, e int, with string) []byte {
		return append(append(append([]byte(nil), text[:s]...), with...), text[e:]...)
	}
	for _, m := range memberNumber.FindAllSubmatchIndex(text, -1) {
		s, e := m[2], m[3]
		changed = append(changed, edit(s, e, "1"+string(text[s:e])))
		quoted = append(quoted, edit(s, e, `"`+string(text[s:e])+`"`))
	}
	return changed, quoted
}

// sameCounts reports whether two usages count the same, whatever their objects as they came and the
// members they keep.
func sameCounts(a, b neutral.Usage) bool {
	a.Raw, b.Raw, a.Extra, b.Extra = nil, nil, nil, nil
	return reflect.DeepEqual(a, b)
}

// decodes reports whether the dialect's decoder reads a body (DecodeResponse), or a stream to its end
// (ReadStream).
func decodes(name string, b []byte, stream bool) bool {
	d, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		return false
	}
	v := reflect.ValueOf(d)
	if !stream {
		_, ok := decodedResponse(name, b)
		return ok
	}
	s := v.MethodByName("ReadStream").Call([]reflect.Value{reflect.ValueOf(upstream(b))})[0]
	for s.MethodByName("Next").Call(nil)[0].Bool() {
	}
	defer s.MethodByName("Close").Call(nil)
	return s.MethodByName("Err").Call(nil)[0].IsNil()
}

// decodedResponse is the response the dialect's decoder reads from a body (DecodeResponse); ok false where it
// refuses the body.
func decodedResponse(name string, b []byte) (reflect.Value, bool) {
	d, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		return reflect.Value{}, false
	}
	out := reflect.ValueOf(d).MethodByName("DecodeResponse").Call([]reflect.Value{reflect.ValueOf(http.Header{}), reflect.ValueOf(b)})
	if !out[1].IsNil() {
		return reflect.Value{}, false
	}
	return out[0], true
}

// metering is what a decoded response is billed by: its usage's counts and the length it states
// (Seconds, which a speech or transcription answer is billed by where its usage does not say).
func metering(r reflect.Value) (neutral.Usage, string) {
	var u neutral.Usage
	var secs string
	for r.Kind() == reflect.Pointer && !r.IsNil() {
		r = r.Elem()
	}
	if r.Kind() != reflect.Struct {
		return u, secs
	}
	if f := r.FieldByName("Usage"); f.IsValid() && f.Kind() == reflect.Pointer && !f.IsNil() {
		if p, ok := f.Interface().(*neutral.Usage); ok {
			u = *p
		}
	}
	if f := r.FieldByName("Seconds"); f.IsValid() && f.Kind() == reflect.Pointer && !f.IsNil() {
		secs = fmt.Sprint(f.Elem().Interface())
	}
	return u, secs
}

// streamMetering is what the dialect's decoder reads a stream to be billed by: the last usage its events
// carry and the length its end's response states; ok false where it refuses the stream.
func streamMetering(name string, b []byte) (u neutral.Usage, secs string, ok bool) {
	d, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		return u, secs, false
	}
	s := reflect.ValueOf(d).MethodByName("ReadStream").Call([]reflect.Value{reflect.ValueOf(upstream(b))})[0]
	defer s.MethodByName("Close").Call(nil)
	for s.MethodByName("Next").Call(nil)[0].Bool() {
		ev := s.MethodByName("Event").Call(nil)[0]
		for ev.Kind() == reflect.Pointer && !ev.IsNil() {
			ev = ev.Elem()
		}
		if ev.Kind() != reflect.Struct {
			continue
		}
		if eu, _ := metering(ev); !sameCounts(eu, neutral.Usage{}) {
			u = eu
		}
		if r := ev.FieldByName("Response"); r.IsValid() {
			ru, rs := metering(r)
			if !sameCounts(ru, neutral.Usage{}) {
				u = ru
			}
			if rs != "" {
				secs = rs
			}
		}
	}
	return u, secs, s.MethodByName("Err").Call(nil)[0].IsNil()
}

// enclosing are the objects of a text around position at, innermost first: their spans (start, end).
func enclosing(text []byte, at int) [][2]int {
	var opens []int
	in := false
	for i := 0; i < at; i++ {
		switch c := text[i]; {
		case in && c == '\\':
			i++
		case c == '"':
			in = !in
		case in:
		case c == '{':
			opens = append(opens, i)
		case c == '}' && len(opens) > 0:
			opens = opens[:len(opens)-1]
		}
	}
	var out [][2]int
	for k := len(opens) - 1; k >= 0; k-- {
		depth, in := 0, false
		for i := opens[k]; i < len(text); i++ {
			c := text[i]
			switch {
			case in && c == '\\':
				i++
			case c == '"':
				in = !in
			case in:
			case c == '{':
				depth++
			case c == '}':
				if depth--; depth == 0 {
					out = append(out, [2]int{opens[k], i + 1})
					i = len(text)
				}
			}
		}
	}
	return out
}

// inUsageObject reports whether the number at position at of text (quoted the same number written as a
// string) is a count of an object the dialect reads as a usage object (DecodeUsage): one it reads as it
// is written and reads with the count unread with the number written as a string.
func inUsageObject(name string, text, quoted []byte, at int) bool {
	d, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		return false
	}
	for _, sp := range enclosing(text, at) {
		obj := text[sp[0]:sp[1]]
		if _, err := d.DecodeUsage(obj); err != nil {
			continue
		}
		if readsUnread(name, quoted[sp[0]:sp[1]+2]) {
			return true
		}
	}
	return false
}

// finalEvent spans, in the sample's text, the usage object of the last event that carries the stream's
// final usage as one object (the object the stream's final usage is read from, which a count of an
// earlier event's does not change); zero where none does or it is not in the text as it came.
func finalEvent(a rawReading, stream, text []byte) [2]int {
	raw := a.ReadRaw(upstream(stream))
	defer raw.Close()
	var data, usage []byte
	for raw.Next() {
		if f := raw.Facts(); f.FinalUsage && f.RawUsage != nil {
			data, usage = bytes.Clone(raw.Event().Data), bytes.Clone(f.RawUsage)
		}
	}
	at := bytes.LastIndex(text, data)
	if data == nil || at < 0 {
		return [2]int{}
	}
	if u := bytes.LastIndex(data, usage); u >= 0 {
		return [2]int{at + u, at + u + len(usage)}
	}
	return [2]int{}
}

func TestMeteringNumbersStrictInStreams(t *testing.T) {
	covered, fields := 0, 0
	for _, c := range stackCases(t) {
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		text := read(t, c.sample.file)
		want, wraw := rawFacts(a, framed(t, c.sample, text))
		if wraw.Err() != nil || wraw.UsageErr() != nil || wraw.UsageCountErr() != nil {
			continue
		}
		du, ds, decoded := streamMetering(c.dialect, framed(t, c.sample, text))
		agree := decoded && sameCounts(du, wraw.Usage())
		final := finalEvent(a, framed(t, c.sample, text), text) // where the final usage is read from
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		changed, quoted := numberEdits(text)
		n := 0
		for i := range changed {
			// a metering number: the decoded usage or length follows it (whether the raw scan reads it
			// or not), or the raw usage does
			_, graw := rawFacts(a, framed(t, c.sample, changed[i]))
			rawFollows := graw.Err() == nil && graw.UsageErr() == nil && !sameCounts(graw.Usage(), wraw.Usage())
			decFollows := false
			if decoded {
				if gu, gs, ok := streamMetering(c.dialect, framed(t, c.sample, changed[i])); ok {
					decFollows = !sameCounts(gu, du) || gs != ds
				}
			}
			at := memberNumber.FindAllSubmatchIndex(text, -1)[i]
			inFinal := at[2] >= final[0] && at[3] <= final[1] && inUsageObject(c.dialect, text, quoted[i], at[2])
			if !rawFollows && !decFollows && !inFinal {
				continue // not a number the usage follows, nor a count of a usage object
			}
			n++
			b := framed(t, c.sample, quoted[i])
			got, graw := rawFacts(a, b)
			field := string(text[max(0, at[2]-40):at[3]])
			u := graw.Usage()
			switch {
			case graw.Err() != nil:
				t.Errorf("%s: a metering number written as a string (…%s) fails the stream: %v", what, field, graw.Err())
				continue
			case graw.UsageErr() != nil || graw.UsageCountErr() == nil || graw.UsageStatus() != neutral.UsagePartial || len(u.Unread) == 0:
				t.Errorf("%s: a metering number written as a string (…%s): usage %+v, status %s, unreadable %v", what, field, u, graw.UsageStatus(), graw.UsageErr())
				continue
			case len(got) != len(want):
				t.Errorf("%s: …%s: %d events, want %d", what, field, len(got), len(want))
				continue
			}
			for k := range want {
				if d := otherFacts(want[k], got[k]); d != "" {
					t.Errorf("%s: …%s: event %d: %s", what, field, k, d)
				}
				if got[k].UsageErr != nil {
					t.Errorf("%s: …%s: event %d has its usage unreadable: %v", what, field, k, got[k].UsageErr)
				}
			}
			if decoded {
				gu, _, ok := streamMetering(c.dialect, b)
				switch {
				case !ok:
					t.Errorf("%s: the decoder refuses a metering number written as a string (…%s)", what, field)
				case len(gu.Unread) == 0:
					t.Errorf("%s: the decoder reads a metering number written as a string (…%s) as none unread: %+v", what, field, gu)
				case agree && !sameCounts(gu, u):
					t.Errorf("%s: …%s: decoded usage %+v, forwarded %+v", what, field, gu, u)
				}
			}
		}
		if n > 0 {
			covered, fields = covered+1, fields+n
		}
	}
	t.Logf("%d streams, %d metering numbers written as strings", covered, fields)
}

func TestMeteringNumbersStrictInBodies(t *testing.T) {
	covered, fields := 0, 0
	for _, c := range bodyCases(t) {
		a, err := dialect.Lookup[dialect.Dialect](c.dialect)
		if err != nil {
			continue
		}
		sr, ok := a.(scanner)
		if !ok {
			continue
		}
		body := read(t, c.sample.file)
		want, err := sr.ScanResponse(body)
		if err != nil || want.UsageErr() != nil || want.UsageCountErr() != nil {
			continue
		}
		r, decoded := decodedResponse(c.dialect, body)
		du, ds := metering(r)
		agree := decoded && sameCounts(du, want.Usage())
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		changed, quoted := numberEdits(body)
		n := 0
		for i := range changed {
			// a metering number: the decoded usage or length follows it (whether the raw scan reads it
			// or not), or the raw usage does
			g, err := sr.ScanResponse(changed[i])
			rawFollows := err == nil && g.UsageErr() == nil && !sameCounts(g.Usage(), want.Usage())
			decFollows := false
			if decoded {
				if gr, ok := decodedResponse(c.dialect, changed[i]); ok {
					gu, gs := metering(gr)
					decFollows = !sameCounts(gu, du) || gs != ds
				}
			}
			if !rawFollows && !decFollows {
				continue
			}
			n++
			at := memberNumber.FindAllSubmatchIndex(body, -1)[i]
			field := string(body[max(0, at[2]-40):at[3]])
			got, err := sr.ScanResponse(quoted[i])
			switch {
			case err != nil:
				t.Errorf("%s: a metering number written as a string (…%s) refuses the body: %v", what, field, err)
				continue
			case got.UsageErr() != nil || got.UsageCountErr() == nil || got.UsageStatus() != neutral.UsagePartial || len(got.Usage().Unread) == 0:
				t.Errorf("%s: a metering number written as a string (…%s): usage %+v, status %s, unreadable %v", what, field, got.Usage(), got.UsageStatus(), got.UsageErr())
			case !bytes.Equal(got.Model(), want.Model()) || !bytes.Equal(got.Body(), quoted[i]):
				t.Errorf("%s: …%s: model %s/%s", what, field, got.Model(), want.Model())
			}
			if decoded {
				gr, ok := decodedResponse(c.dialect, quoted[i])
				gu, gs := metering(gr)
				switch {
				case !ok:
					t.Errorf("%s: the decoder refuses a metering number written as a string (…%s)", what, field)
				case len(gu.Unread) == 0:
					t.Errorf("%s: the decoder reads a metering number written as a string (…%s) as none unread: %+v, seconds %s", what, field, gu, gs)
				case agree && !sameCounts(gu, got.Usage()):
					t.Errorf("%s: …%s: decoded usage %+v, scanned %+v", what, field, gu, got.Usage())
				}
			}
		}
		if n > 0 {
			covered, fields = covered+1, fields+n
		}
	}
	t.Logf("%d bodies, %d metering numbers written as strings", covered, fields)
}

// A Responses answer whose tool_usage.web_search.num_requests is no count, with token usage that is
// whole and web_search_call items: the web search count is left out (never the items' count in its place)
// and named unread, the token counts read, as a whole body, on each terminal event and decoded alike.
func TestUnreadToolUsage(t *testing.T) {
	const name = "openai.responses"
	d, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		t.Fatal(err)
	}
	sr := d.(scanner)
	a, err := dialect.Lookup[rawReading](name)
	if err != nil {
		t.Fatal(err)
	}
	response := func(status, n string) string {
		return `{"id":"resp_1","object":"response","status":"` + status + `","model":"gpt-6-sol","output":[` +
			`{"type":"web_search_call","id":"ws_1","status":"completed"},{"type":"web_search_call","id":"ws_2","status":"completed"}],` +
			`"usage":{"input_tokens":10,"output_tokens":12,"total_tokens":22},"tool_usage":{"web_search":{"num_requests":` + n + `}}}`
	}
	partial := func(u neutral.Usage) bool {
		_, web := u.ToolUses["web_search"]
		return !web && u.InputTokens == 10 && u.OutputTokens == 12 && slices.Equal(unreadNames(u), []string{"tool_usage.web_search.num_requests"})
	}
	for _, n := range []string{`"3"`, `3.0`, `{}`, `-1`} {
		body := []byte(response("completed", n))
		r, err := sr.ScanResponse(body)
		switch {
		case err != nil:
			t.Errorf("num_requests %s: the body is refused: %v", n, err)
		case r.UsageErr() != nil || r.UsageCountErr() == nil || r.UsageStatus() != neutral.UsagePartial || !partial(r.Usage()) || string(r.Model()) != "gpt-6-sol":
			t.Errorf("num_requests %s: usage %+v, status %s, model %s", n, r.Usage(), r.UsageStatus(), r.Model())
		}
		if dr, ok := decodedResponse(name, body); !ok {
			t.Errorf("num_requests %s: the decoder refuses the body", n)
		} else if u, _ := metering(dr); !partial(u) {
			t.Errorf("num_requests %s: decoded usage %+v", n, u)
		}
		for _, typ := range []string{"response.completed", "response.incomplete", "response.failed"} {
			status := map[string]string{"response.completed": "completed", "response.incomplete": "incomplete", "response.failed": "failed"}[typ]
			stream := func(n string) []byte {
				return []byte("event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"gpt-6-sol\",\"output\":[]}}\n\n" +
					"event: " + typ + "\ndata: {\"type\":\"" + typ + "\",\"sequence_number\":1,\"response\":" + response(status, n) + "}\n\n")
			}
			want, wraw := rawFacts(a, stream("3"))
			got, graw := rawFacts(a, stream(n))
			// a failed response ends its stream with the response's error, whatever its usage
			if (wraw.Err() != nil) != (typ == "response.failed") || wraw.UsageErr() != nil || wraw.Usage().ToolUses["web_search"] != 3 {
				t.Fatalf("%s: the stream with a count: %v, usage %+v", typ, wraw.Err(), wraw.Usage())
			}
			if (graw.Err() != nil) != (wraw.Err() != nil) || len(got) != len(want) {
				t.Errorf("%s num_requests %s: %d events, err %v", typ, n, len(got), graw.Err())
				continue
			}
			end := got[len(got)-1]
			if end.UsageCountErr == nil || end.UsageErr != nil || !end.Usage || !end.FinalUsage || !end.Terminal || string(end.Model) != "gpt-6-sol" ||
				graw.UsageStatus() != neutral.UsagePartial || !partial(graw.Usage()) {
				t.Errorf("%s num_requests %s: %+v, stream usage %+v, status %s", typ, n, end, graw.Usage(), graw.UsageStatus())
			}
			if d := otherFacts(want[len(want)-1], end); d != "" {
				t.Errorf("%s num_requests %s: %s", typ, n, d)
			}
			if typ == "response.completed" {
				if u, _, ok := streamMetering(name, stream(n)); !ok || !partial(u) {
					t.Errorf("%s num_requests %s: decoded %v, usage %+v", typ, n, ok, u)
				}
			}
		}
	}
}

// A Llama chunk whose top-level counts are no counts is read whole (its text, its stop) with those counts
// left out and named unread, the others read, also after chunks whose counts were read; its body
// likewise; the decoder reads both alike.
func TestUnreadLlamaCounts(t *testing.T) {
	const name = "bedrock.meta_llama"
	a, err := dialect.Lookup[rawReading](name)
	if err != nil {
		t.Fatal(err)
	}
	chunk := func(text, in, out, stop string) string {
		return `{"generation":"` + text + `","prompt_token_count":` + in + `,"generation_token_count":` + out + `,"stop_reason":` + stop + "}\n"
	}
	s := streamSample{as: chunks}
	for _, c := range []struct {
		what, stream string
		at           int // the chunk with the bad count
		unread       string
	}{
		{"first chunk", chunk("a", `"31"`, `7`, `null`) + chunk("b", `null`, `12`, `"stop"`), 0, "prompt_token_count"},
		{"after valid usage", chunk("a", `31`, `7`, `null`) + chunk("b", `null`, `"12"`, `"stop"`), 1, "generation_token_count"},
		{"a fraction", chunk("a", `31`, `7`, `null`) + chunk("b", `null`, `12.5`, `"stop"`), 1, "generation_token_count"},
	} {
		b := framed(t, s, []byte(c.stream))
		got, graw := rawFacts(a, b)
		if graw.Err() != nil || len(got) != 2 {
			t.Errorf("%s: %d events, err %v", c.what, len(got), graw.Err())
			continue
		}
		bad, u := got[c.at], graw.Usage()
		if bad.UsageCountErr == nil || bad.UsageErr != nil || !bad.Usage || !bad.Content || graw.UsageStatus() != neutral.UsagePartial ||
			graw.UsageCountErr() == nil || !slices.Contains(unreadNames(u), c.unread) {
			t.Errorf("%s: %+v, status %s, usage %+v", c.what, bad, graw.UsageStatus(), u)
		}
		if !got[1].Terminal {
			t.Errorf("%s: the stream's end is lost: %+v", c.what, got[1])
		}
		if du, _, ok := streamMetering(name, b); !ok || !slices.Contains(unreadNames(du), c.unread) {
			t.Errorf("%s: decoded %v, usage %+v", c.what, ok, du)
		}
	}
	d, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		t.Fatal(err)
	}
	sr := d.(scanner)
	for _, c := range []struct{ body, unread string }{{chunk("hi", `31`, `"7"`, `"stop"`), "generation_token_count"}, {chunk("hi", `31.5`, `7`, `"stop"`), "prompt_token_count"}} {
		r, err := sr.ScanResponse([]byte(c.body))
		if err != nil || r.UsageErr() != nil || r.UsageStatus() != neutral.UsagePartial || !slices.Equal(unreadNames(r.Usage()), []string{c.unread}) {
			t.Errorf("%s: err %v, usage %+v, status %s", c.body, err, r.Usage(), r.UsageStatus())
		}
		dr, ok := decodedResponse(name, []byte(c.body))
		if du, _ := metering(dr); !ok || !sameCounts(du, r.Usage()) {
			t.Errorf("%s: decoded %v, usage %+v; scanned %+v", c.body, ok, du, r.Usage())
		}
	}
}

// The decoders alike: every member number of every dialect's whole answers (those forwarded raw and those
// only decoded) that the decoded response's usage or length follows is, written as a string, left out
// and named unread, the answer decoded all the same.
func TestMeteringNumbersStrictDecoded(t *testing.T) {
	covered, fields := 0, 0
	for _, c := range bodyCases(t) {
		body := read(t, c.sample.file)
		r, ok := decodedResponse(c.dialect, body)
		if !ok {
			continue
		}
		wu, ws := metering(r)
		if len(wu.Unread) > 0 {
			continue
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		changed, quoted := numberEdits(body)
		n := 0
		for i := range changed {
			g, ok := decodedResponse(c.dialect, changed[i])
			if !ok {
				continue
			}
			if gu, gs := metering(g); sameCounts(gu, wu) && gs == ws {
				continue // not a number the answer is billed by
			}
			n++
			at := memberNumber.FindAllSubmatchIndex(body, -1)[i]
			field := body[max(0, at[2]-40):at[3]]
			g, ok = decodedResponse(c.dialect, quoted[i])
			if !ok {
				t.Errorf("%s: the decoder refuses a metering number written as a string (…%s)", what, field)
				continue
			}
			if gu, gs := metering(g); len(gu.Unread) == 0 || sameCounts(gu, wu) && gs == ws {
				t.Errorf("%s: the decoder reads a metering number written as a string (…%s): usage %+v, seconds %s", what, field, gu, gs)
			}
		}
		if n > 0 {
			covered, fields = covered+1, fields+n
		}
	}
	t.Logf("%d bodies decoded, %d metering numbers written as strings", covered, fields)
}

// Metering read outside a usage object where no sample has it to change: a header's units, an answer's
// image count, a charge, a duration in milliseconds. Each answer is decoded as it is written, and with the
// number written otherwise decoded all the same, the number left out and named unread: never read as
// none, nor refused.
func TestMeteringStrictOutsideSamples(t *testing.T) {
	errNoMetering := errors.New("the answer is read with no metering")
	errUnread := errors.New("the answer is read with metering unread")
	filetranscription := string(read(t, "../dashscope/filetranscription/testdata/result.json"))
	for _, c := range []struct {
		dialect    string
		header     string // X-Fal-Billable-Units
		good, bad  string
		resultFile bool
	}{
		{dialect: "fal.queue_images", header: "2", good: `{"images":[{"url":"https://x/a.png"}]}`},
		{dialect: "fal.queue_images", header: "two", good: `{"images":[{"url":"https://x/a.png"}]}`},
		{dialect: "minimax.image", good: `{"id":"1","data":{"image_urls":["https://x/1.jpeg"]},"metadata":{"success_count":"1"},"base_resp":{"status_code":0,"status_msg":"success"}}`,
			bad: `{"id":"1","data":{"image_urls":["https://x/1.jpeg"]},"metadata":{"success_count":"one"},"base_resp":{"status_code":0,"status_msg":"success"}}`},
		{dialect: "openai.embeddings", good: `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"m","usage":{"prompt_tokens":3,"total_tokens":3,"cost":0.0001}}`,
			bad: `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"model":"m","usage":{"prompt_tokens":3,"total_tokens":3,"cost":"0.0001"}}`},
		{dialect: "volcspeech.tts_sync", good: `{"reqid":"r","code":3000,"operation":"query","message":"Success","sequence":-1,"data":"UklGRg==","addition":{"duration":"1960"}}`,
			bad: `{"reqid":"r","code":3000,"operation":"query","message":"Success","sequence":-1,"data":"UklGRg==","addition":{"duration":"1.96s"}}`},
		{dialect: "volcspeech.asr_flash", good: `{"audio_info": {"duration": 2499}, "result": {"text": "x"}}`,
			bad: `{"audio_info": {"duration": "2499"}, "result": {"text": "x"}}`},
		{dialect: "dashscope.file_transcription", resultFile: true, good: filetranscription,
			bad: strings.Replace(filetranscription, `"original_duration_in_milliseconds":3834`, `"original_duration_in_milliseconds":"3834"`, 1)},
	} {
		d, err := dialect.Lookup[dialect.Dialect](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		read := func(body, units string) error {
			h := http.Header{}
			if units != "" {
				h.Set("X-Fal-Billable-Units", units)
			}
			var out []reflect.Value
			if c.resultFile {
				resp := upstream([]byte(body))
				resp.Header = h
				out = reflect.ValueOf(d).MethodByName("ReadResultFile").Call([]reflect.Value{reflect.ValueOf(resp)})
			} else {
				out = reflect.ValueOf(d).MethodByName("DecodeResponse").Call([]reflect.Value{reflect.ValueOf(h), reflect.ValueOf([]byte(body))})
			}
			if e := out[1]; !e.IsNil() {
				return e.Interface().(error)
			}
			u, secs := metering(out[0])
			switch {
			case len(u.Unread) > 0:
				return errUnread
			case sameCounts(u, neutral.Usage{}) && secs == "":
				return errNoMetering
			}
			return nil
		}
		bad, units := c.bad, ""
		if c.header != "" {
			if err := read(c.good, "2"); err != nil {
				t.Errorf("%s: units 2: %v", c.dialect, err)
			}
			bad, units = c.good, c.header
			if c.header == "2" {
				continue
			}
		} else if err := read(c.good, ""); err != nil {
			t.Errorf("%s: %v", c.dialect, err)
		}
		if err := read(bad, units); !errors.Is(err, errUnread) {
			t.Errorf("%s: a metering number written otherwise (%s %s): %v", c.dialect, units, bad, err)
		}
	}
}

// The re-review's cases, each where the usage object itself is whole: an audio length the call is
// billed by that is no count (DashScope's MiniMax speech, MiniMax t2a), Bedrock invocation metrics that
// are no counts after chunks whose counts were read, and a Responses tool count that is none, whose body
// keeps its usage object as it came: each leaves out that number alone, named unread, the usage's own
// counts read.
func TestUnreadBesideWholeUsage(t *testing.T) {
	scan := func(name string) func([]byte) (*dialect.RawResponse, error) {
		d, err := dialect.Lookup[dialect.Dialect](name)
		if err != nil {
			t.Fatal(err)
		}
		sr := d.(scanner)
		return func(b []byte) (*dialect.RawResponse, error) { return sr.ScanResponse(b) }
	}
	lengths := regexp.MustCompile(`"audio_length":\s*([0-9]+)`)
	for _, c := range []struct{ name, pkg, unread string }{{"dashscope.minimax_speech", "dashscope/minimaxspeech", "output.extra_info.audio_length"},
		{"minimax.t2a", "minimax/t2a", "audio_length"}} {
		whole, err := scan(c.name)(read(t, "../"+c.pkg+"/testdata/response.json"))
		if err != nil {
			t.Fatal(err)
		}
		body := lengths.ReplaceAll(read(t, "../"+c.pkg+"/testdata/response.json"), []byte(`"audio_length": "$1"`))
		r, err := scan(c.name)(body)
		if err != nil || r.UsageErr() != nil || r.UsageStatus() != neutral.UsagePartial || !slices.Contains(unreadNames(r.Usage()), c.unread) ||
			r.RawUsage() == nil || sameCounts(r.Usage(), whole.Usage()) {
			t.Errorf("%s: body: err %v, usage %+v, status %s, raw %s", c.name, err, r.Usage(), r.UsageStatus(), r.RawUsage())
		}
		if dr, ok := decodedResponse(c.name, body); !ok {
			t.Errorf("%s: the decoder refuses an audio length written as a string", c.name)
		} else if u, secs := metering(dr); !slices.Contains(unreadNames(u), c.unread) || secs != "" {
			t.Errorf("%s: decoded usage %+v, seconds %s", c.name, u, secs)
		}
		a, err := dialect.Lookup[rawReading](c.name)
		if err != nil {
			t.Fatal(err)
		}
		stream := lengths.ReplaceAll(read(t, "../"+c.pkg+"/testdata/stream.txt"), []byte(`"audio_length":"$1"`))
		got, graw := rawFacts(a, stream)
		end := got[len(got)-1]
		if graw.Err() != nil || graw.UsageErr() != nil || graw.UsageStatus() != neutral.UsagePartial || !slices.Contains(unreadNames(graw.Usage()), c.unread) ||
			end.UsageErr != nil || !end.Terminal {
			t.Errorf("%s: stream: err %v, usage %+v, status %s, end %+v", c.name, graw.Err(), graw.Usage(), graw.UsageStatus(), end)
		}
		if u, _, ok := streamMetering(c.name, stream); !ok || !slices.Contains(unreadNames(u), c.unread) {
			t.Errorf("%s: decoded stream %v, usage %+v", c.name, ok, u)
		}
	}

	llama, err := dialect.Lookup[rawReading]("bedrock.meta_llama")
	if err != nil {
		t.Fatal(err)
	}
	stream := framed(t, streamSample{as: chunks}, []byte(`{"generation":"a","prompt_token_count":31,"generation_token_count":7,"stop_reason":null}
{"generation":"b","prompt_token_count":null,"generation_token_count":14,"stop_reason":"stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":31,"outputTokenCount":"14","invocationLatency":402,"firstByteLatency":188}}
`))
	got, graw := rawFacts(llama, stream)
	if graw.Err() != nil || len(got) != 2 || got[1].UsageErr != nil || !got[1].Terminal || graw.UsageStatus() == neutral.UsageUnreadable ||
		graw.Usage().InputTokens != 31 || graw.Usage().OutputTokens != 14 {
		t.Errorf("bedrock.meta_llama: metrics after counts: err %v, %+v, status %s, usage %+v", graw.Err(), got, graw.UsageStatus(), graw.Usage())
	}
	if u, _, ok := streamMetering("bedrock.meta_llama", stream); !ok || !sameCounts(u, graw.Usage()) {
		t.Errorf("bedrock.meta_llama: decoded %v, usage %+v; forwarded %+v", ok, u, graw.Usage())
	}

	const usage = `{"input_tokens":10,"output_tokens":12,"total_tokens":22}`
	body := []byte(`{"id":"resp_1","object":"response","status":"completed","model":"gpt-6-sol","output":[{"type":"web_search_call","id":"ws_1","status":"completed"}],"usage":` +
		usage + `,"tool_usage":{"web_search":{"num_requests":"1"}}}`)
	r, err := scan("openai.responses")(body)
	if err != nil || r.UsageErr() != nil || r.UsageCountErr() == nil || string(r.RawUsage()) != usage || r.Usage().InputTokens != 10 {
		t.Errorf("openai.responses: err %v, usage error %v, raw %s, want %s", err, r.UsageCountErr(), r.RawUsage(), usage)
	}
}
