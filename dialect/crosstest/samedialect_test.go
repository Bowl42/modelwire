package crosstest

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// Decoding and encoding again in the same dialect loses nothing: every dialect's own samples, whole
// responses decoded and encoded again, streams decoded and both accumulated into a whole response and
// written again event by event, all with no loss allowed (no WithResponseLoss). A loss here is a
// decoder filling what its own encoder does not write back, or an encoder writing a field it does not
// account as written.

// accumulator builds a whole response of a kind from its stream's events.
type accumulator[E, Resp any] interface {
	Add(E) error
	Response() (*Resp, *neutral.Error)
}

// ownSamples are a dialect's own samples: whole responses, and streams with the request they answer.
type ownSamples[Req, Resp, E any] struct {
	name      string
	responses []string
	streams   []streamSample
	// streamReq asks for the stream the samples are (nil: the kind does not stream)
	streamReq func() *Req
	// acc accumulates a stream (nil: the kind has no accumulator; streams are only written again)
	acc func() accumulator[E, Resp]
	// lenient: the samples are a package's files by name, some of which are another dialect's of the
	// package (a generations and an edits endpoint share testdata): a sample that does not decode is
	// skipped, as long as one of the dialect's samples does
	lenient bool
}

// beyondWhole are the facts a dialect's stream states and its whole answer has no member for, by
// dialect: what an accumulated stream loses as a whole answer (the loss's code and the start of its path),
// each with why it cannot be written. They are the only losses TestSameDialectRoundTrip takes, and each
// must still be met (a fact that becomes writable leaves the list).
var beyondWhole = map[string][]inherent{
	"bedrock.anthropic_messages": {metricsOnly("bedrock.anthropic_messages")},
	"bedrock.meta_llama":         {metricsOnly("bedrock.meta_llama")},
	"bedrock.nova_messages":      {metricsOnly("bedrock.nova_messages")},
	"bedrock.mistral_text_completion": {metricsOnly("bedrock.mistral_text_completion"),
		{"usage_field", "usage.", "the whole body has no counts: the stream states them in the invocation metrics only", ""}},
	"dashscope.speech_synthesizer": {
		{"not_read_back", "format.", "the whole answer states no format: a stream's start event has it from the request and the documented defaults", ""},
		{"not_read_back", "words[", "the whole answer has no word timings: the stream's sentence events carry them", ""},
		{"not_read_back", "sentences[", "the whole answer has no sentences: the stream's sentence events carry them", ""}},
	"minimax.t2a": {
		{"not_read_back", "words[", "the whole answer links a subtitle file: the stream's chunks carry the timings inline", ""},
		{"not_read_back", "sentences[", "the whole answer links a subtitle file: the stream's chunks carry the timings inline", ""}},
	"dashscope.audio_asr": {
		{"not_read_back", "segments[", "a segment's revision counts the stream's partial results, which a whole answer has none of", ".revision"}},
}

// beyondWriter are the losses a dialect's stream writer reports of its own stream, by dialect: what it
// does not write again by design, with why.
var beyondWriter = map[string][]inherent{
	"dashscope.minimax_speech": {aggregate},
	"minimax.t2a":              {aggregate},
}

// inherent is a loss a round trip within one dialect takes: its code, the start of its path, and why;
// with a field, only that member of an element of the list the path starts (path "segments[", field
// ".revision": segments[3].revision and nothing else of a segment).
type inherent struct{ code, path, why, field string }

