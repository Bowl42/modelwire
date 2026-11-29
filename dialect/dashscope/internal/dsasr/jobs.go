// Package dsasr holds what DashScope's transcription codecs share: the answer of an asynchronous
// recognition task (submit and poll, {"request_id", "output": {"task_id", "task_status", ...}, "usage"}),
// the recognition result file the finished task links to, the recognized sentences and words, and the
// usage counts (audio seconds as Units audio_in_duration, exact from the JSON literal).
package dsasr

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Job is how a dialect's task answer carries its result and usage.
type Job struct {
	Name string
	// Results: the result is output.results[] (one per file; the dialect takes one file): the first
	// result's transcription_url, a failed subtask's code and message. Else output.result.transcription_url.
	Results bool
	// Seconds is the usage member counting the audio's seconds.
	Seconds Seconds
}

// Seconds is the usage member counting the audio's seconds (Units audio_in_duration): its Name
// (duration, seconds); Whole where the dialect's documentation types it integer, a fraction (5.0 too)
// then being no count.
type Seconds struct {
	Name  string
	Whole bool
}

// audioIn is the count the audio's seconds are.
var audioIn = neutral.CountIn(neutral.UsageUnits, "audio_in_duration")

// Extra keys of a decoded task answer, under the dialect.
const (
	keyRequestID = "request_id"
	keyOutput    = "output"
	keyResults   = "results"
	keyResult    = "result"
)

// Decode reads a task's start or a poll's answer: the task id and status, a failed task's (or the one
// subtask's) error, the result file's URL as Result, the usage; the rest stays in Extra.
func (j Job) Decode(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, dsapi.DecodeError(j.Name, w)
	}
	r, err := dsapi.ParseResponse(j.Name, w.Body)
	if err != nil {
		return nil, err
	}
	if r.Output == nil {
		if _, ok := r.Top["code"]; ok {
			return nil, dsapi.DecodeError(j.Name, w)
		}
		return nil, fmt.Errorf("%s response: no output", j.Name)
	}
	resp := &neutral.TranscriptionResponse{Origin: j.Name}
	out := r.Output
	job := &neutral.Job{ID: out.String("task_id")}
	st := out.String("task_status")
	job.Status, job.Detail = dsapi.Statuses[st], st
	job.Error = dsapi.JobError(j.Name, out.String("code"), out.String("message"))
	if j.Results {
		if raw, ok := out.TakeRaw("results"); ok && !jsonNull(raw) {
			var items []json.RawMessage
			if err := json.Unmarshal(raw, &items); err != nil {
				return nil, fmt.Errorf("%s response: results: %w", j.Name, err)
			}
			if len(items) > 0 {
				o, err := wirejson.Parse(items[0])
				if err != nil {
					return nil, fmt.Errorf("%s response: results: %w", j.Name, err)
				}
				if u := o.String("transcription_url"); u != "" {
					resp.Result = &neutral.Media{URL: u}
				}
				if e := dsapi.JobError(j.Name, o.String("code"), o.String("message")); e != nil && job.Error == nil {
					job.Error = e
					if o.String("subtask_status") == "FAILED" || o.String("subtask_status") == "" {
						job.Status = neutral.JobFailed
					}
				}
			}
			resp.Extra.Set(j.Name, keyResults, raw)
		}
	} else if raw, ok := out.TakeRaw("result"); ok && !jsonNull(raw) {
		o, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s response: result: %w", j.Name, err)
		}
		if u := o.String("transcription_url"); u != "" {
			resp.Result = &neutral.Media{URL: u}
		}
		if len(o) > 0 {
			resp.Extra.Set(j.Name, keyResult, mustObject(o))
		}
	}
	resp.Job = job
	if len(out) > 0 {
		resp.Extra.Set(j.Name, keyOutput, mustObject(out))
	}
	if r.Usage != nil {
		resp.Usage = SecondsUsage(j.Name, j.Seconds, r.Usage, r.UsageRaw)
	}
	if r.RequestID != "" {
		resp.Extra.Set(j.Name, keyRequestID, mediawire.JSON(r.RequestID))
	}
	mediawire.Keep(&resp.Extra, j.Name, r.Top.Rest())
	return resp, nil
}

