package crosstest

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// spillStore is a dialect.SpillStore in memory.
type spillStore struct {
	pieces [][]byte
	opens  int
}

type spillPiece struct {
	s *spillStore
	i int
}

func (p spillPiece) Write(b []byte) (int, error) {
	p.s.pieces[p.i] = append(p.s.pieces[p.i], b...)
	return len(b), nil
}
func (p spillPiece) Close() error { return nil }

func (s *spillStore) Spill() (io.WriteCloser, uint64, error) {
	s.pieces = append(s.pieces, nil)
	return spillPiece{s, len(s.pieces) - 1}, uint64(len(s.pieces) - 1), nil
}

func (s *spillStore) Open(ref uint64) (io.ReadCloser, error) {
	s.opens++
	return io.NopCloser(bytes.NewReader(s.pieces[ref])), nil
}

// largeStreams are streams whose events carry megabytes in one string: an image's base64 in a delta, a
// thinking signature, and Responses' final event holding the whole response with the usage and the end.
func largeStreams() []struct{ dialect, stream string } {
	big := strings.Repeat("QUJD", 400<<10) // 1.6 MB of base64
	text := strings.Repeat("word ", 300<<10)
	return []struct{ dialect, stream string }{
		{"anthropic.messages", `event: message_start` + "\n" +
			`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}` + "\n\n" +
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}` + "\n\n" +
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me think."}}` + "\n\n" +
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + big + `"}}` + "\n\n" +
			`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n" +
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}` + "\n\n" +
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"` + text + `"}}` + "\n\n" +
			`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":1}` + "\n\n" +
			`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":900}}` + "\n\n" +
			`event: message_stop` + "\n" + `data: {"type":"message_stop"}` + "\n\n"},
		{"openai.chat_completions",
			`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"role":"assistant","content":"` + text + `"},"finish_reason":null}]}` + "\n\n" +
				`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + big + `"}}]},"finish_reason":"stop"}]}` + "\n\n" +
				`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}` + "\n\n" +
				"data: [DONE]\n\n"},
		{"openai.responses",
			`event: response.created` + "\n" + `data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","created_at":1,"status":"in_progress","model":"gpt-x","output":[],"usage":null}}` + "\n\n" +
				`event: response.output_text.delta` + "\n" + `data: {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"` + text + `"}` + "\n\n" +
				`event: response.completed` + "\n" + `data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-x",` +
				`"output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"` + text + `","annotations":[]}]}],` +
				`"usage":{"input_tokens":20,"output_tokens":800,"total_tokens":820,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}` + "\n\n"},
	}
}

