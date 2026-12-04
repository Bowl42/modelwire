package crosstest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/pricing"
)

// A usage object recorded apart from its answer reads on its own (API.DecodeUsage) as the answer's
// decoder read it: every dialect's own samples, whole and streamed, are decoded, and each usage object
// they carry (Usage.Raw) is decoded again on its own and must give the same usage, Raw included.

// usageObjects is what standaloneUsage found in a dialect's samples.
type usageObjects struct {
	objects int      // usage objects read on their own and compared
	decodes bool     // the dialect reads usage objects on its own (DecodeUsage is not unsupported)
	counts  bool     // a sample has usage that is not one object (Raw nil: members of the body, headers)
	raws    [][]byte // the usage objects compared
}

// mergedStreams are the dialects whose streams report usage over several events, each event's object
// holding only some counts: the usage an event carries is the merge of the objects so far, so an
// object read on its own gives the counts it states, which the merged usage must hold as they are.
var mergedStreams = map[string]bool{
	"anthropic.messages":         true, // message_start's object, then message_delta's
	"bedrock.anthropic_messages": true,
}

// answerCounts are the counts a dialect's answer adds to what its usage object states, read from members
// outside the object, by dialect: "tool_uses.<meter>" and "units.<meter>". An object read on its own
// leaves them out; a program pricing a recorded usage object supplies them itself (README, "Usage
// recorded apart from its answer").
var answerCounts = map[string][]string{
	// the images the answer holds (data[], an image_generation.completed event)
	"openai.images_generations": {"units.images_out"},
	"openai.images_edits":       {"units.images_out"},
	// web_search_call and file_search_call output items, and a compatible API's top-level tool_usage
	"openai.responses":  {"tool_uses.web_search", "tool_uses.file_search"},
	"openrouter.images": {"units.images_out"},
	"xai.images":        {"units.images_out"},
	// the video's duration
	"xai.videos": {"units.video_out_seconds"},
	// a candidate's groundingMetadata: the grounded prompt and its webSearchQueries
	"google.generate_content": {"tool_uses.google_search_grounded_prompts", "tool_uses.google_search_queries"},
}

// withoutAnswerCounts is u without the counts of the keys (answerCounts), its maps copied.
func withoutAnswerCounts(u neutral.Usage, keys []string) neutral.Usage {
	for _, k := range keys {
		kind, meter, _ := strings.Cut(k, ".")
		switch kind {
		case "tool_uses":
			if _, ok := u.ToolUses[meter]; ok {
				u.ToolUses = maps.Clone(u.ToolUses)
				delete(u.ToolUses, meter)
				if len(u.ToolUses) == 0 {
					u.ToolUses = nil
				}
			}
		case "units":
			if _, ok := u.Units[meter]; ok {
				u.Units = maps.Clone(u.Units)
				delete(u.Units, meter)
				if len(u.Units) == 0 {
					u.Units = nil
				}
			}
		}
	}
	return u
}

func standaloneUsage[Req, Resp, E any](t *testing.T, s ownSamples[Req, Resp, E]) usageObjects {
	t.Helper()
	a, err := dialect.Lookup[*dialect.API[Req, Resp, E]](s.name)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.DecodeUsage([]byte(`{}`))
	out := usageObjects{decodes: !errors.Is(err, errors.ErrUnsupported)}
	check := func(what string, got *neutral.Usage, merged bool) {
		t.Helper()
		if got == nil {
			return
		}
		if got.Raw == nil {
			out.counts = true
			return
		}
		out.objects++
		out.raws = append(out.raws, got.Raw)
		r, err := a.DecodeUsage(got.Raw)
		if errors.Is(err, dialect.ErrNoUsage) && reflect.DeepEqual(counts(withoutAnswerCounts(*got, answerCounts[s.name])), neutral.Usage{}) {
			return // an object that states no count, which the answer carried as a usage of none
		}
		if err != nil {
			t.Errorf("%s: usage object %s does not read on its own: %v", what, got.Raw, err)
			return
		}
		if !bytes.Equal(r.Usage.Raw, got.Raw) {
			t.Errorf("%s: raw usage %s, read on its own %s", what, got.Raw, r.Usage.Raw)
		}
		if merged {
			sameStated(t, what, &r.Usage, got)
			return
		}
		if want := withoutAnswerCounts(*got, answerCounts[s.name]); !reflect.DeepEqual(r.Usage, want) {
			t.Errorf("%s: usage object %s\n read in the answer %+v\n read on its own   %+v", what, got.Raw, want, r.Usage)
		}
	}
	mode := func(what string, v reflect.Value, r *neutral.Usage) {
		t.Helper()
		if r == nil || r.Raw == nil {
			return
		}
		rep, err := a.DecodeUsage(r.Raw)
		if err != nil || rep.ServiceMode == "" {
			return
		}
		for v.Kind() == reflect.Pointer && !v.IsNil() {
			v = v.Elem()
		}
		if v.Kind() == reflect.Struct {
			if f := v.FieldByName("Response"); f.IsValid() && f.Kind() == reflect.Pointer && !f.IsNil() {
				v = f.Elem()
			}
		}
		if f := v.FieldByName("ServiceMode"); f.IsValid() && f.String() != rep.ServiceMode {
			t.Errorf("%s: the usage object states mode %q, the answer %q", what, rep.ServiceMode, f.String())
		}
	}
	for _, f := range s.responses {
		resp, err := a.DecodeResponse(http.Header{}, read(t, f))
		if err != nil {
			continue // not this dialect's answer (lenient samples), or one roundTrip reports
		}
		u := usageOf(reflect.ValueOf(resp))
		check(fmt.Sprintf("%s (%s)", s.name, f), u, false)
		mode(fmt.Sprintf("%s (%s)", s.name, f), reflect.ValueOf(resp), u)
		if b, ok := any(resp).(*neutral.BatchResponse); ok {
			for i := range b.Batches {
				check(fmt.Sprintf("%s (%s, batch %d)", s.name, f, i), b.Batches[i].Usage, false)
			}
		}
	}
	for _, sm := range s.streams {
		st := a.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{}, Body: nopCloser{bytes.NewReader(streamBytes(t, sm))}},
			dialect.ForRequest(s.streamReq()))
		var last []byte
		seen := 0
		for i := 0; st.Next(); i++ {
			e := st.Event()
			u := usageOf(reflect.ValueOf(&e))
			if u == nil || u.Raw == nil || (len(u.Raw) == len(last) && len(last) > 0 && &u.Raw[0] == &last[0]) {
				continue // no usage, or the object of an event before
			}
			last = u.Raw
			what := fmt.Sprintf("%s (%s, event %d)", s.name, sm.file, i)
			check(what, u, mergedStreams[s.name] && seen > 0)
			mode(what, reflect.ValueOf(&e), nil)
			seen++
		}
		st.Close()
	}
	return out
}