// Encode writes a task answer. A response without a job is not one: the dialect answers with tasks only.
func (j Job) Encode(r *neutral.TranscriptionResponse) ([]byte, error) {
	if r.Job == nil {
		return nil, fmt.Errorf("%s: the answer is a task; a whole transcript has no form here (it is in the result file)", j.Name)
	}
	kept := r.Extra.Of(j.Name)
	if r.Origin != j.Name {
		kept = nil
	}
	var b wirejson.Builder
	if raw, ok := kept[keyRequestID]; ok {
		b.Set("request_id", raw)
	}
	var out wirejson.Builder
	out.Set("task_id", r.Job.ID)
	st := r.Job.Detail
	if _, known := dsapi.Statuses[st]; st == "" || !known || r.Origin != j.Name {
		st = dsapi.WireStatuses[r.Job.Status]
	}
	if st != "" {
		out.Set("task_status", st)
	}
	if j.Results {
		switch raw, ok := kept[keyResults]; {
		case ok:
			out.Set("results", raw)
		case r.Result != nil && r.Result.URL != "":
			out.Set("results", json.RawMessage(`[{"transcription_url":`+string(mediawire.JSON(r.Result.URL))+`}]`))
		}
	} else {
		var res wirejson.Builder
		if r.Result != nil && r.Result.URL != "" {
			res.Set("transcription_url", r.Result.URL)
		}
		if raw, ok := kept[keyResult]; ok {
			if o, err := wirejson.Parse(raw); err == nil {
				res.Merge(o)
			}
		}
		if len(res.Bytes()) > 2 {
			out.Set("result", json.RawMessage(res.Bytes()))
		}
	}
	if e := r.Job.Error; e != nil {
		_, inResults := kept[keyResults]
		if !(j.Results && inResults) {
			code := e.Code
			if code == "" || e.Origin != j.Name {
				code = dsapi.CodeOf(e.Kind)
			}
			out.Set("code", code)
			out.Set("message", e.Message)
		}
	}
	if raw, ok := kept[keyOutput]; ok {
		if o, err := wirejson.Parse(raw); err == nil {
			out.Merge(o)
		}
	}
	b.Set("output", json.RawMessage(out.Bytes()))
	if r.Usage != nil {
		b.Set("usage", json.RawMessage(AppendSecondsUsage(nil, j.Name, j.Seconds, r.Usage)))
	}
	rest := map[string]json.RawMessage{}
	for k, v := range kept {
		switch k {
		case keyRequestID, keyOutput, keyResults, keyResult:
		default:
			rest[k] = v
		}
	}
	b.Merge(rest)
	return b.Bytes(), nil
}

// DecodeSecondsUsage reads a usage object on its own as the response and stream decoders read one
// (SecondsUsage); an error only where it is not one JSON object.
func DecodeSecondsUsage(name string, seconds Seconds, raw []byte) (*neutral.Usage, error) {
	o, err := dsapi.ParseUsage(name, raw)
	if err != nil {
		return nil, err
	}
	return SecondsUsage(name, seconds, o, raw), nil
}