// covers reports whether the inherent loss is the loss of code at path.
func (in inherent) covers(code, path string) bool {
	rest, ok := strings.CutPrefix(path, in.path)
	if code != in.code || !ok {
		return false
	}
	if in.field == "" {
		return true
	}
	index, ok := strings.CutSuffix(rest, "]"+in.field)
	if !ok || index == "" {
		return false
	}
	for _, c := range index {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func metricsOnly(name string) inherent {
	return inherent{"response_field", "extra[" + name + "][amazon-bedrock-invocationMetrics]",
		"Bedrock sends its invocation metrics on a stream's last chunk only; InvokeModel's whole answer has no member or documented header for them", ""}
}

// aggregate: the dialect's last event repeats the whole audio; writing it again would hold every byte of
// the stream, and stream writers hold constant memory.
var aggregate = inherent{"aggregated_audio", "audio", "the last event repeats the whole audio; a writer holding constant memory keeps no copy of it", ""}

// takes lists the codes of a list of inherent losses, sorted (WithResponseLoss), and reports the issues
// none of them names; met records the ones that named one.
func takes(t *testing.T, what string, l []inherent, is []dialect.Issue, met map[inherent]bool) {
	t.Helper()
	for _, x := range is {
		found := false
		for _, in := range l {
			if in.covers(x.Code, x.Path) {
				found, met[in] = true, true
			}
		}
		if !found {
			t.Errorf("%s: lost %s (%s): %s", what, x.Path, x.Code, x.Message)
		}
	}
}

func codes(l []inherent) []string {
	var out []string
	for _, in := range l {
		if !slices.Contains(out, in.code) {
			out = append(out, in.code)
		}
	}
	sort.Strings(out)
	return out
}

// roundTrip runs a dialect's samples through decode and encode in the dialect, reporting every loss and
// every sample that does not decode (unless lenient). It returns how many samples it checked.
func roundTrip[Req, Resp, E any](t *testing.T, s ownSamples[Req, Resp, E], met map[inherent]bool) int {
	t.Helper()
	a, err := dialect.Lookup[*dialect.API[Req, Resp, E]](s.name)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range s.responses {
		resp, err := a.DecodeResponse(http.Header{}, read(t, f))
		if err != nil {
			if !s.lenient {
				t.Errorf("%s (%s): %v", s.name, f, err)
			}
			continue
		}
		checked++
		// no loss allowed: a decoded answer encodes again whole, its usage read back as it was
		body, _, err := a.EncodeResponse(http.Header{}, resp)
		if err != nil {
			t.Errorf("%s (%s): the response does not encode again: %v", s.name, f, err)
			continue
		}
		sameUsage(t, fmt.Sprintf("%s (%s)", s.name, f), a, resp, body)
	}
	for _, sm := range s.streams {
		req := s.streamReq()
		st := a.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{}, Body: nopCloser{bytes.NewReader(streamBytes(t, sm))}},
			dialect.ForRequest(req))
		var start *E
		if first, err := st.Start(); err == nil {
			start = &first // the start event, which a speech stream's descriptor reads its format from
		}
		var es []E
		for st.Next() {
			es = append(es, st.Event())
		}
		if err := st.Err(); err != nil || len(es) == 0 {
			if !s.lenient {
				t.Errorf("%s (%s): the stream does not decode: %v", s.name, sm.file, err)
			}
			continue
		}
		checked++
		what := fmt.Sprintf("%s (%s)", s.name, sm.file)
		var accumulated *Resp // the stream as a whole answer
		if s.acc != nil {
			resp, ne := accumulateAll(s.acc(), es)
			if ne != nil {
				t.Errorf("%s: the stream ends in an error: %v", what, ne)
				continue
			}
			accumulated = resp
			l := beyondWhole[s.name]
			body, is, err := a.EncodeResponse(http.Header{}, resp, dialect.WithResponseLoss(codes(l)...))
			if err != nil {
				t.Errorf("%s: the accumulated stream does not encode as a response: %v", what, err)
			} else if len(l) == 0 {
				sameUsage(t, what+" as a whole answer", a, resp, body)
			}
			takes(t, what+" as a whole answer", l, is, met)
		}
		d, err := a.DescribeStream(req, start)
		if err != nil {
			t.Errorf("%s: %v", what, err)
			continue
		}
		l := beyondWriter[s.name]
		var buf bytes.Buffer
		w := a.NewStreamWriter(&buf, d, dialect.WithResponseLoss(codes(l)...))
		for i, e := range es {
			if err = w.Write(e); err != nil {
				err = fmt.Errorf("event %d: %w", i, err)
				break
			}
		}
		if err == nil {
			err = w.Close()
		}
		if err != nil {
			t.Errorf("%s: the stream does not write again: %v", what, err)
			continue
		}
		takes(t, what+" written again", l, w.Losses(), met)
		if accumulated == nil {
			continue
		}
		// the stream written again accumulates to the same usage
		again := a.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{}, Body: nopCloser{bytes.NewReader(buf.Bytes())}},
			dialect.ForRequest(req))
		var es2 []E
		for again.Next() {
			es2 = append(es2, again.Event())
		}
		if err := again.Err(); err != nil {
			t.Errorf("%s: the stream written again does not decode: %v", what, err)
			continue
		}
		if back, ne := accumulateAll(s.acc(), es2); ne != nil {
			t.Errorf("%s: the stream written again ends in an error: %v", what, ne)
		} else {
			equalUsage(t, what+" written again", usageOf(reflect.ValueOf(accumulated)), usageOf(reflect.ValueOf(back)))
		}
	}
	return checked
}