// sameStated reports a count an object read on its own states that the merged usage of its stream does
// not hold as stated.
func sameStated(t *testing.T, what string, own, merged *neutral.Usage) {
	t.Helper()
	for _, c := range []struct {
		f         neutral.UsageFields
		own, have int
	}{{neutral.UsageInputTokens, own.InputTokens, merged.InputTokens}, {neutral.UsageOutputTokens, own.OutputTokens, merged.OutputTokens},
		{neutral.UsageCacheReadTokens, own.CacheReadTokens, merged.CacheReadTokens},
		{neutral.UsageReasoningTokens, own.ReasoningTokens, merged.ReasoningTokens},
		{neutral.UsageToolInputTokens, own.ToolInputTokens, merged.ToolInputTokens}} {
		if own.Reported&c.f != 0 && (merged.Reported&c.f == 0 || c.own != c.have) {
			t.Errorf("%s: the object states %v %d, the stream's usage %d (reported %v)", what, c.f, c.own, c.have, merged.Reported&c.f != 0)
		}
	}
	for k, n := range own.CacheWriteTokens {
		if merged.CacheWriteTokens[k] != n {
			t.Errorf("%s: the object states cache writes %q %d, the stream's usage %d", what, k, n, merged.CacheWriteTokens[k])
		}
	}
}

// noObjectSample are the dialects that read usage objects on their own without a crosstest sample
// carrying one, each with why.
var noObjectSample = map[string]string{
	"bedrock.meta_llama": "its chunks carry their counts (prompt_token_count, generation_token_count); the invocation " +
		"metrics are its usage object only in a stream whose chunks carry none",
	"google.async_batch_embed_content": "its usage objects are its result files' lines (TestDecodeUsageMatchesResultFile there)",
	"volcspeech.tts":                   "its samples are its package's tests' (TestDecodeUsageMatchesStream there)",
	"xai.videos":                       "the poll answers its samples copy carry no usage object (xai.images reads the same one)",
}

func TestDecodeUsageMatchesAnswers(t *testing.T) {
	var decodes, unchecked, counts []string
	found, total := map[string]bool{}, 0
	sweep(t, func(k kind) {
		r := k.usage(t)
		if r.decodes {
			decodes = append(decodes, k.name)
		}
		// a usage's Raw is the event's bytes, which the decoder does not reuse: valid after the stream
		// went on and closed (Stream.RawUsage)
		for _, raw := range r.raws {
			if !json.Valid(raw) {
				t.Errorf("%s: a usage's Raw changed after its event: %q", k.name, raw)
			}
		}
		if r.counts && !r.decodes {
			counts = append(counts, k.name)
		}
		switch {
		case r.objects > 0 && !r.decodes:
			t.Errorf("%s: its answers carry usage objects, and it does not read one on its own", k.name)
		case r.objects > 0:
			found[k.name] = true
			total += r.objects
		}
	})
	for _, n := range decodes {
		if !found[n] && noObjectSample[n] == "" {
			unchecked = append(unchecked, n)
		}
	}
	for n := range noObjectSample {
		if found[n] {
			t.Errorf("%s: a sample carries a usage object now; it leaves noObjectSample", n)
		}
	}
	sort.Strings(unchecked)
	for _, n := range unchecked {
		t.Errorf("%s reads usage objects on its own, and none of its samples carries one", n)
	}
	t.Logf("%d usage objects of %d dialects read on their own", total, len(found))
	sort.Strings(counts)
	t.Logf("dialects whose usage is not one object (body members, headers, a result): %v", counts)
}