// SecondsUsage reads a usage object whose member seconds counts the audio's seconds (Units
// audio_in_duration, exact from the literal); input_tokens and output_tokens with Reported; the rest in
// the usage's Extra. A count or a length that is none (a string, a negative number; a fraction of
// tokens, or of seconds where they are Whole) is left out and named in Unread, kept in Extra as it came,
// the others read.
func SecondsUsage(name string, seconds Seconds, o wirejson.Object, raw json.RawMessage) *neutral.Usage {
	u := &neutral.Usage{Raw: raw}
	if v, ok := readSeconds(u, o, seconds); ok {
		u.Units = map[string]neutral.Decimal{"audio_in_duration": v}
	}
	dsapi.ReadCount(u, o, "input_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	dsapi.ReadCount(u, o, "output_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	mediawire.Keep(&u.Extra, name, o.Rest())
	return u
}

// readSeconds reads the audio's seconds (dsapi.ReadDecimal); Whole, a value that is no integer count is
// unread.
func readSeconds(u *neutral.Usage, o wirejson.Object, seconds Seconds) (neutral.Decimal, bool) {
	if seconds.Whole {
		if raw, ok := o[seconds.Name]; ok {
			if _, _, ok := jsonscan.Count(raw); !ok {
				u.AddUnread(seconds.Name, raw, audioIn)
				return "", false
			}
		}
	}
	return dsapi.ReadDecimal(u, o, seconds.Name, audioIn)
}

// AppendSecondsUsage appends the usage object SecondsUsage reads: the counts the usage states, an unread
// one written again as it came (from Extra), none written as 0 where it states none.
// No member is required: the pages the dialects are read from mark no response member required
// (qwen-audio-asr-http-api, qwen-asr-api-reference, fun-asr-recorded-speech-recognition-restful-api,
// checked 2026-11-22), so a count the usage does not state is left out and no loss is raised.
func AppendSecondsUsage(b []byte, name string, seconds Seconds, u *neutral.Usage) []byte {
	var o wirejson.Builder
	if v, ok := u.Units["audio_in_duration"]; ok {
		o.Set(seconds.Name, json.RawMessage(v))
	}
	if u.States(neutral.CountOf(neutral.UsageInputTokens)) {
		o.Set("input_tokens", u.InputTokens)
	}
	if u.States(neutral.CountOf(neutral.UsageOutputTokens)) {
		o.Set("output_tokens", u.OutputTokens)
	}
	o.Merge(u.Extra.Of(name))
	return append(b, o.Bytes()...)
}

// UsageLosses reports, for a usage written by AppendSecondsUsage, the counts it has no member for.
func UsageLosses(opt wire.ResponseOptions, u *neutral.Usage) {
	if u == nil {
		return
	}
	for _, k := range sortedUnits(u.Units) {
		if k != "audio_in_duration" {
			opt.Lost("usage_field", "usage.units."+k, "the usage counts audio seconds and tokens only")
		}
	}
	if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) || u.States(neutral.CountOf(neutral.UsageReasoningTokens)) || len(u.CacheWriteTokens) > 0 {
		opt.Lost("usage_field", "usage", "the usage has no place for cache or reasoning counts")
	}
}

func sortedUnits(m map[string]neutral.Decimal) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	for i := 1; i < len(ks); i++ {
		for k := i; k > 0 && ks[k] < ks[k-1]; k-- {
			ks[k], ks[k-1] = ks[k-1], ks[k]
		}
	}
	return ks
}

func mustObject(o wirejson.Object) json.RawMessage {
	b, err := json.Marshal(map[string]json.RawMessage(o))
	if err != nil {
		panic(err)
	}
	return b
}

func jsonNull(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) == 0 || string(b) == "null"
}

// ---------------------------------------------------------------- result files

// ResultFile is how a dialect's recognition result file describes the audio: the top-level member holding
// its properties (properties, audio_info) and, within it, the member stating its length in milliseconds
// ("" where none does).
type ResultFile struct {
	Name     string
	Info     string
	Duration string
}

