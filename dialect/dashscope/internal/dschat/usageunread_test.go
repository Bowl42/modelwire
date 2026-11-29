package dschat

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// answerWith is a whole answer (and a stream's last event) carrying the usage member given.
func answerWith(usage string) []byte {
	return []byte(`{"request_id":"r","output":{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Hi"}}]},"usage":` + usage + `}`)
}

// counts is what the paths are compared by: the counts a usage holds and the names of those it could not
// read (sorted: the paths read the members in their own order).
type counts struct {
	In, Out, CacheRead, Reasoning int
	Reported                      neutral.UsageFields
	CacheWrite, InBy, OutBy, Tool map[string]int
	Units                         map[string]neutral.Decimal
	Unread                        []string
}

func countsOf(u *neutral.Usage) counts {
	c := counts{In: u.InputTokens, Out: u.OutputTokens, CacheRead: u.CacheReadTokens, Reasoning: u.ReasoningTokens,
		Reported: u.Reported, CacheWrite: u.CacheWriteTokens, InBy: u.InputByModality, OutBy: u.OutputByModality,
		Tool: u.ToolUses, Units: u.Units}
	for _, x := range u.Unread {
		c.Unread = append(c.Unread, x.Name)
	}
	sort.Strings(c.Unread)
	return c
}