// A usage object recorded apart from its answer is priced as the answer's usage would be: the Messages
// fixture's usage object (cache writes split into 5m and 1h), read on its own and priced with
// pricing.AssessUsage against the embedded catalog's model, matches the catalog's own list prices for
// the counts the object states. The same object stating service_tier batch is priced at the catalog's
// batch prices through UsageReport.Attrs.
func TestDecodeUsagePricedAnthropic(t *testing.T) {
	const modelID = "claude-opus-4-8"
	var top struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(read(t, td("anthropic", "response.json")), &top); err != nil {
		t.Fatal(err)
	}
	// the counts as the object states them, read here without the codec
	var w struct {
		In       int64 `json:"input_tokens"`
		Write    int64 `json:"cache_creation_input_tokens"`
		Read     int64 `json:"cache_read_input_tokens"`
		Out      int64 `json:"output_tokens"`
		Lifetime struct {
			M5 int64 `json:"ephemeral_5m_input_tokens"`
			H1 int64 `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation"`
		Search struct {
			Requests int64 `json:"web_search_requests"`
		} `json:"server_tool_use"`
	}
	if err := json.Unmarshal(top.Usage, &w); err != nil {
		t.Fatal(err)
	}
	if w.Lifetime.M5 == 0 || w.Lifetime.H1 == 0 || w.Lifetime.M5+w.Lifetime.H1 != w.Write {
		t.Fatalf("the fixture's usage %s does not split its cache writes into 5m and 1h", top.Usage)
	}
	m := model(t, modelID, "anthropic.messages")
	src := pricing.Prepare(m)
	// the uncached input is input_tokens itself: Messages counts cache reads and writes apart from it
	counts := map[string]int64{"text_in": w.In, "cache_read": w.Read, "cache_write_5m": w.Lifetime.M5,
		"cache_write_1h": w.Lifetime.H1, "text_out": w.Out}

	for _, c := range []struct {
		tier, mode string
	}{{"standard", ""}, {"batch", "batch"}} {
		raw := bytes.Replace(top.Usage, []byte(`"service_tier": "standard"`), []byte(`"service_tier": "`+c.tier+`"`), 1)
		if !bytes.Contains(raw, []byte(`"service_tier": "`+c.tier+`"`)) {
			t.Fatalf("the fixture's usage %s states no standard service tier", top.Usage)
		}
		rep, err := anthropic.Messages.DecodeUsage(raw)
		if err != nil {
			t.Fatal(err)
		}
		if rep.ServiceMode != c.mode {
			t.Fatalf("service_tier %s: mode %q, want %q", c.tier, rep.ServiceMode, c.mode)
		}
		a, err := pricing.AssessUsage(src, rep.Usage, m, rep.Attrs(catalog.Attrs{}), pricing.WithUsageStatus(neutral.UsageReported))
		if err != nil {
			t.Fatal(err)
		}
		want, priced := new(big.Rat), map[string]bool{}
		for meter, n := range counts {
			p := catalogPrice(t, m, meter, c.mode)
			want.Add(want, new(big.Rat).Mul(big.NewRat(n, 1), p))
			priced[meter] = true
		}
		got := map[string]bool{}
		for _, it := range a.Items {
			got[it.Meter] = true
		}
		for meter := range priced {
			if !got[meter] {
				t.Errorf("%s: no item for %s", c.tier, meter)
			}
		}
		// web searches are priced where the model's books price them; else they are Missing, never zero
		for _, ms := range a.Missing {
			if ms.Meter != "web_search" || w.Search.Requests == 0 {
				t.Errorf("%s: %s is missing (%s)", c.tier, ms.Meter, ms.Reason)
			}
		}
		total := new(big.Rat).Set(a.Total)
		for _, it := range a.Items {
			if !priced[it.Meter] {
				total.Sub(total, it.Amount)
			}
		}
		if total.Cmp(want) != 0 {
			t.Errorf("%s: the token meters cost %s, the catalog's prices give %s", c.tier, total.FloatString(10), want.FloatString(10))
		}
	}
}

// catalogPrice is the price per unit of a meter in the model's books, as the catalog states it: the rule
// for the meter whose only condition is the mode (none for the standard service), a price per its amount
// or a factor of another meter's.
func catalogPrice(t *testing.T, m *catalog.Model, meter, mode string) *big.Rat {
	t.Helper()
	for _, b := range m.Prices {
		rules, err := b.Expanded()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rules {
			if !slices.Contains([]string(r.Meter), meter) || r.Unpriced {
				continue
			}
			switch {
			case mode == "" && len(r.When) == 0:
			case mode != "" && len(r.When) == 1 && r.When[0].Attr == "mode" && r.When[0].String == mode:
			default:
				continue
			}
			if r.Factor != "" {
				f, ok := new(big.Rat).SetString(r.Factor)
				if !ok {
					t.Fatalf("%s: factor %q", meter, r.Factor)
				}
				return f.Mul(f, catalogPrice(t, m, r.Of, mode))
			}
			p, ok := new(big.Rat).SetString(r.Price)
			per, ok2 := new(big.Rat).SetString(string(r.Per))
			if !ok || !ok2 {
				t.Fatalf("%s: price %q per %q", meter, r.Price, r.Per)
			}
			return p.Quo(p, per)
		}
	}
	t.Fatalf("%s prices no %s for mode %q", m.ID, meter, mode)
	return nil
}

// Bytes that are not a usage object of the dialect give a *dialect.UsageError, null an ErrNoUsage one; a
// dialect whose answers carry no usage object refuses with errors.ErrUnsupported.
func TestDecodeUsageErrors(t *testing.T) {
	for _, name := range []string{"anthropic.messages", "openai.chat_completions", "openai.responses", "google.generate_content", "bedrock.converse"} {
		d, err := dialect.Lookup[dialect.Dialect](name)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{``, ` `, `null`, ` null `, `[]`, `"usage"`, `12`, `{`, `{"input_tokens":1} {}`, `{"input_tokens":1}x`,
			`{"input_tokens" 1}`, `{"input_tokens":1,}`,
			// malformed values the decoders skip unread: the object is checked whole
			`{"input_tokens":1,"x":tru}`, `{"prompt_tokens":1,"x":tru}`, `{"input_tokens":1,"x":{"y":[1,]}}`,
			`{"input_tokens":1,"x":01}`, `{"input_tokens":1,"x":"\q"}`} {
			_, err := d.DecodeUsage([]byte(raw))
			var ue *dialect.UsageError
			if !errors.As(err, &ue) || ue.Dialect != name {
				t.Errorf("%s: %q: %v is not a *dialect.UsageError", name, raw, err)
				continue
			}
			if no := errors.Is(err, dialect.ErrNoUsage); no != (strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "null") {
				t.Errorf("%s: %q: ErrNoUsage %v: %v", name, raw, no, err)
			}
		}
		// white space around an object is not the object; an object stating no count is no usage
		if _, err := d.DecodeUsage([]byte(" \n{}\t")); !errors.Is(err, dialect.ErrNoUsage) {
			t.Errorf("%s: {}: %v", name, err)
		}
	}
	if r, err := anthropic.Messages.DecodeUsage([]byte(" \n{\"output_tokens\":1}\t")); err != nil || string(r.Usage.Raw) != `{"output_tokens":1}` {
		t.Errorf("white space: %q, %v", r.Usage.Raw, err)
	}
	// a count that is not a number is no error: it is left out and named, the object read (stating it
	// is stating a count: no ErrNoUsage)
	for name, raw := range map[string]string{"google.generate_content": `{"promptTokenCount":"x"}`,
		"openai.images_generations": `{"input_tokens":"x"}`} {
		d, _ := dialect.Lookup[dialect.Dialect](name)
		r, err := d.DecodeUsage([]byte(raw))
		if err != nil || len(r.Usage.Unread) != 1 || string(r.Usage.Unread[0].Value) != `"x"` || r.Usage.Reported != 0 {
			t.Errorf("%s: %s: %v, %+v", name, raw, err, r.Usage)
		}
	}
	// a member named twice, at any depth, escaped or not: readers disagree on which count it is
	for _, raw := range []string{`{"input_tokens":1,"input_tokens":2}`, `{"output_tokens":1,"cache_creation":{"ephemeral_1h_input_tokens":1,"ephemeral_1h_input_tokens":2}}`,
		`{"output_tokens":1,"output_tokens":1}`, "{\"output_tokens\":1,\"output_\\u0074okens\":2}"} {
		var ue *dialect.UsageError
		if _, err := anthropic.Messages.DecodeUsage([]byte(raw)); !errors.As(err, &ue) || !strings.Contains(err.Error(), "twice") {
			t.Errorf("%s: %v", raw, err)
		}
	}
	// the invocation metrics without their counts hold no usage
	d, _ := dialect.Lookup[dialect.Dialect]("bedrock.mistral_text_completion")
	if _, err := d.DecodeUsage([]byte(`{"invocationLatency":10}`)); !errors.Is(err, dialect.ErrNoUsage) {
		t.Errorf("metrics without counts: %v", err)
	}
	// a dialect whose answers carry no usage object
	for _, name := range []string{"openai.files", "bedrock.mistral_chat_completion", "minimax.t2a_async"} {
		d, _ := dialect.Lookup[dialect.Dialect](name)
		if _, err := d.DecodeUsage([]byte(`{}`)); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// UsageReport.Attrs adds the mode the object states, unless the caller's attributes set one, and never
// writes the caller's maps.
func TestUsageReportAttrs(t *testing.T) {
	r := dialect.UsageReport{ServiceMode: "priority"}
	in := catalog.Attrs{Strings: map[string]string{"inference_geo": "us"}}
	out := r.Attrs(in)
	if out.Strings["mode"] != "priority" || out.Strings["inference_geo"] != "us" || len(in.Strings) != 1 {
		t.Errorf("%v from %v", out.Strings, in.Strings)
	}
	if got := r.Attrs(catalog.Attrs{Strings: map[string]string{"mode": "batch"}}); got.Strings["mode"] != "batch" {
		t.Errorf("the caller's mode replaced: %v", got.Strings)
	}
	if got := (dialect.UsageReport{}).Attrs(in); len(got.Strings) != 1 {
		t.Errorf("no mode stated: %v", got.Strings)
	}
}

// BenchmarkDecodeUsage reads one fixture usage object of each of the main dialects on its own.
func BenchmarkDecodeUsage(b *testing.B) {
	for _, x := range []struct{ name, file, member string }{
		{"anthropic.messages", td("anthropic", "response.json"), "usage"},
		{"openai.chat_completions", td("openai/chat", "response.json"), "usage"},
		{"openai.responses", td("openai/responses", "response.json"), "usage"},
		{"google.generate_content", td("google/generatecontent", "response.json"), "usageMetadata"},
		{"bedrock.converse", td("bedrock", "converse_response_simple.json"), "usage"},
	} {
		body, err := os.ReadFile(x.file)
		if err != nil {
			b.Fatal(err)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(body, &top); err != nil {
			b.Fatal(err)
		}
		raw := []byte(top[x.member])
		d, err := dialect.Lookup[dialect.Dialect](x.name)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(x.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				if _, err := d.DecodeUsage(raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// splitStream is a Messages stream whose message_delta states cache counts and no input_tokens:
// message_delta counts are cumulative and a count it leaves out is unchanged
// (https://platform.claude.com/docs/en/build-with-claude/streaming), so the call read 25 uncached input
// tokens (message_start) and 40 from the cache (message_delta).
var splitStream = []string{
	`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":25,"output_tokens":1}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":12,"cache_read_input_tokens":40,"cache_creation_input_tokens":0}}`,
	`{"type":"message_stop"}`,
}

// A stream that reports usage over several events: its usage, decoded and forwarded, is the merge
// (neutral.Merge) of each event's object read on its own, and holds the uncached input message_start
// stated beside the cache counts message_delta states.
func TestDecodeUsageSplitStream(t *testing.T) {
	dir := t.TempDir()
	var sseText, chunkText strings.Builder
	for _, l := range splitStream {
		var head struct{ Type string }
		_ = json.Unmarshal([]byte(l), &head)
		sseText.WriteString("event: " + head.Type + "\ndata: " + l + "\n\n")
		chunkText.WriteString(l + "\n")
	}
	files := map[string]streamSample{"anthropic.messages": {filepath.Join(dir, "stream.sse"), sse},
		"bedrock.anthropic_messages": {filepath.Join(dir, "stream.jsonl"), chunks}}
	if err := os.WriteFile(files["anthropic.messages"].file, []byte(sseText.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files["bedrock.anthropic_messages"].file, []byte(chunkText.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, sample := range files {
		a := chatAPI(t, name)
		body := streamBytes(t, sample)
		s := a.ReadStream(upstream(body))
		var merged *neutral.Usage
		var final *neutral.Usage
		var last []byte
		for s.Next() {
			e := s.Event()
			u := usageOf(reflect.ValueOf(&e))
			if u == nil || u.Raw == nil || (len(last) > 0 && &u.Raw[0] == &last[0]) {
				continue
			}
			last = u.Raw
			r, err := a.DecodeUsage(u.Raw)
			if err != nil {
				t.Fatal(err)
			}
			merged = neutral.Merge(merged, &r.Usage)
			final = u
		}
		if err := s.Err(); err != nil {
			t.Fatal(err)
		}
		s.Close()
		if final == nil || final.InputTokens != 65 || final.CacheReadTokens != 40 || final.OutputTokens != 12 ||
			!final.Reported.Has(neutral.UsageInputTokens|neutral.UsageCacheReadTokens|neutral.UsageOutputTokens) {
			t.Fatalf("%s: the stream's usage %+v, want 65 input (40 of them cached) and 12 output", name, final)
		}
		w, g := *merged, *final
		if !reflect.DeepEqual(w, g) {
			t.Errorf("%s: each object read on its own and merged %+v, the stream's %+v", name, w, g)
		}
		qs, err := pricing.Quantities(*final, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range qs {
			if want := map[string]int64{"text_in": 25, "cache_read": 40, "text_out": 12}[q.Meter]; q.Quantity.Cmp(big.NewRat(want, 1)) != 0 {
				t.Errorf("%s: %s %s, want %d", name, q.Meter, q.Quantity, want)
			}
		}
		// forwarded: the passthrough's usage is the same merge
		raw := a.ReadRaw(upstream(body))
		for raw.Next() {
		}
		if err := raw.Err(); err != nil {
			t.Fatal(err)
		}
		fu := raw.Usage()
		raw.Close()
		fu.Raw, g.Raw = nil, nil
		if !reflect.DeepEqual(fu, g) {
			t.Errorf("%s: forwarded usage %+v, decoded %+v", name, fu, g)
		}
	}
}

// numberPaths are the paths (member names and list indexes, in nested objects and lists) of the values of
// a usage object that are JSON numbers.
func numberPaths(v any, path []any, out *[][]any) {
	switch x := v.(type) {
	case json.Number:
		*out = append(*out, append([]any(nil), path...))
	case map[string]any:
		for k, e := range x {
			numberPaths(e, append(path, k), out)
		}
	case []any:
		for i, e := range x {
			numberPaths(e, append(path, i), out)
		}
	}
}

// pathName writes a path as a dotted name.
func pathName(p []any) string {
	var b strings.Builder
	for i, k := range p {
		switch k := k.(type) {
		case int:
			fmt.Fprintf(&b, "[%d]", k)
		default:
			if i > 0 {
				b.WriteByte('.')
			}
			fmt.Fprint(&b, k)
		}
	}
	return b.String()
}

// edited is a usage object with the number at path quoted (written as a string), or deleted (a list's
// entry: the entry deleted).
func edited(t *testing.T, raw []byte, path []any, quote bool) []byte {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var o any
	if err := d.Decode(&o); err != nil {
		t.Fatal(err)
	}
	var set func(v any, p []any) any
	set = func(v any, p []any) any {
		switch x := v.(type) {
		case map[string]any:
			k := p[0].(string)
			if len(p) == 1 {
				if quote {
					x[k] = string(x[k].(json.Number))
				} else {
					delete(x, k)
				}
				return x
			}
			x[k] = set(x[k], p[1:])
			return x
		case []any:
			i := p[0].(int)
			if len(p) == 1 || (!quote && len(p) == 2) {
				if quote {
					x[i] = string(x[i].(json.Number))
					return x
				}
				return append(x[:i:i], x[i+1:]...) // the entry whose count goes
			}
			x[i] = set(x[i], p[1:])
			return x
		}
		return v
	}
	o = set(o, path)
	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// counts is a usage's counts: all but what it keeps as it came (Extra, Raw), what its dialect noted of it
// (Marks) and the charge it reports.
func counts(u neutral.Usage) neutral.Usage {
	u.Extra, u.Raw, u.Cost, u.Marks = nil, nil, nil, neutral.UsageMarks{}
	return u
}

// unreadNames are the names of a usage's unread counts.
func unreadNames(u neutral.Usage) []string {
	var out []string
	for _, c := range u.Unread {
		out = append(out, c.Name)
	}
	return out
}

// dotted is a path as an unread count names it: members and list indexes joined by dots.
func dotted(p []any) string {
	var b strings.Builder
	for i, k := range p {
		if i > 0 {
			b.WriteByte('.')
		}
		fmt.Fprint(&b, k)
	}
	return b.String()
}

// invented names a count u states that neither a nor b states alike (a scalar count reported or not 0,
// a map's key): one a reader made up for a count it could not read; "" where there is none.
func invented(u, a, b neutral.Usage) string {
	for _, c := range [...]struct {
		name    string
		f       neutral.UsageFields
		u, a, b int
	}{{"input_tokens", neutral.UsageInputTokens, u.InputTokens, a.InputTokens, b.InputTokens},
		{"output_tokens", neutral.UsageOutputTokens, u.OutputTokens, a.OutputTokens, b.OutputTokens},
		{"cache_read_tokens", neutral.UsageCacheReadTokens, u.CacheReadTokens, a.CacheReadTokens, b.CacheReadTokens},
		{"reasoning_tokens", neutral.UsageReasoningTokens, u.ReasoningTokens, a.ReasoningTokens, b.ReasoningTokens},
		{"tool_input_tokens", neutral.UsageToolInputTokens, u.ToolInputTokens, a.ToolInputTokens, b.ToolInputTokens}} {
		stated := func(x neutral.Usage, n int) bool { return x.Reported.Has(c.f) || n != 0 }
		if stated(u, c.u) && !(stated(a, c.a) && c.a == c.u) && !(stated(b, c.b) && c.b == c.u) {
			return fmt.Sprintf("%s %d", c.name, c.u)
		}
	}
	for _, m := range [...]struct {
		name    string
		u, a, b map[string]int
	}{{"cache_write_tokens", u.CacheWriteTokens, a.CacheWriteTokens, b.CacheWriteTokens},
		{"input_by_modality", u.InputByModality, a.InputByModality, b.InputByModality},
		{"cache_read_by_modality", u.CacheReadByModality, a.CacheReadByModality, b.CacheReadByModality},
		{"tool_uses", u.ToolUses, a.ToolUses, b.ToolUses},
		{"output_by_modality", u.OutputByModality, a.OutputByModality, b.OutputByModality}} {
		for k, n := range m.u {
			x, inA := m.a[k]
			y, inB := m.b[k]
			if !(inA && x == n) && !(inB && y == n) {
				return fmt.Sprintf("%s[%s] %d", m.name, k, n)
			}
		}
	}
	for k, n := range u.Units {
		x, inA := a.Units[k]
		y, inB := b.Units[k]
		if !(inA && x.Cmp(n) == 0) && !(inB && y.Cmp(n) == 0) {
			return fmt.Sprintf("units[%s] %s", k, n)
		}
	}
	return ""
}

// A count written as a string is not a count, and the only one that is not: each number of each usage
// object of the samples, in nested objects and in lists alike, that the dialect reads as a count (the
// object without it, or without the list entry holding it, reads other counts), quoted, is left out of
// the usage DecodeUsage reads and named in its Unread, as it came, while the other counts are read (but a
// count stated twice that it checked, left out unconfirmed, UnreadCount.Unconfirmed): every
// count stated is one the object states as it came or without the count, never a count of 0 or another
// count in its place. A number it does not read (a latency,
// a format's sample rate) changes nothing quoted or not.
func TestDecodeUsageStringCountUnread(t *testing.T) {
	covered := 0
	sweep(t, func(k kind) {
		r := k.usage(t)
		if !r.decodes {
			return
		}
		d, err := dialect.Lookup[dialect.Dialect](k.name)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, raw := range r.raws {
			var o any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&o); err != nil {
				t.Fatalf("%s: %s: %v", k.name, raw, err)
			}
			whole, err := d.DecodeUsage(raw)
			if errors.Is(err, dialect.ErrNoUsage) {
				continue // an object stating no count (a total alone)
			}
			if err != nil {
				t.Fatal(err)
			}
			var paths [][]any
			numberPaths(o, nil, &paths)
			for _, p := range paths {
				name := pathName(p)
				if seen[name] {
					continue
				}
				without, err := d.DecodeUsage(edited(t, raw, p, false))
				if err == nil && reflect.DeepEqual(counts(whole.Usage), counts(without.Usage)) {
					continue // not a count the dialect reads (or one this sample states as the default)
				}
				seen[name] = true
				quoted := edited(t, raw, p, true)
				q, err := d.DecodeUsage(quoted)
				switch {
				case err != nil:
					t.Errorf("%s %s: a count written as a string fails the object: %v", k.name, name, err)
					continue
				}
				unread := q.Usage.Unread
				unread = slices.DeleteFunc(slices.Clone(unread), func(c neutral.UnreadCount) bool { return c.Unconfirmed != "" })
				if len(unread) != 1 || !strings.HasSuffix(unread[0].Name, dotted(p)) ||
					!bytes.Contains(quoted, unread[0].Value) || unread[0].Value[0] != '"' {
					t.Errorf("%s %s: unread %+v", k.name, name, q.Usage.Unread)
					continue
				}
				covered++
				got := counts(q.Usage)
				got.Unread = nil
				if len(p) > 1 {
					if _, entry := p[len(p)-2].(int); entry {
						continue // a list entry's count: without it is without the entry, its modality too
					}
				}
				if d := invented(got, counts(whole.Usage), counts(without.Usage)); d != "" {
					t.Errorf("%s %s: written as a string, the usage states %s, which neither the object as it came nor without it does", k.name, name, d)
				}
			}
		}
	})
	t.Logf("%d counts written as strings, each left out alone", covered)
}

// Members a dialect does not read as counts never make its usage unreadable, nor partial: every object
// of the samples' usage objects (the top, details objects, list entries) with members of no known name
// added, a string and an object, reads the counts it read without them, and names none unread.
func TestDecodeUsageIgnoresUnknownMembers(t *testing.T) {
	covered := 0
	sweep(t, func(k kind) {
		r := k.usage(t)
		if !r.decodes {
			return
		}
		d, err := dialect.Lookup[dialect.Dialect](k.name)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range r.raws {
			whole, err := d.DecodeUsage(raw)
			if err != nil {
				continue
			}
			var o any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&o); err != nil {
				t.Fatal(err)
			}
			var add func(v any)
			add = func(v any) {
				switch x := v.(type) {
				case map[string]any:
					for _, e := range x {
						add(e)
					}
					x["x_unknown_text"] = "bar"
					x["x_unknown_object"] = map[string]any{"a": json.Number("1")}
				case []any:
					for _, e := range x {
						add(e)
					}
				}
			}
			add(o)
			b, err := json.Marshal(o)
			if err != nil {
				t.Fatal(err)
			}
			got, err := d.DecodeUsage(b)
			want := counts(whole.Usage)
			if err != nil || len(got.Usage.Unread) != 0 || !reflect.DeepEqual(counts(got.Usage), want) {
				t.Errorf("%s: with unknown members %s: %v, %+v\nwant %+v", k.name, b, err, counts(got.Usage), want)
				continue
			}
			covered++
		}
	})
	t.Logf("%d usage objects read with unknown members", covered)
}

// A message_delta count written as a string is no count: the decoded stream and the forwarded one read
// the stream whole, its usage partial, the output count it does not state left out of what
// message_delta says (message_start's own stays), and the object read on its own reads the rest.
func TestStringCountInStream(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	var b strings.Builder
	for _, l := range splitStream {
		l = strings.Replace(l, `"output_tokens":12`, `"output_tokens":"12"`, 1)
		var head struct{ Type string }
		_ = json.Unmarshal([]byte(l), &head)
		b.WriteString("event: " + head.Type + "\ndata: " + l + "\n\n")
	}
	s := a.ReadStream(upstream([]byte(b.String())))
	var acc neutral.Accumulator
	for s.Next() {
		if err := acc.Add(s.Event()); err != nil {
			t.Fatal(err)
		}
	}
	err := s.Err()
	s.Close()
	resp, _ := acc.Response()
	if err != nil || resp.Usage == nil || resp.Usage.CacheReadTokens != 40 || resp.Usage.OutputTokens == 12 ||
		!slices.Equal(unreadNames(*resp.Usage), []string{"output_tokens"}) {
		t.Fatalf("decoded: err %v, usage %+v", err, resp.Usage)
	}
	raw := a.ReadRaw(upstream([]byte(b.String())))
	for raw.Next() {
	}
	raw.Close()
	if raw.Err() != nil || raw.UsageStatus() != neutral.UsagePartial || raw.UsageCountErr() == nil || !sameCounts(raw.Usage(), *resp.Usage) {
		t.Errorf("forwarded: err %v, status %s, usage %+v; decoded %+v", raw.Err(), raw.UsageStatus(), raw.Usage(), *resp.Usage)
	}
	r, err := a.DecodeUsage([]byte(`{"output_tokens":"12","cache_read_input_tokens":40}`))
	if err != nil || r.Usage.CacheReadTokens != 40 || r.Usage.Reported.Has(neutral.UsageOutputTokens) || !slices.Equal(unreadNames(r.Usage), []string{"output_tokens"}) {
		t.Errorf("DecodeUsage: %v, %+v", err, r.Usage)
	}
}

// Messages' output_tokens_details.thinking_tokens, the reasoning output_tokens holds
// (https://platform.claude.com/docs/en/api/messages/create, Usage), is ReasoningTokens: in a whole answer,
// in a message_delta and on its own alike; written back as it came; and priced as the output it is part
// of where the model prices no reasoning apart (output_tokens remains the billed total).
func TestAnthropicThinkingTokens(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	raw := []byte(`{"input_tokens":20,"output_tokens":85,"output_tokens_details":{"thinking_tokens":30}}`)
	r, err := a.DecodeUsage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.ReasoningTokens != 30 || !r.Usage.Reported.Has(neutral.UsageReasoningTokens) || len(r.Usage.Extra) != 0 {
		t.Fatalf("%+v", r.Usage)
	}
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[{"type":"text","text":"Hi"}],` +
		`"stop_reason":"end_turn","stop_sequence":null,"usage":` + string(raw) + `}`
	resp, err := a.DecodeResponse(http.Header{}, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*resp.Usage, r.Usage) {
		t.Errorf("answer %+v, on its own %+v", *resp.Usage, r.Usage)
	}
	w, _, err := a.EncodeResponse(http.Header{}, resp)
	if err != nil || !bytes.Contains(w, []byte(`"output_tokens_details":{"thinking_tokens":30}`)) {
		t.Errorf("written %s, %v", w, err)
	}
	m := model(t, "claude-opus-4-8", "anthropic.messages")
	with, err := pricing.AssessUsage(pricing.Prepare(m), r.Usage, m, catalog.Attrs{})
	if err != nil {
		t.Fatal(err)
	}
	plain := r.Usage
	plain.ReasoningTokens, plain.Reported = 0, plain.Reported&^neutral.UsageReasoningTokens
	without, err := pricing.AssessUsage(pricing.Prepare(m), plain, m, catalog.Attrs{})
	if err != nil {
		t.Fatal(err)
	}
	if !with.AllPriced() || with.Total.Cmp(without.Total) != 0 {
		t.Errorf("with reasoning: %s (missing %v), without: %s", with.Total.FloatString(8), with.Missing, without.Total.FloatString(8))
	}
}

// nulled is a usage object with every number, nested ones too, written as null.
func nulled(t *testing.T, raw []byte) []byte {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var o map[string]any
	if err := d.Decode(&o); err != nil {
		t.Fatal(err)
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case json.Number:
			return nil
		case string:
			if _, err := neutral.ParseDecimal(x); err == nil {
				return nil // a count a dialect writes as a string (Kling's durations)
			}
		case map[string]any:
			for k, e := range x {
				x[k] = walk(e)
			}
		case []any:
			for i, e := range x {
				x[i] = walk(e)
			}
		}
		return v
	}
	walk(o)
	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// An object that states no count, {} or each of the samples' objects with every count null, is no usage
// (ErrNoUsage), whatever the dialect.
func TestDecodeUsageNoCounts(t *testing.T) {
	sweep(t, func(k kind) {
		r := k.usage(t)
		if !r.decodes {
			return
		}
		d, err := dialect.Lookup[dialect.Dialect](k.name)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range append([][]byte{[]byte(`{}`)}, r.raws...) {
			if len(raw) > 2 {
				raw = nulled(t, raw)
			}
			rep, err := d.DecodeUsage(raw)
			if !errors.Is(err, dialect.ErrNoUsage) {
				t.Errorf("%s: %s: %v, %+v", k.name, raw, err, rep.Usage)
			}
		}
	})
}

// Cache writes by lifetime are the nested cache_creation the Messages API documents
// (https://platform.claude.com/docs/en/api/messages/create, Usage.cache_creation); flat
// cache_creation_5m_input_tokens and cache_creation_1h_input_tokens are no member of Anthropic's, Bedrock's
// or Vertex AI's usage and are kept as they came, not read: writes they alone split stay of no stated
// lifetime, never priced as one.
func TestAnthropicCacheWriteLifetimes(t *testing.T) {
	for _, name := range []string{"anthropic.messages", "bedrock.anthropic_messages"} {
		d, err := dialect.Lookup[dialect.Dialect](name)
		if err != nil {
			t.Fatal(err)
		}
		r, err := d.DecodeUsage([]byte(`{"input_tokens":5,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200},"output_tokens":1}`))
		if err != nil || r.Usage.CacheWriteTokens["5m"] != 100 || r.Usage.CacheWriteTokens["1h"] != 200 || len(r.Usage.CacheWriteTokens) != 2 {
			t.Errorf("%s: nested: %+v, %v", name, r.Usage.CacheWriteTokens, err)
		}
		r, err = d.DecodeUsage([]byte(`{"input_tokens":5,"cache_creation_input_tokens":300,"cache_creation_5m_input_tokens":100,"cache_creation_1h_input_tokens":200,"output_tokens":1}`))
		if err != nil || len(r.Usage.CacheWriteTokens) != 1 || r.Usage.CacheWriteTokens[""] != 300 ||
			r.Usage.Extra.Of("anthropic.messages")["cache_creation_1h_input_tokens"] == nil {
			t.Errorf("%s: flat: %+v %v, %v", name, r.Usage.CacheWriteTokens, r.Usage.Extra, err)
		}
	}
}

// Merging a stream's usage objects read on their own follows each dialect's basis: where the input total
// holds its cached tokens (Chat Completions' prompt_tokens, Responses' input_tokens, Gemini's
// promptTokenCount), a later object stating only the cached part leaves the total as it was; where the
// input leaves them out (Anthropic's input_tokens, Bedrock's Messages bodies alike), the parts add up.
func TestMergeAcrossDialects(t *testing.T) {
	for _, c := range []struct {
		dialect, total, cached string
		input, read, uncached  int64
	}{
		{"openai.chat_completions", `{"prompt_tokens":100}`, `{"prompt_tokens_details":{"cached_tokens":80}}`, 100, 80, 20},
		{"openai.responses", `{"input_tokens":100}`, `{"input_tokens_details":{"cached_tokens":80}}`, 100, 80, 20},
		{"google.generate_content", `{"promptTokenCount":100}`, `{"cachedContentTokenCount":80}`, 100, 80, 20},
		{"anthropic.messages", `{"input_tokens":20}`, `{"cache_read_input_tokens":80}`, 100, 80, 20},
		{"bedrock.anthropic_messages", `{"input_tokens":20}`, `{"cache_read_input_tokens":80}`, 100, 80, 20},
	} {
		d, err := dialect.Lookup[dialect.Dialect](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		a, err := d.DecodeUsage([]byte(c.total))
		if err != nil {
			t.Fatal(err)
		}
		b, err := d.DecodeUsage([]byte(c.cached))
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range []*neutral.Usage{neutral.Merge(&a.Usage, &b.Usage), neutral.Merge(&b.Usage, &a.Usage)} {
			if int64(u.InputTokens) != c.input || int64(u.CacheReadTokens) != c.read {
				t.Errorf("%s: %d input, %d cached; want %d, %d", c.dialect, u.InputTokens, u.CacheReadTokens, c.input, c.read)
				continue
			}
			qs, err := pricing.Quantities(*u, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range qs {
				if q.Meter == "text_in" && q.Quantity.Cmp(big.NewRat(c.uncached, 1)) != 0 {
					t.Errorf("%s: text_in %s, want %d", c.dialect, q.Quantity, c.uncached)
				}
			}
		}
	}
}

// A detail count stated as null is no count, and its numeric siblings are counts all the same: read on
// its own and in an answer, the modality split holds them and not the null one, which an answer written
// again states as null as it came.
func TestNullDetailKeepsSiblings(t *testing.T) {
	for _, c := range []struct {
		dialect, usage, body string
		want                 map[string]int
		written              string
	}{
		{"openai.images_generations", `{"input_tokens":100,"input_tokens_details":{"image_tokens":90,"text_tokens":null},"output_tokens":5,"total_tokens":105}`,
			`{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}],"usage":%s}`, map[string]int{"image": 90}, `"text_tokens":null`},
		{"openai.audio_transcriptions", `{"type":"tokens","input_tokens":100,"input_token_details":{"audio_tokens":90,"text_tokens":null},"output_tokens":5,"total_tokens":105}`,
			`{"text":"Hi","usage":%s}`, map[string]int{"audio": 90}, `"text_tokens":null`},
	} {
		d, err := dialect.Lookup[dialect.Dialect](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		r, err := d.DecodeUsage([]byte(c.usage))
		if err != nil || !reflect.DeepEqual(r.Usage.InputByModality, c.want) {
			t.Errorf("%s: on its own %v, %v; want %v", c.dialect, r.Usage.InputByModality, err, c.want)
		}
		body := []byte(fmt.Sprintf(c.body, c.usage))
		var written []byte
		switch a := any(d).(type) {
		case *dialect.Images:
			resp, err := a.DecodeResponse(http.Header{}, body)
			if err != nil || !reflect.DeepEqual(resp.Usage.InputByModality, c.want) {
				t.Errorf("%s: in an answer %+v, %v", c.dialect, resp.Usage, err)
				continue
			}
			written, _, err = a.EncodeResponse(http.Header{}, resp)
			if err != nil {
				t.Fatal(err)
			}
		case *dialect.Transcriptions:
			resp, err := a.DecodeResponse(http.Header{}, body)
			if err != nil || !reflect.DeepEqual(resp.Usage.InputByModality, c.want) {
				t.Errorf("%s: in an answer %+v, %v", c.dialect, resp.Usage, err)
				continue
			}
			written, _, err = a.EncodeResponse(http.Header{"Content-Type": {"application/json"}}, resp)
			if err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Contains(written, []byte(c.written)) || !bytes.Contains(written, []byte(`90`)) {
			t.Errorf("%s: written %s", c.dialect, written)
		}
	}
}

// Counts inside lists are counts too: a modality list's or a grounding list's count written as a string
// is left out and named, never read as 0, and the list's other entries are read all the same.
func TestStringCountsInLists(t *testing.T) {
	for _, c := range []struct {
		dialect, raw, unread string
		check                func(u neutral.Usage) bool
	}{
		{"google.interactions", `{"total_input_tokens":10,"input_tokens_by_modality":[{"modality":"text","tokens":4},{"modality":"audio","tokens":"6"}]}`,
			"input_tokens_by_modality.1.tokens", func(u neutral.Usage) bool { _, a := u.InputByModality["audio"]; return u.InputTokens == 10 && !a }},
		{"google.interactions", `{"total_input_tokens":10,"grounding_tool_count":[{"type":"google_search","count":"2"}]}`,
			"grounding_tool_count.0.count", func(u neutral.Usage) bool { return u.InputTokens == 10 && len(u.ToolUses) == 0 }},
		{"google.transcribe", `{"total_input_tokens":10,"input_tokens_by_modality":[{"modality":"audio","tokens":"10"}]}`,
			"input_tokens_by_modality.0.tokens", func(u neutral.Usage) bool { _, a := u.InputByModality["audio"]; return u.InputTokens == 10 && !a }},
		{"google.generate_content", `{"promptTokenCount":10,"promptTokensDetails":[{"modality":"TEXT","tokenCount":4},{"modality":"AUDIO","tokenCount":"6"}]}`,
			"promptTokensDetails.1.tokenCount", func(u neutral.Usage) bool {
				_, a := u.InputByModality["audio"]
				return u.InputTokens == 10 && u.InputByModality["text"] == 4 && !a
			}},
		{"google.embed_content", `{"promptTokenCount":10,"promptTokenDetails":[{"modality":"TEXT","tokenCount":"10"}]}`,
			"promptTokenDetails.0.tokenCount", func(u neutral.Usage) bool { return u.InputTokens == 10 && len(u.InputByModality) == 0 }},
		{"bedrock.converse", `{"inputTokens":1,"cacheWriteInputTokens":10,"cacheDetails":[{"inputTokens":"10","ttl":"5m"}]}`,
			"cacheDetails.0.inputTokens", func(u neutral.Usage) bool { _, m := u.CacheWriteTokens["5m"]; return !m }},
	} {
		d, err := dialect.Lookup[dialect.Dialect](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		r, err := d.DecodeUsage([]byte(c.raw))
		if err != nil || !slices.Equal(unreadNames(r.Usage), []string{c.unread}) || !c.check(r.Usage) {
			t.Errorf("%s: %s: %v, %+v", c.dialect, c.raw, err, r.Usage)
		}
	}
}

// A detail read as null and the same detail counted in another report of the answer merge to the count, in
// either order and for a count of zero too: the null is written back only where no count stands.
func TestNullDetailMergedWithCount(t *testing.T) {
	for _, c := range []struct{ dialect, null, counted, body string }{
		{"openai.images_generations",
			`{"input_tokens":100,"input_tokens_details":{"image_tokens":90,"text_tokens":null},"output_tokens":5,"total_tokens":105}`,
			`{"input_tokens":100,"input_tokens_details":{"image_tokens":90,"text_tokens":%d},"output_tokens":5,"total_tokens":105}`,
			`{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
		{"openai.audio_transcriptions",
			`{"type":"tokens","input_tokens":100,"input_token_details":{"audio_tokens":90,"text_tokens":null},"output_tokens":5,"total_tokens":105}`,
			`{"type":"tokens","input_tokens":100,"input_token_details":{"audio_tokens":90,"text_tokens":%d},"output_tokens":5,"total_tokens":105}`,
			`{"text":"Hi","usage":{"type":"tokens","input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
	} {
		d, err := dialect.Lookup[dialect.Dialect](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range []int{5, 0} {
			for _, nullFirst := range []bool{true, false} {
				a, err := d.DecodeUsage([]byte(c.null))
				if err != nil {
					t.Fatal(err)
				}
				b, err := d.DecodeUsage([]byte(fmt.Sprintf(c.counted, n)))
				if err != nil {
					t.Fatal(err)
				}
				if !nullFirst {
					a, b = b, a
				}
				merged := neutral.Merge(&a.Usage, &b.Usage)
				var written []byte
				switch x := any(d).(type) {
				case *dialect.Images:
					resp, err := x.DecodeResponse(http.Header{}, []byte(c.body))
					if err != nil {
						t.Fatal(err)
					}
					resp.Usage = merged
					written, _, err = x.EncodeResponse(http.Header{}, resp)
					if err != nil {
						t.Fatal(err)
					}
				case *dialect.Transcriptions:
					resp, err := x.DecodeResponse(http.Header{}, []byte(c.body))
					if err != nil {
						t.Fatal(err)
					}
					resp.Usage = merged
					written, _, err = x.EncodeResponse(http.Header{"Content-Type": {"application/json"}}, resp)
					if err != nil {
						t.Fatal(err)
					}
				}
				if want := fmt.Sprintf(`"text_tokens":%d`, n); !bytes.Contains(written, []byte(want)) || bytes.Contains(written, []byte(`"text_tokens":null`)) {
					t.Errorf("%s: count %d, null first %v: written %s", c.dialect, n, nullFirst, written)
				}
			}
		}
	}
}