// Read reads a result file as it arrives (gunzipped where h's Content-Encoding says gzip). The file is
// one JSON object, read whole: limits.Rest bounds it (0: no bound).
//
//   - Text is the transcript's text where the file holds one transcript (one channel); with several, the
//     file states no one text and Text is empty (the library does not join the channels' texts): each
//     sentence is a segment with its Channel.
//   - Segments are the sentences: ID sentence_id in decimal (prefixed "<channel_id>:" where the file holds
//     several transcripts, so that ids stay unique), times in milliseconds read as seconds, speaker_id as
//     Speaker, language and emotion where given, every one Final. Words are each sentence's words (their
//     punctuation kept in their Extra).
//   - Seconds is the audio's length where the file states it (Duration, milliseconds, exact); a length
//     that is no count of milliseconds is left out, named in the Unread of a Usage holding only it.
//   - The file's other members (file_url, the properties, each transcript's channel_id, its other
//     members and, with several transcripts, its text) stay in Extra.
func (f ResultFile) Read(r io.Reader, h http.Header, limits wire.BodyLimits) (*neutral.TranscriptionResponse, error) {
	if strings.EqualFold(strings.TrimSpace(h.Get("Content-Encoding")), "gzip") {
		z, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("%s result file: %w", f.Name, err)
		}
		defer z.Close()
		r = z
	}
	src := r
	if limits.Rest > 0 {
		src = io.LimitReader(r, limits.Rest+1)
	}
	b, err := io.ReadAll(src)
	if err != nil {
		return nil, err
	}
	if limits.Rest > 0 && int64(len(b)) > limits.Rest {
		return nil, fmt.Errorf("%s result file: %w", f.Name, wire.ErrBodyTooLarge)
	}
	return f.Decode(b)
}

// Decode reads a result file's bytes (see Read).
func (f ResultFile) Decode(b []byte) (*neutral.TranscriptionResponse, error) {
	o, err := wirejson.Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s result file: %w", f.Name, err)
	}
	resp := &neutral.TranscriptionResponse{Origin: f.Name}
	if f.Duration != "" {
		if raw, ok := o[f.Info]; ok && !jsonscan.IsNull(raw) {
			info, err := wirejson.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("%s result file: %s: %w", f.Name, f.Info, err)
			}
			if v, ok := info[f.Duration]; ok {
				// the audio's length, which the job bills, an integer count of milliseconds
				// (https://www.alibabacloud.com/help/en/model-studio/fun-asr-recorded-speech-recognition-restful-api
				// types original_duration_in_milliseconds integer): one that is none (a fraction too) is
				// left out (Seconds nil, never 0) and named in the usage's Unread, the file kept whole
				switch ms, stated, ok := jsonscan.Count(v); {
				case !ok:
					resp.Usage = &neutral.Usage{}
					resp.Usage.AddUnread(f.Info+"."+f.Duration, v, audioIn) // the length the job bills
				case stated:
					s := dsaudio.Millis(int64(ms))
					resp.Seconds = &s
				}
			}
		}
	}
	var ts []json.RawMessage
	if _, err := o.Take("transcripts", &ts); err != nil {
		return nil, fmt.Errorf("%s result file: transcripts: %w", f.Name, err)
	}
	var kept []json.RawMessage
	for _, raw := range ts {
		t, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s result file: transcripts: %w", f.Name, err)
		}
		var channel *int
		var ch int
		if raw, ok := t["channel_id"]; ok && json.Unmarshal(raw, &ch) == nil {
			channel = &ch
		}
		prefix := ""
		if len(ts) > 1 && channel != nil {
			prefix = strconv.Itoa(*channel) + ":"
		}
		if len(ts) == 1 {
			resp.Text = t.String("text")
		}
		var ss []json.RawMessage
		if _, err := t.Take("sentences", &ss); err != nil {
			return nil, fmt.Errorf("%s result file: sentences: %w", f.Name, err)
		}
		for _, sr := range ss {
			seg, words, err := Sentence(f.Name, sr, prefix)
			if err != nil {
				return nil, err
			}
			seg.Channel = channel
			seg.Final = true
			resp.Segments = append(resp.Segments, seg)
			resp.Words = append(resp.Words, words...)
		}
		kept = append(kept, mustObject(t))
	}
	if len(kept) > 0 {
		resp.Extra.Set(f.Name, "transcripts", mediawire.JSON(kept))
	}
	mediawire.Keep(&resp.Extra, f.Name, o.Rest())
	return resp, nil
}