// TestUsageUnread: members the codec does not read as counts never make usage unreadable; a known count
// that is not one (or a details object that is not an object) is left out, named in Unread, the others
// read, through every path alike (the answer decoder, the stream decoder, DecodeUsage, the passthrough's
// scan, ScanBody, ScanEvent), and written back as it came, never as 0.
func TestUsageUnread(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
		rs  = neutral.UsageReasoningTokens
	)
	c := New("dashscope.text_generation", "", false)
	for _, tc := range []struct {
		name, usage string
		want        counts
	}{
		{"unknown members", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"foo":"bar","obj":{"a":"b"},` +
			`"prompt_tokens_details":{"cached_tokens":4,"cache_type":"x","other":{"n":"1"}},"output_tokens_details":{"text_tokens":3,"note":"y"},` +
			`"plugins":{"search":{"count":2},"strategy":"turbo"}}`,
			counts{In: 12, Out: 3, CacheRead: 4, Reported: in | out | cr, OutBy: map[string]int{"text": 3}, Tool: map[string]int{"web_search": 2}}},
		{"input string", `{"input_tokens":"800","output_tokens":3,"total_tokens":803}`,
			counts{Out: 3, Reported: out, Unread: []string{"input_tokens"}}},
		{"output fraction", `{"input_tokens":12,"output_tokens":1.5,"total_tokens":15}`,
			counts{In: 12, Reported: in, Unread: []string{"output_tokens"}}},
		{"output negative", `{"input_tokens":12,"output_tokens":-3,"total_tokens":9}`,
			counts{In: 12, Reported: in, Unread: []string{"output_tokens"}}},
		{"top cached string", `{"input_tokens":12,"output_tokens":3,"cached_tokens":"4"}`,
			counts{In: 12, Out: 3, Reported: in | out, Unread: []string{"cached_tokens"}}},
		{"details cached negative", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":-4,"cache_creation_input_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":2}}}`,
			counts{In: 12, Out: 3, Reported: in | out, CacheWrite: map[string]int{"5m": 2}, Unread: []string{"prompt_tokens_details.cached_tokens"}}},
		{"cache write total string", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":4,"cache_creation_input_tokens":"2","cache_creation":{"ephemeral_5m_input_tokens":2}}}`,
			counts{In: 12, Out: 3, CacheRead: 4, Reported: in | out | cr, CacheWrite: map[string]int{"5m": 2}, Unread: []string{"prompt_tokens_details.cache_creation_input_tokens"}}},
		{"5m fraction", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"prompt_tokens_details":{"cache_creation_input_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":2.5,"x":1}}}`,
			counts{In: 12, Out: 3, Reported: in | out, Unread: []string{"prompt_tokens_details.cache_creation.ephemeral_5m_input_tokens"}}},
		{"5m above total", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"prompt_tokens_details":{"cache_creation_input_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":3}}}`,
			counts{In: 12, Out: 3, Reported: in | out, CacheWrite: map[string]int{"5m": 3}}},
		{"top cached beside details unread", `{"input_tokens":12,"output_tokens":3,"cached_tokens":4,"prompt_tokens_details":{"cached_tokens":"4"}}`,
			counts{In: 12, Out: 3, Reported: in | out, Unread: []string{"prompt_tokens_details.cached_tokens"}}},
		{"top cached unread beside details", `{"input_tokens":12,"output_tokens":3,"cached_tokens":"4","prompt_tokens_details":{"cached_tokens":4}}`,
			counts{In: 12, Out: 3, CacheRead: 4, Reported: in | out | cr}},
		{"named twice, the last unread", `{"input_tokens":1,"input_tokens":"a","output_tokens":3,"output_tokens_details":{"text_tokens":3,"text_tokens":"x"},` +
			`"prompt_tokens_details":{"cache_creation_input_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_5m_input_tokens":2.5}}}`,
			counts{Out: 3, Reported: out, Unread: []string{"input_tokens", "output_tokens_details.text_tokens", "prompt_tokens_details.cache_creation.ephemeral_5m_input_tokens"}}},
		{"named twice, the last read", `{"input_tokens":"a","input_tokens":1,"output_tokens":3,"output_tokens":null,"output_tokens_details":{"text_tokens":"x","text_tokens":3}}`,
			counts{In: 1, Reported: in, OutBy: map[string]int{"text": 3}}},
		{"image count fraction", `{"image_count":1.0,"input_image_count":2}`,
			counts{Units: map[string]neutral.Decimal{"images_in": "2"}, Unread: []string{"image_count"}}},
		{"output image count over unread image count", `{"image_count":"1","output_image_count":1}`,
			counts{Units: map[string]neutral.Decimal{"images_out": "1"}}},
		{"details not objects", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"prompt_tokens_details":"x","input_tokens_details":[1],"output_tokens_details":{"reasoning_tokens":2,"text_tokens":1}}`,
			counts{In: 12, Out: 3, Reasoning: 2, Reported: in | out | rs, OutBy: map[string]int{"text": 1}, Unread: []string{"input_tokens_details", "prompt_tokens_details"}}},
		{"reasoning and modality strings", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"input_tokens_details":{"text_tokens":10,"image_tokens":"2"},"output_tokens_details":{"reasoning_tokens":"2","text_tokens":1}}`,
			counts{In: 12, Out: 3, Reported: in | out, InBy: map[string]int{"text": 10}, OutBy: map[string]int{"text": 1},
				Unread: []string{"input_tokens_details.image_tokens", "output_tokens_details.reasoning_tokens"}}},
		{"search count string", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"plugins":{"search":{"count":"2"}}}`,
			counts{In: 12, Out: 3, Reported: in | out, Unread: []string{"plugins.search.count"}}},
		{"search not object", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"plugins":{"search":2}}`,
			counts{In: 12, Out: 3, Reported: in | out, Unread: []string{"plugins.search"}}},
		{"image count string", `{"output_image_count":"1","input_image_count":2}`,
			counts{Units: map[string]neutral.Decimal{"images_in": "2"}, Unread: []string{"output_image_count"}}},
		{"image count negative", `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"image_count":-1}`,
			counts{In: 12, Out: 3, Reported: in | out, Unread: []string{"image_count"}}},
	} {
		body := answerWith(tc.usage)
		paths := map[string]*neutral.Usage{}
		r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		paths["response"] = r.Usage
		w, err := c.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		jsontest.Same(t, tc.name, body, w.Body)

		d := c.NewEventDecoder(strings.NewReader("event:result\ndata:"+string(body)+"\n\n"), wire.StreamContext{})
		for {
			e, err := d.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s: stream: %v", tc.name, err)
			}
			if e.Type == neutral.EventEnd {
				paths["stream"] = e.Response.Usage
			}
		}
		u, _, err := c.DecodeUsage([]byte(tc.usage))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		paths["DecodeUsage"] = u
		if paths["scanUsage"], err = c.scanUsage([]byte(tc.usage)); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		bs, err := c.ScanBody(body)
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody %v %v", tc.name, err, bs.UsageErr)
		}
		paths["ScanBody"] = bs.Usage
		var sc wire.Scan
		if err := c.ScanEvent(wire.RawEvent{Name: "result", Data: body}, nil, &sc); err != nil || sc.UsageErr != nil {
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
			for _, x := range u.Unread {
				if want := unreadCounts[x.Name]; x.Count != want || u.States(x.Count) {
					t.Errorf("%s: %s: %s stands for %+v (stated %v), want %+v", tc.name, p, x.Name, x.Count, u.States(x.Count), want)
				}
			}
		}
	}
}

