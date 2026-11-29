// Package audioasr is the codec of Qwen-Audio-ASR on Model Studio's native multimodal-generation API,
// dashscope.audio_asr (qwen-audio-3.0-asr-flash, qwen-audio-3.1-asr-flash): POST
// api/v1/services/aigc/multimodal-generation/generation (the path of dashscope.multimodal_generation, with
// a recognition body). The answer is whole by default, server-sent events with X-DashScope-SSE: enable
// (the page also documents disable, which is the whole answer).
//
// Read from https://www.alibabacloud.com/help/en/model-studio/qwen-audio-asr-http-api (2026-11-20).
//
// The request is {"model", "input": {"messages": [...]}, "parameters": {...}}:
//
//   - input.messages: context messages (user input_text, assistant text; kept in Extra as they came),
//     then, last, the user message whose content holds one item {"type": "input_audio", "input_audio":
//     {"data": a URL or a base64 data: URL}}: Audio (inline audio written as a lazy base64 data: URL).
//   - parameters.format (required; "supported values include wav, mp3, and opus"): Input's container
//     and codec through the table (wav: a WAV file; mp3; opus: Opus of an unstated container); another
//     word stays in Extra. parameters.sample_rate, a string of Hz ("16000"): Input.SampleRate.
//   - parameters.vocabulary {"word": weight}: Keywords with their weights, in order; vocabulary_id stays
//     in Extra.
//   - parameters.language_hints: Languages (up to 4, a catalog fact).
//   - parameters.speaker_diarization_enabled (3.1, default false): Diarize. keep_dialect and any other
//     member stay in Extra.
//
// The answer, whole or per event: output.text is "the full recognized text accumulated so far"; output
// .sentence the current sentence {sentence_id (from 1), sentence_end, begin_time, end_time (ms; end_time
// only when sentence_end), text, channel_id, speaker_id (3.1 with diarization, else null), words[{text,
// begin_time, end_time, punctuation, fixed, speaker_id}]}; output.sentences (3.1 with diarization) the
// current and previous sentences, each of the same shape. usage {duration (seconds), input_tokens,
// output_tokens, total_tokens} comes "only when sentence_end is true". A whole answer reads as Text,
// Segments (ID the sentence_id, Final its sentence_end, Channel, Speaker) and Words (punctuation and
// fixed in their Extra), Usage (duration as Units audio_in_duration, exact).
//
// The stream (design §1.3, §11), from the prototype of Wave 0.5:
//
//   - Text: each event's output.text is a snapshot. Stable comes from the one documented signal of text,
//     sentence_end ("recognition is complete ... the result can be used as final"): an event whose
//     current sentence (and every sentence of output.sentences) has ended declares its whole text
//     stable. A word's fixed is about its timestamp ("the word's timestamp may be adjusted"), never read
//     as stability.
//   - Segments: each sentence listed is a version of the segment whose ID is its sentence_id; Revision
//     counts the versions read; Final is sentence_end; a sentence read final is not read again.
//   - Usage: a usage event per event carrying usage; the last is the call's.
//   - The end: the page names no terminal event. The stream is complete when its input ends after an
//     event whose sentences had all ended; the end event then states the last text (authoritative) and the
//     last usage. Input that ends otherwise is truncated.
//   - Errors: an event named error ({code, message, request_id}, DashScope's error body) ends the stream.
//
// Writing, the dialect resends the whole text: every text event (delta or snapshot) writes an event of the
// text so far, revisions included, and a segment event writes an event of the text with that version as
// output.sentence (sentence_id its ID, which must be a whole number). Usage is written with the events
// whose sentence has ended. Because a reader takes the stream as complete only after an event whose
// sentences have all ended, the end writes a last event holding the end's text with the last segment
// ended (a segment never written final is the loss segment_not_final); a stream with no segment ends
// with one sentence (sentence_id 1) holding the whole text. The dialect has no language field
// (languages are the loss response_field).
package audioasr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsasr"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.audio_asr"
	Path = "api/v1/services/aigc/multimodal-generation/generation"
)