// Sentence reads one recognized sentence: {sentence_id, begin_time, end_time (ms), text, speaker_id,
// language, emotion, words[{begin_time, end_time, text, punctuation, ...}], ...}; ID is prefix and the
// sentence id; members it does not read stay in the segment's (or word's) Extra.
func Sentence(name string, raw []byte, prefix string) (neutral.Segment, []neutral.Word, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Segment{}, nil, fmt.Errorf("%s: sentence: %w", name, err)
	}
	var seg neutral.Segment
	if v, ok := o.TakeRaw("sentence_id"); ok {
		seg.ID = prefix + string(bytes.TrimSpace(v))
	}
	var ms int64
	if ok, _ := o.Take("begin_time", &ms); ok {
		seg.Start = dsaudio.Seconds(ms)
	}
	if ok, _ := o.Take("end_time", &ms); ok {
		seg.End = dsaudio.Seconds(ms)
	}
	seg.Text = o.String("text")
	if v, ok := o["speaker_id"]; ok && !jsonNull(v) {
		seg.Speaker = string(bytes.TrimSpace(v))
		delete(o, "speaker_id")
	}
	seg.Language = o.String("language")
	seg.Emotion = o.String("emotion")
	var words []neutral.Word
	if v, ok := o.TakeRaw("words"); ok && !jsonNull(v) {
		if words, err = Words(name, v, seg.ID); err != nil {
			return seg, nil, err
		}
	}
	mediawire.Keep(&seg.Extra, name, o.Rest())
	return seg, words, nil
}

// Words reads a sentence's words: text, begin_time, end_time (ms), speaker_id where set; the rest
// (punctuation, fixed) in each word's Extra.
func Words(name string, raw []byte, segment string) ([]neutral.Word, error) {
	var ws []json.RawMessage
	if err := json.Unmarshal(raw, &ws); err != nil {
		return nil, fmt.Errorf("%s: words: %w", name, err)
	}
	if len(ws) == 0 {
		return nil, nil
	}
	out := make([]neutral.Word, len(ws))
	for i, w := range ws {
		o, err := wirejson.Parse(w)
		if err != nil {
			return nil, fmt.Errorf("%s: words: %w", name, err)
		}
		nw := neutral.Word{Text: o.String("text"), SegmentID: segment}
		var ms int64
		if ok, _ := o.Take("begin_time", &ms); ok {
			nw.Start = dsaudio.Seconds(ms)
		}
		if ok, _ := o.Take("end_time", &ms); ok {
			nw.End = dsaudio.Seconds(ms)
		}
		if v, ok := o["speaker_id"]; ok {
			if !jsonNull(v) {
				nw.Speaker = string(bytes.TrimSpace(v))
			}
			delete(o, "speaker_id")
		}
		mediawire.Keep(&nw.Extra, name, o.Rest())
		out[i] = nw
	}
	return out, nil
}

// ---------------------------------------------------------------- passthrough

// Spec is the patch spec of a task answer: request_id, output, and the usage object (the audio's seconds,
// read as SecondsUsage reads them). The answer names no model.
func (j Job) Spec() *patch.Spec {
	return patch.Cached(j.Name, func() *patch.Spec {
		usage := &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{j.Seconds.Name: patch.Leaf, "input_tokens": patch.Leaf, "output_tokens": patch.Leaf}}
		body := patch.Obj(patch.KindResponse, []string{"request_id", "output", "code", "message"}, map[string]*patch.Shape{"usage": usage})
		return &patch.Spec{
			Body:    body,
			UsageAt: "usage",
			// output, which every DashScope answer carries ({request_id, output, usage}); an error body has none
			Identity: []patch.Ident{patch.Is("output")},
			DecodeUsage: func(raw []byte) (*neutral.Usage, error) {
				o, err := wirejson.Parse(raw)
				if err != nil {
					return nil, err
				}
				u := SecondsUsage(j.Name, j.Seconds, o, raw)
				u.Extra = nil
				return u, nil
			},
		}
	})
}