// unreadCounts are the counts the unread members stand for.
var unreadCounts = map[string]neutral.UsageCount{
	"input_tokens":                        neutral.CountOf(neutral.UsageInputTokens),
	"output_tokens":                       neutral.CountOf(neutral.UsageOutputTokens),
	"cached_tokens":                       cacheReadCount,
	"prompt_tokens_details.cached_tokens": cacheReadCount,
	"prompt_tokens_details.cache_creation_input_tokens":              createdCount,
	"prompt_tokens_details.cache_creation.ephemeral_5m_input_tokens": fiveCount,
	"input_tokens_details.image_tokens":                              neutral.CountIn(neutral.UsageInputByModality, "image"),
	"output_tokens_details.text_tokens":                              neutral.CountIn(neutral.UsageOutputByModality, "text"),
	"output_tokens_details.reasoning_tokens":                         neutral.CountOf(neutral.UsageReasoningTokens),
	"plugins.search.count":                                           neutral.CountIn(neutral.UsageToolUses, "web_search"),
	"image_count":                                                    neutral.CountIn(neutral.UsageUnits, "images_out"),
	"output_image_count":                                             neutral.CountIn(neutral.UsageUnits, "images_out"),
	"input_image_count":                                              neutral.CountIn(neutral.UsageUnits, "images_in"),
	// details objects that are none stand for no count apart
	"prompt_tokens_details": {}, "input_tokens_details": {}, "plugins.search": {},
}