// accumulateAll builds the whole answer of a stream's events.
func accumulateAll[E, Resp any](acc accumulator[E, Resp], es []E) (*Resp, *neutral.Error) {
	for _, e := range es {
		if err := acc.Add(e); err != nil {
			return nil, &neutral.Error{Message: err.Error()}
		}
	}
	return acc.Response()
}

// sameUsage reports a usage that does not read back from the body it was encoded into as it was
// (equalUsage).
func sameUsage[Req, Resp, E any](t *testing.T, what string, a *dialect.API[Req, Resp, E], resp *Resp, body []byte) {
	t.Helper()
	back, err := a.DecodeResponse(http.Header{}, body)
	if err != nil {
		t.Errorf("%s: the answer written does not decode: %v", what, err)
		return
	}
	equalUsage(t, what, usageOf(reflect.ValueOf(resp)), usageOf(reflect.ValueOf(back)))
}

// equalUsage reports a usage read back other than it was written: a count dropped or made up, a
// reported 0 left out, a key of a map gone (Raw, the bytes read, aside).
func equalUsage(t *testing.T, what string, want, got *neutral.Usage) {
	t.Helper()
	if want == nil && got == nil {
		return
	}
	if want == nil || got == nil {
		t.Errorf("%s: usage %+v reads back as %+v", what, want, got)
		return
	}
	w, g := *want, *got
	w.Raw, g.Raw = nil, nil
	if !reflect.DeepEqual(w, g) {
		t.Errorf("%s: usage %+v reads back as %+v", what, w, g)
	}
}

type nopCloser struct{ *bytes.Reader }

func (nopCloser) Close() error { return nil }

// streamSamples lists a package's stream samples: its testdata files named stream (server-sent events or
// the dialect's text stream), but for the error streams, which end in an error rather than a response.
func streamSamples(t *testing.T, pkg string) []streamSample {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(root, pkg, "testdata"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []streamSample
	for _, f := range files {
		n := f.Name()
		if strings.Contains(n, "stream") && !strings.Contains(n, "error") && !strings.Contains(n, "failed") &&
			(strings.HasSuffix(n, ".sse") || strings.HasSuffix(n, ".txt")) {
			out = append(out, streamSample{filepath.Join(root, pkg, "testdata", n), sse})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].file < out[j].file })
	return out
}

// otherDialects are the dialects of the other kinds of endpoints, by kind, with their packages.
var otherDialects = map[string][]mediaDialect{
	"files": {{"anthropic.files", "anthropic/files", ""}, {"ark.files", "ark/files", ""}, {"minimax.files", "minimax/files", ""},
		{"openai.files", "openai/files", ""}},
	"batches": {{"ark.batch_jobs", "ark/batches", ""}, {"ark.batch_job_actions", "ark/batches", ""},
		{"google.async_batch_embed_content", "google/asyncbatchembed", ""}, {"openai.batches", "openai/batches", ""}},
	"models": {{"anthropic.models", "anthropic/models", ""}, {"google.models", "google/models", ""}, {"openai.models", "openai/models", ""},
		{"openrouter.models", "openrouter/models", ""}},
	"tokens": {{"anthropic.count_tokens", "anthropic/counttokens", ""}, {"moonshot.token_estimate", "moonshot/tokenizers", ""},
		{"zhipu.tokenizer", "zhipu/tokenizer", ""}},
	"prompts": {{"minimax.image_context_ir", "minimax/imagecontext", ""}},
}

// gatewaySamples are the gateway tests' upstream answers, by dialect.
var gatewaySamples = map[string]struct {
	responses []string
	streams   []streamSample
}{
	"anthropic.messages": {responses: []string{filepath.Join("testdata", "anthropic_response.json")},
		streams: []streamSample{{filepath.Join("testdata", "anthropic_stream.sse"), sse}, {filepath.Join("testdata", "anthropic_stream_response.sse"), sse}}},
	"bedrock.converse":        {responses: []string{filepath.Join("testdata", "converse_response.json")}},
	"openai.chat_completions": {streams: []streamSample{{filepath.Join("testdata", "openai_chat_stream_response.sse"), sse}}},
}

// kind is one dialect's samples, ready to be run by a generic check of their types.
type kind struct {
	name string
	// named: the package has samples named as answers (response, poll, result) or streams, at least one
	// of which must decode
	named bool
	round func(t *testing.T, met map[inherent]bool) int
	zero  func(t *testing.T) int
	// usage reads every usage object the samples carry on its own (standaloneUsage)
	usage func(t *testing.T) usageObjects
	// raw compares the usage the raw paths read with the decoded answers' (rawUsage)
	raw func(t *testing.T) int
}

func kindOf[Req, Resp, E any](s ownSamples[Req, Resp, E], named bool) kind {
	return kind{name: s.name, named: named,
		round: func(t *testing.T, met map[inherent]bool) int { return roundTrip(t, s, met) },
		zero:  func(t *testing.T) int { return zeroUsage(t, s) },
		usage: func(t *testing.T) usageObjects { return standaloneUsage(t, s) },
		raw:   func(t *testing.T) int { return rawUsage(t, s) }}
}

// sweep calls f with every dialect's samples: the chat dialects' listed ones and the gateway tests'
// upstream answers, and the other dialects' packages' answers and streams.
func sweep(t *testing.T, f func(k kind)) {
	t.Helper()
	for _, d := range chatDialects {
		g := gatewaySamples[d.name]
		f(kindOf(ownSamples[neutral.Request, neutral.Response, neutral.Event]{name: d.name,
			responses: append(append([]string(nil), d.responses...), g.responses...),
			streams:   append(append([]streamSample(nil), d.streams...), g.streams...),
			streamReq: func() *neutral.Request { return &neutral.Request{Stream: true} },
			acc:       func() accumulator[neutral.Event, neutral.Response] { return &neutral.Accumulator{} }}, true))
	}
	// a package's answers: every JSON sample but its requests and error bodies (responses, job states,
	// results); those another dialect of the package answers with do not decode, and are skipped (lenient)
	whole := func(pkg string) []string {
		var out []string
		for _, f := range samples(t, pkg, ".json") {
			if n := filepath.Base(f); !strings.Contains(n, "request") && !strings.Contains(n, "error") {
				out = append(out, f)
			}
		}
		return out
	}
	named := func(d mediaDialect) bool {
		return len(samples(t, d.pkg, "response", "poll", "result")) > 0 || len(streamSamples(t, d.pkg)) > 0
	}
	for _, d := range registered(t, imageDialects) {
		f(kindOf(ownSamples[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg), streams: streamSamples(t, d.pkg),
			streamReq: func() *neutral.ImageRequest { return &neutral.ImageRequest{Stream: true} }}, named(d)))
	}
	for _, d := range registered(t, videoDialects) {
		f(kindOf(ownSamples[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg)}, named(d)))
	}
	for _, d := range registered(t, speechDialects) {
		f(kindOf(ownSamples[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg), streams: streamSamples(t, d.pkg),
			streamReq: func() *neutral.SpeechRequest { return &neutral.SpeechRequest{Stream: neutral.FramingEvents} },
			acc:       func() accumulator[neutral.SpeechEvent, neutral.SpeechResponse] { return &neutral.SpeechAccumulator{} }}, named(d)))
	}
	for _, d := range registered(t, transcriptionDialects) {
		f(kindOf(ownSamples[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent]{name: d.name,
			lenient: true, responses: whole(d.pkg), streams: streamSamples(t, d.pkg),
			streamReq: func() *neutral.TranscriptionRequest {
				return &neutral.TranscriptionRequest{Stream: neutral.FramingEvents}
			},
			acc: func() accumulator[neutral.TranscriptionEvent, neutral.TranscriptionResponse] {
				return &neutral.TranscriptionAccumulator{}
			}}, named(d)))
	}
	for _, d := range registered(t, embeddingDialects) {
		f(kindOf(ownSamples[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg)}, named(d)))
	}
	for _, d := range otherDialects["files"] {
		f(kindOf(ownSamples[neutral.FileRequest, neutral.FileResponse, dialect.NoEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg)}, named(d)))
	}
	for _, d := range otherDialects["batches"] {
		f(kindOf(ownSamples[neutral.BatchRequest, neutral.BatchResponse, dialect.NoEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg)}, named(d)))
	}
	for _, d := range otherDialects["models"] {
		f(kindOf(ownSamples[neutral.ModelsRequest, neutral.ModelList, dialect.NoEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg)}, named(d)))
	}
	for _, d := range otherDialects["tokens"] {
		f(kindOf(ownSamples[neutral.CountTokensRequest, neutral.CountTokensResponse, dialect.NoEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg)}, named(d)))
	}
	for _, d := range otherDialects["prompts"] {
		f(kindOf(ownSamples[neutral.ImageRequest, neutral.PromptRevision, dialect.NoEvent]{name: d.name, lenient: true,
			responses: whole(d.pkg)}, named(d)))
	}
}

func TestSameDialectRoundTrip(t *testing.T) {
	met := map[inherent]bool{}
	total, dialects := 0, 0
	sweep(t, func(k kind) {
		n := k.round(t, met)
		if n == 0 && k.named {
			t.Errorf("%s: none of its samples decodes", k.name)
		}
		if n > 0 {
			total, dialects = total+n, dialects+1
		}
	})
	t.Logf("%d samples of %d dialects decoded and encoded again", total, dialects)
	for name, ls := range map[string]map[string][]inherent{"whole answers": beyondWhole, "stream writers": beyondWriter} {
		for d, l := range ls {
			for _, in := range l {
				if !met[in] {
					t.Errorf("%s of %s: no sample loses %s (%s) any more: %s", name, d, in.path, in.code, in.why)
				}
			}
		}
	}
}

// Every dialect of the module is swept by TestSameDialectRoundTrip.
func TestSameDialectCoversEveryDialect(t *testing.T) {
	in := map[string]bool{}
	for _, d := range chatDialects {
		in[d.name] = true
	}
	for _, l := range [][]mediaDialect{imageDialects, videoDialects, speechDialects, transcriptionDialects, embeddingDialects} {
		for _, d := range l {
			in[d.name] = true
		}
	}
	for _, l := range otherDialects {
		for _, d := range l {
			in[d.name] = true
		}
	}
	for _, n := range dialect.Names() {
		if !in[n] {
			t.Errorf("%s is a dialect the same-dialect sweep does not cover", n)
		}
	}
}

// A gateway passing an Anthropic Messages stream through: the stream read, accumulated and written as a
// whole Messages answer, with no loss allowed. The stop reason is the stream's own word, and the cache
// counts the upstream reported as 0 are written as 0.
func TestAnthropicStreamAsWholeAnswer(t *testing.T) {
	stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi."}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}

event: message_stop
data: {"type":"message_stop"}

`
	a, err := dialect.Lookup[*dialect.API[neutral.Request, neutral.Response, neutral.Event]]("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	st := a.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{}, Body: nopCloser{bytes.NewReader([]byte(stream))}},
		dialect.ForRequest(&neutral.Request{Stream: true}))
	var acc neutral.Accumulator
	for st.Next() {
		if err := acc.Add(st.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Err(); err != nil {
		t.Fatal(err)
	}
	resp, ne := acc.Response()
	if ne != nil {
		t.Fatal(ne)
	}
	body, is, err := a.EncodeResponse(http.Header{}, resp)
	if err != nil || len(is) > 0 {
		t.Fatalf("%v %v", err, is)
	}
	for _, w := range []string{`"stop_reason":"end_turn"`, `"cache_creation_input_tokens":0`, `"cache_read_input_tokens":0`} {
		if !bytes.Contains(body, []byte(w)) {
			t.Errorf("wrote %s, without %s", body, w)
		}
	}
}

// The ASR revision allowance takes a segment's revision and nothing else of a segment: lost text or
// timestamps still fail the round trip.
func TestInherentLossIsNarrow(t *testing.T) {
	var asr inherent
	for _, in := range beyondWhole["dashscope.audio_asr"] {
		asr = in
	}
	for path, want := range map[string]bool{
		"segments[0].revision": true, "segments[12].revision": true,
		"segments[0].text": false, "segments[0].start": false, "segments[0].words[1].revision": false,
		"segments[x].revision": false, "segments[].revision": false, "segments[0].revision_count": false,
	} {
		if got := asr.covers("not_read_back", path); got != want {
			t.Errorf("%s: covered %v, want %v", path, got, want)
		}
	}
	if asr.covers("usage_field", "segments[0].revision") {
		t.Error("another code is covered")
	}
}