// AudioASR is the DashScope Qwen-Audio-ASR API (dashscope.audio_asr).
var AudioASR = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

type codec struct{}

// seconds is the usage member counting the audio's seconds, typed integer
// (https://www.alibabacloud.com/help/en/model-studio/qwen-audio-asr-http-api: usage.duration).
var seconds = dsasr.Seconds{Name: "duration", Whole: true}

// DecodeUsage reads a usage object as the response and stream decoders do (dsasr.SecondsUsage; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := dsasr.DecodeSecondsUsage(Name, seconds, raw)
	return u, "", err
}

var (
	_ wire.TranscriptionCodec   = codec{}
	_ wire.TranscriptionStreams = codec{}
	_ wire.Patcher              = codec{}
	_ wire.FieldPaths           = codec{}
)

// Formats is parameters.format's documented values.
var Formats = wire.RegistryAudioFormats([2]string{"wav", "wav"}, [2]string{"mp3", "mp3"}, [2]string{"opus", "opus"})

// Extra keys and private markers, under the dialect.
const (
	markContext  = "context" // the context messages, as they came (a JSON array)
	keyRequestID = "request_id"
	keyOutput    = "output"
)

func (codec) Name() string { return Name }

// RequestIDHeader: the page names none (the request id is in the body).
func (codec) RequestIDHeader() string { return "" }

// FieldPaths: speaker_diarization_enabled, whose default (false) the page states.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{{Path: "diarize", Field: "parameters.speaker_diarization_enabled"}}

// formatValue is the format value of a request's input format; ok false where none fits exactly.
func formatValue(f neutral.AudioFormat) (string, bool) {
	want := neutral.AudioFormat{Container: f.Container, Codec: f.Codec, PCM: f.PCM}
	if want.IsZero() {
		return "", true
	}
	v, fit, _ := wire.PickAudioFormat(want, Formats)
	return v.Value, fit == wire.AudioFitExact
}

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	dsasr.CheckCommon(d, Name, r)
	switch {
	case r.Audio.URL == "" && r.Audio.Data == nil && r.Audio.FileID == "":
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "audio", Message: "the audio is required"})
	case r.Audio.URL == "" && r.Audio.Data == nil:
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: Name + " takes audio by URL or inline, not by file id"})
	}
	v, ok := formatValue(r.Input)
	_, keptFormat := jsonscan.Find(r.Extra.Of(Name)["parameters"], "format")
	switch {
	case !ok:
		d.Add(wire.Unrep("field_unrepresentable", "input", wire.ImpactRemovesSetting, "no format value of %s is the audio's format", Name))
	case v == "" && !keptFormat:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "input",
			Message: "parameters.format, the audio's format, is required"})
	}
	if r.Input.Channels != nil || r.Input.Bitrate != nil {
		d.Add(wire.Unrep("field_unrepresentable", "input", wire.ImpactRemovesSetting, "%s takes the audio's format and sample rate only", Name))
	}
	dsasr.CheckVocabulary(d, r.Keywords)
	if r.Speakers != nil && r.Speakers.Count != nil {
		dsasr.Unrep(d, Name, "speakers.count", wire.ImpactRemovesSetting, "a speaker count")
	}
	for _, ts := range r.Timestamps {
		if ts != "word" && ts != "segment" {
			dsasr.Unrep(d, Name, "timestamps", wire.ImpactRemovesSetting, ts+" timings")
			break
		}
	}
	if r.Deferred {
		dsasr.Unrep(d, Name, "deferred", wire.ImpactChangesRepresentation, "a deferred answer")
	}
	if r.Stream == neutral.FramingRaw || r.Stream == neutral.FramingJSONArray {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " streams server-sent events only", Actions: []wire.Action{wire.Set("set", wire.ImpactChangesRepresentation, "stream", neutral.FramingEvents)}})
	}
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// EncodeRequest renders the request as it is.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Audio.URL == "" && r.Audio.Data == nil {
		return nil, fmt.Errorf("%s: the audio goes by URL or inline", Name)
	}
	v, ok := formatValue(r.Input)
	if !ok {
		return nil, fmt.Errorf("%s: no format value is the audio's format", Name)
	}
	var b dsapi.EnvelopeBuilder
	msgs := []byte{'['}
	if c := mediawire.Mark(r.Extra, Name, markContext); len(c) > 2 {
		msgs = append(append(msgs, c[1:len(c)-1]...), ',')
	}
	msgs = append(msgs, `{"role":"user","content":[{"type":"input_audio","input_audio":{"data":`...)
	msgs = dsaudio.AppendString(msgs, dsaudio.Sentinel)
	msgs = append(msgs, `}}]}]`...)
	b.Input.Set("messages", json.RawMessage(msgs))
	if v != "" {
		b.Parameters.Set("format", v)
	}
	if r.Input.SampleRate != nil {
		b.Parameters.Set("sample_rate", strconv.Itoa(*r.Input.SampleRate))
	}
	if len(r.Keywords) > 0 {
		b.Parameters.Set("vocabulary", json.RawMessage(dsasr.AppendVocabulary(nil, r.Keywords)))
	}
	if len(r.Languages) > 0 {
		b.Parameters.Set("language_hints", r.Languages)
	}
	if r.Diarize != nil {
		b.Parameters.Set("speaker_diarization_enabled", *r.Diarize)
	}
	h := wire.JSONHeader()
	if r.Stream != neutral.FramingNone {
		h.Set(dsapi.SSEHeader, dsapi.Enable)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: h,
		Body: dsaudio.MediaBody(b.Bytes(r.Model, r.Extra, Name), r.Audio)}, nil
}