// TestEncodeUnstated: a usage of another dialect is written with the counts it states only: no 0 for a
// count it does not state, no total beside an unread count or an unstated summand, no negative count.
func TestEncodeUnstated(t *testing.T) {
	c := New("dashscope.text_generation", "", false)
	for _, tc := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"input only", neutral.Usage{InputTokens: 1, Reported: neutral.UsageInputTokens}, `{"input_tokens":1}`},
		{"reported zeros", neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`},
		{"unread beside", neutral.Usage{InputTokens: 4, OutputTokens: 2, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens,
			Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountOf(neutral.UsageCacheReadTokens)}}},
			`{"input_tokens":4,"output_tokens":2}`},
		{"negatives", neutral.Usage{InputTokens: -1, OutputTokens: 2, ReasoningTokens: -3, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, CacheWriteTokens: map[string]int{"5m": -1},
			ToolUses: map[string]int{"web_search": -2}}, `{"output_tokens":2}`},
		{"non-zero input an unread count stands for", neutral.Usage{InputTokens: 5, OutputTokens: 2, Reported: neutral.UsageOutputTokens,
			Unread: []neutral.UnreadCount{{Name: "in", Value: []byte(`"5"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}},
			`{"output_tokens":2}`},
		{"non-zero unreported counts", neutral.Usage{InputTokens: 4, OutputTokens: 2, CacheReadTokens: 1, ReasoningTokens: 1}, `{}`},
		{"cache writes, the 5-minute ones unread", neutral.Usage{InputTokens: 4, Reported: neutral.UsageInputTokens, CacheWriteTokens: map[string]int{"1h": 3},
			Unread: []neutral.UnreadCount{{Name: "five", Value: []byte(`"1"`), Count: fiveCount}}},
			`{"input_tokens":4}`},
	} {
		got := c.encodeUsage(&tc.u)
		if !jsontest.Equal(got, []byte(tc.want)) {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestUsageNotObject: a usage member that is not an object cannot be read at all, on every path.
func TestUsageNotObject(t *testing.T) {
	c := New("dashscope.text_generation", "", false)
	for _, usage := range []string{`"x"`, `[1]`, `3`} {
		body := answerWith(usage)
		if _, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body}); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if _, _, err := c.DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("%s: DecodeUsage read it", usage)
		}
		if bs, err := c.ScanBody(body); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody %+v %v", usage, bs, err)
		}
		var sc wire.Scan
		if err := c.ScanEvent(wire.RawEvent{Name: "result", Data: body}, nil, &sc); err != nil || sc.UsageErr == nil {
			t.Errorf("%s: ScanEvent %v %v", usage, err, sc.UsageErr)
		}
		d := c.NewEventDecoder(strings.NewReader("event:result\ndata:"+string(body)+"\n\n"), wire.StreamContext{})
		var err error
		for err == nil {
			_, err = d.Next()
		}
		if err == io.EOF {
			t.Errorf("%s: stream read", usage)
		}
	}
}

// benchUsage is a usage object of a reasoning answer with cache reads and writes and a web search.
const benchUsage = `{"input_tokens":1200,"output_tokens":300,"total_tokens":1500,"prompt_tokens_details":{"cached_tokens":800,"cache_creation_input_tokens":100,"cache_creation":{"ephemeral_5m_input_tokens":100},"cache_type":"ephemeral"},"output_tokens_details":{"reasoning_tokens":120,"text_tokens":180},"plugins":{"search":{"count":1}}}`

// BenchmarkUsage reads a usage object as the decoders (decodeUsage) and the passthrough scan (scanUsage) do.
func BenchmarkUsage(b *testing.B) {
	c := New("dashscope.text_generation", "", false)
	raw := []byte(benchUsage)
	b.Run("decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := c.decodeUsage(raw); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("scan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := c.scanUsage(raw); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// TestSamplesNoUnstated: the samples of both endpoints, decoded and encoded again in their own dialect
// (answers and streams), report no usage member unstated.
func TestSamplesNoUnstated(t *testing.T) {
	for _, x := range []struct {
		dir        string
		multimodal bool
	}{{"../../textgeneration/testdata", false}, {"../../multimodalgeneration/testdata", true}} {
		c := New("dashscope.text_generation", "", x.multimodal)
		files, _ := filepath.Glob(filepath.Join(x.dir, "*"))
		for _, f := range files {
			name := filepath.Base(f)
			if !strings.HasPrefix(name, "response") && !strings.HasPrefix(name, "stream") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var d wire.Diagnosis
			opt := wire.ResponseOptions{Diag: &d}
			if strings.HasSuffix(name, ".sse") {
				dec := c.NewEventDecoder(bytes.NewReader(b), wire.StreamContext{})
				enc := c.NewEventEncoder(io.Discard, opt, wire.StreamDescriptor{})
				for {
					e, err := dec.Next()
					if err == io.EOF {
						if err := enc.Close(); err != nil {
							t.Fatalf("%s: %v", name, err)
						}
						break
					}
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					if err := enc.Write(e); err != nil {
						t.Fatalf("%s: %v", name, err)
					}
				}
			} else {
				r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: b})
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if _, err := c.EncodeResponse(r, opt); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			for _, is := range d.Issues {
				if is.Code == wire.LossUsageUnstated {
					t.Errorf("%s: %+v", name, is)
				}
			}
		}
	}
}