// A stream read with WithLargeEvents is the stream read whole: every event's facts and the stream's usage,
// and what is written (patched, with usage added to the final event), byte for byte; the large events'
// strings are in the store, not held.
func TestLargeEventsStreams(t *testing.T) {
	p := patch.New(patch.Model("served"), patch.ID(prefixIDs{}))
	for _, c := range largeStreams() {
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		var skeleton []bool // by event, read as a skeleton
		read := func(opts ...dialect.ReadOption) (facts []dialect.Facts, out []byte, datas []string, u neutral.Usage, st neutral.UsageStatus, large int) {
			skeleton = skeleton[:0]
			raw := a.NewRawStream(strings.NewReader(c.stream), append(opts, dialect.WithPatch(p), dialect.WithKeyFacts())...)
			var w bytes.Buffer
			rw := a.(interface {
				NewRawWriter(io.Writer) *dialect.RawWriter
			}).NewRawWriter(&w)
			for raw.Next() {
				f := *raw.Facts()
				f.Model, f.RawUsage, f.MoreText, f.StopDetail = bytes.Clone(f.Model), bytes.Clone(f.RawUsage), nil, bytes.Clone(f.StopDetail)
				facts = append(facts, f)
				if f.FinalUsage {
					if err := raw.AddUsage(patch.Member{Name: "charge", Value: []byte(`"0.42"`)}); err != nil {
						t.Fatal(err)
					}
				}
				data := raw.Event().Data
				skeleton = append(skeleton, raw.Large() != nil)
				if l := raw.Large(); l != nil {
					large++
					var b bytes.Buffer
					if _, err := l.Expand(&b, data); err != nil {
						t.Fatal(err)
					}
					data = b.Bytes()
				}
				datas = append(datas, string(data))
				if err := rw.WriteEvent(raw); err != nil {
					t.Fatal(err)
				}
			}
			if err := raw.Err(); err != nil {
				t.Fatalf("%s: %v", c.dialect, err)
			}
			return facts, w.Bytes(), datas, raw.Usage(), raw.UsageStatus(), large
		}
		wantFacts, want, wantData, wantU, wantSt, _ := read(dialect.WithMaxEvent(64 << 20))
		store := &spillStore{}
		gotFacts, got, gotData, gotU, gotSt, large := read(dialect.WithLargeEvents(store, 256<<10, 4<<10))
		if large == 0 || len(store.pieces) == 0 {
			t.Errorf("%s: %d large events, %d pieces", c.dialect, large, len(store.pieces))
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: written %d bytes, want %d", c.dialect, len(got), len(want))
		}
		if len(gotFacts) != len(wantFacts) {
			t.Fatalf("%s: %d events, want %d", c.dialect, len(gotFacts), len(wantFacts))
		}
		for i := range gotFacts {
			if gotData[i] != wantData[i] {
				t.Errorf("%s event %d: data expanded %d bytes, want %d", c.dialect, i, len(gotData[i]), len(wantData[i]))
			}
			if d := otherFacts(wantFacts[i], gotFacts[i]); d != "" || wantFacts[i].Usage != gotFacts[i].Usage ||
				wantFacts[i].Visible != gotFacts[i].Visible || !bytes.Equal(wantFacts[i].Model, gotFacts[i].Model) ||
				!bytes.Equal(wantFacts[i].RawUsage, gotFacts[i].RawUsage) {
				t.Errorf("%s event %d: %s", c.dialect, i, d)
			}
			// a skeleton's strings are in the store: its escapes are not known; the other events' are
			w, g := wantFacts[i], gotFacts[i]
			if skeleton[i] && g.KeysKnown || !skeleton[i] && (g.KeysKnown != w.KeysKnown || g.Escaped != w.Escaped || g.UsageKey != w.UsageKey) {
				t.Errorf("%s event %d (skeleton %v): keys %v %v %v, want %v %v %v", c.dialect, i, skeleton[i], g.KeysKnown, g.Escaped, g.UsageKey, w.KeysKnown, w.Escaped, w.UsageKey)
			}
		}
		if !sameCounts(gotU, wantU) || gotSt != wantSt || gotSt != neutral.UsageReported {
			t.Errorf("%s: usage %+v %s, want %+v %s", c.dialect, gotU, gotSt, wantU, wantSt)
		}
		if !bytes.Contains(got, []byte(`"charge":"0.42"`)) || bytes.Contains(got, []byte("~mws-")) {
			t.Errorf("%s: no charge, or a placeholder written", c.dialect)
		}
	}
}

// What a stream holds while it reads a large event is its skeleton and a buffer of the threshold's size,
// whatever the event's length.
func TestLargeEventsMemory(t *testing.T) {
	text := strings.Repeat("x", 32<<20)
	stream := `event: response.completed` + "\n" + `data: {"type":"response.completed","sequence_number":0,"response":{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-x",` +
		`"output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"` + text + `","annotations":[]}]}],` +
		`"usage":{"input_tokens":20,"output_tokens":800,"total_tokens":820}}}` + "\n\n"
	a, err := dialect.Lookup[rawReading]("openai.responses")
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	raw := a.NewRawStream(strings.NewReader(stream), dialect.WithLargeEvents(discard{}, 0, 0))
	if !raw.Next() || raw.Large() == nil || !raw.Facts().FinalUsage || raw.Usage().OutputTokens != 800 {
		t.Fatalf("%v %v", raw.Err(), raw.Facts())
	}
	runtime.ReadMemStats(&after)
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 8<<20 {
		t.Errorf("reading a 32 MB event allocated %d MB", grew>>20)
	}
	raw.Close()

	// AssembleRaw takes no stream read so
	asm := a.(interface {
		AssembleRaw(*dialect.RawStream) (*dialect.RawResponse, error)
	})
	if _, err := asm.AssembleRaw(a.NewRawStream(strings.NewReader(stream), dialect.WithLargeEvents(discard{}, 0, 0))); err == nil {
		t.Error("AssembleRaw took a stream read with WithLargeEvents")
	}

	// a framing that is not server-sent events reads every event whole: too large is an error, never a
	// skeleton
	conv, err := dialect.Lookup[rawReading]("bedrock.converse")
	if err != nil {
		t.Fatal(err)
	}
	raw = conv.NewRawStream(strings.NewReader("not an event stream"), dialect.WithLargeEvents(discard{}, 16, 16))
	for raw.Next() {
		if raw.Large() != nil {
			t.Error("a large event in an AWS event stream")
		}
	}
}

// discard is a store that keeps nothing (what the memory test measures is the stream's own).
type discard struct{}

func (discard) Spill() (io.WriteCloser, uint64, error) { return nopWriteCloser{io.Discard}, 0, nil }
func (discard) Open(uint64) (io.ReadCloser, error) {
	return nil, errors.New("discarded")
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