// DecodeRequest reads a request strictly (a member named twice is an error); members the codec does not
// read stay in Extra.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	if err := dsaudio.CheckPath(Name, w.Path, Path); err != nil {
		return nil, err
	}
	if err := dsaudio.CheckDuplicates(Name, w.Body); err != nil {
		return nil, err
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.TranscriptionRequest{Model: e.Model}
	var msgs []json.RawMessage
	if _, err := e.Input.Take("messages", &msgs); err != nil {
		return nil, fmt.Errorf("%s: messages: %w", Name, err)
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("%s: messages: no message holds the audio", Name)
	}
	if len(msgs) > 1 {
		ctx, _ := json.Marshal(msgs[:len(msgs)-1])
		mediawire.SetMark(&r.Extra, Name, markContext, string(ctx))
	}
	if r.Audio, err = audioOf(msgs[len(msgs)-1]); err != nil {
		return nil, err
	}
	if raw, ok := e.Parameters["format"]; ok {
		s, _ := jsonscan.String(bytes.TrimSpace(raw))
		if f, ok := wire.AudioFormatValueOf(s, Formats); ok {
			r.Input = f
			delete(e.Parameters, "format")
		}
	}
	if raw, ok := e.Parameters["sample_rate"]; ok {
		s, _ := jsonscan.String(bytes.TrimSpace(raw))
		if n, err := strconv.Atoi(s); err == nil && strconv.Itoa(n) == s {
			r.Input.SampleRate = &n
			delete(e.Parameters, "sample_rate")
		}
	}
	if raw, ok := e.Parameters.TakeRaw("vocabulary"); ok && string(raw) != "null" {
		if r.Keywords, err = dsasr.Vocabulary(Name, raw); err != nil {
			return nil, err
		}
	}
	if _, err := e.Parameters.Take("language_hints", &r.Languages); err != nil {
		return nil, fmt.Errorf("%s: language_hints: %w", Name, err)
	}
	var on bool
	if ok, err := e.Parameters.Take("speaker_diarization_enabled", &on); err != nil {
		return nil, fmt.Errorf("%s: speaker_diarization_enabled: %w", Name, err)
	} else if ok {
		r.Diarize = &on
	}
	if w.Headers.Get(dsapi.SSEHeader) == dsapi.Enable {
		r.Stream = neutral.FramingEvents
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

// audioOf reads the last message: a user message of one input_audio item.
func audioOf(raw []byte) (neutral.Media, error) {
	var m struct {
		Role    string `json:"role"`
		Content []struct {
			Type       string `json:"type"`
			InputAudio *struct {
				Data string `json:"data"`
			} `json:"input_audio"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return neutral.Media{}, fmt.Errorf("%s: messages: %w", Name, err)
	}
	if m.Role != "user" || len(m.Content) != 1 || m.Content[0].Type != "input_audio" || m.Content[0].InputAudio == nil {
		return neutral.Media{}, fmt.Errorf("%s: the last message is the user's, with one input_audio item", Name)
	}
	n := 0
	if _, err := jsonscan.Each(raw, 0, func(jsonscan.Member) bool { n++; return true }); err != nil || n != 2 {
		return neutral.Media{}, fmt.Errorf("%s: the audio message has members besides role and content", Name)
	}
	return dataurl.Parse(m.Content[0].InputAudio.Data), nil
}

// Peek reads the model; the stream is the X-DashScope-SSE header.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	p, err := peek.Body(w.Body, false)
	if err != nil {
		return p, err
	}
	if w.Headers.Get(dsapi.SSEHeader) == dsapi.Enable {
		p.Stream, p.Framing = true, neutral.FramingEvents
	}
	return p, nil
}

// ---------------------------------------------------------------- answers

// sentence reads one sentence: the segment (ID, times, text, speaker, Channel from channel_id, Final from
// sentence_end) and its words.
func sentence(raw []byte) (neutral.Segment, []neutral.Word, error) {
	seg, words, err := dsasr.Sentence(Name, raw, "")
	if err != nil {
		return seg, nil, err
	}
	x := seg.Extra.Of(Name)
	if v, ok := x["channel_id"]; ok {
		var n int
		if json.Unmarshal(v, &n) == nil {
			seg.Channel = &n
			delete(x, "channel_id")
		}
	}
	if v, ok := x["sentence_end"]; ok {
		seg.Final = string(bytes.TrimSpace(v)) == "true"
		delete(x, "sentence_end")
	}
	if len(x) == 0 {
		seg.Extra = nil
	}
	return seg, words, nil
}

func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	r, err := dsapi.ParseResponse(Name, w.Body)
	if err != nil {
		return nil, err
	}
	if r.Output == nil {
		if _, ok := r.Top["code"]; ok {
			return nil, c.DecodeError(w)
		}
		return nil, fmt.Errorf("%s response: no output", Name)
	}
	resp := &neutral.TranscriptionResponse{Origin: Name}
	resp.Text = r.Output.String("text")
	var list []json.RawMessage
	if _, err := r.Output.Take("sentences", &list); err != nil {
		return nil, fmt.Errorf("%s response: sentences: %w", Name, err)
	}
	cur, hasCur := r.Output.TakeRaw("sentence")
	if len(list) == 0 && hasCur && string(cur) != "null" {
		list = []json.RawMessage{cur}
	}
	for _, raw := range list {
		seg, words, err := sentence(raw)
		if err != nil {
			return nil, err
		}
		resp.Segments = append(resp.Segments, seg)
		resp.Words = append(resp.Words, words...)
	}
	if len(r.Output) > 0 {
		resp.Extra.Set(Name, keyOutput, mustObject(r.Output))
	}
	if r.Usage != nil {
		resp.Usage = dsasr.SecondsUsage(Name, seconds, r.Usage, r.UsageRaw)
	}
	if r.RequestID != "" {
		resp.Extra.Set(Name, keyRequestID, mediawire.JSON(r.RequestID))
	}
	mediawire.Keep(&resp.Extra, Name, r.Top.Rest())
	return resp, nil
}

func mustObject(o wirejson.Object) json.RawMessage {
	b, err := json.Marshal(map[string]json.RawMessage(o))
	if err != nil {
		panic(err)
	}
	return b
}

// appendSentence writes a segment version as a sentence; ended forces sentence_end. ok false for a
// segment whose ID is not a whole number.
func appendSentence(b []byte, s *neutral.Segment, words []neutral.Word, ended bool) ([]byte, bool) {
	id, err := strconv.Atoi(s.ID)
	if err != nil {
		return b, false
	}
	end := s.Final || ended
	b = strconv.AppendInt(append(b, `{"sentence_id":`...), int64(id), 10)
	b = strconv.AppendBool(append(b, `,"sentence_end":`...), end)
	b = strconv.AppendInt(append(b, `,"begin_time":`...), dsaudio.MillisOf(s.Start), 10)
	if end {
		b = strconv.AppendInt(append(b, `,"end_time":`...), dsaudio.MillisOf(s.End), 10)
	}
	b = dsaudio.AppendString(append(b, `,"text":`...), s.Text)
	if s.Channel != nil {
		b = strconv.AppendInt(append(b, `,"channel_id":`...), int64(*s.Channel), 10)
	}
	if s.Speaker != "" {
		if n, err := strconv.Atoi(s.Speaker); err == nil {
			b = strconv.AppendInt(append(b, `,"speaker_id":`...), int64(n), 10)
		}
	}
	b = append(b, `,"words":[`...)
	k := 0
	for _, w := range words {
		if w.SegmentID != s.ID {
			continue
		}
		if k > 0 {
			b = append(b, ',')
		}
		k++
		var o wirejson.Builder
		o.Set("text", w.Text)
		o.Set("begin_time", dsaudio.MillisOf(w.Start))
		o.Set("end_time", dsaudio.MillisOf(w.End))
		if w.Speaker != "" {
			if n, err := strconv.Atoi(w.Speaker); err == nil {
				o.Set("speaker_id", n)
			}
		}
		o.Merge(w.Extra.Of(Name))
		b = append(b, o.Bytes()...)
	}
	b = append(b, ']')
	if x := s.Extra.Of(Name); len(x) > 0 {
		var o wirejson.Builder
		o.Merge(x)
		if ob := o.Bytes(); len(ob) > 2 {
			b = append(append(b, ','), ob[1:len(ob)-1]...)
		}
	}
	return append(b, '}'), true
}

// EncodeResponse writes a whole answer: output.text, output.sentence (the last segment) and, with several
// segments, output.sentences (all of them); what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	kept := r.Extra.Of(Name)
	var out wirejson.Builder
	out.Set("text", r.Text)
	if n := len(r.Segments); n > 0 {
		var list []byte
		for i := range r.Segments {
			s, ok := appendSentence(nil, &r.Segments[i], r.Words, false)
			if !ok {
				return nil, fmt.Errorf("%s: segment %q: a sentence_id is a whole number", Name, r.Segments[i].ID)
			}
			if i > 0 {
				list = append(list, ',')
			}
			list = append(list, s...)
			if i == n-1 {
				out.Set("sentence", json.RawMessage(s))
			}
		}
		if n > 1 {
			out.Set("sentences", json.RawMessage("["+string(list)+"]"))
		}
	}
	if raw, ok := kept[keyOutput]; ok {
		if o, err := wirejson.Parse(raw); err == nil {
			out.Merge(o)
		}
	}
	var b wirejson.Builder
	b.Set("output", json.RawMessage(out.Bytes()))
	if r.Usage != nil {
		b.Set("usage", json.RawMessage(dsasr.AppendSecondsUsage(nil, Name, seconds, r.Usage)))
	}
	if raw, ok := kept[keyRequestID]; ok {
		b.Set("request_id", raw)
	}
	rest := map[string]json.RawMessage{}
	for k, v := range kept {
		if k != keyRequestID && k != keyOutput {
			rest[k] = v
		}
	}
	b.Merge(rest)
	w := wire.JSONResponse(b.Bytes())
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }
