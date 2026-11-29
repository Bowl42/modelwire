// Package qwenasr is the codec of Qwen3-ASR-Flash on Model Studio's native multimodal-generation API,
// dashscope.qwen_asr: POST api/v1/services/aigc/multimodal-generation/generation (the path of
// dashscope.multimodal_generation, with a recognition body). The answer is whole by default, server-sent
// events with X-DashScope-SSE: enable.
//
// Read from https://www.alibabacloud.com/help/en/model-studio/qwen-asr-api-reference ("DashScope
// synchronous", 2026-11-20).
//
// The request is {"model", "input": {"messages": [...]}, "parameters": {...}}:
//
//   - input.messages: an optional system message first (context: background text, glossaries), then one
//     user message whose content holds one item {"audio": a URL or a base64 data: URL}: Audio (inline audio
//     is written as a lazy base64 data: URL, never copied). The page gives the system message no content
//     shape, so it is kept as it came (Extra) and Prompt has no field.
//   - parameters.asr_options.language, one code: Languages of one; asr_options.enable_itn (default
//     false) and any other asr_options member stay in Extra.
//   - parameters.incremental_output true: each event's text is the next piece (the form the page streams
//     in). A streamed request is written with it; one read with it false keeps that in Extra, and its
//     events are then read as the text so far (snapshots, with no stability before the end: the page
//     documents no other signal).
//
// The answer: output.choices[0].message.content[].text is the transcript (Text); its annotations
// [{"type":"audio_info", "language", "emotion"}] give Languages (the language), the annotations kept in
// Extra as they came (with the emotion); finish_reason is kept in Extra. usage.seconds is the audio's
// length (Units audio_in_duration, exact); input_tokens and output_tokens where present (Reported);
// input_tokens_details and output_tokens_details stay in the usage's Extra. No timings: the model gives
// none.
//
// The stream: the start event names the text channel (TextFromText) and the request's model; each event's
// text is a delta (or a snapshot, above), its annotations a language event where the language changes;
// the event with a finish_reason other than null ("stop", "length") ends the stream with its usage.
// Writing, the stream is append-only (deltas), through the transcript writer policies; segments have no
// form (transcript_segment).
//
// The page names no diarization: Diarize true is unrepresentable, Diarize false (what the model does
// anyway) noted; the audio's file name has no field (media_field_unrepresentable).
package qwenasr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsasr"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/transcript"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "dashscope.qwen_asr"
	Path = "api/v1/services/aigc/multimodal-generation/generation"
)

// QwenASR is the DashScope Qwen3-ASR native API (dashscope.qwen_asr).
var QwenASR = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

type codec struct{}

// seconds is the usage member counting the audio's seconds, typed integer
// (https://www.alibabacloud.com/help/en/model-studio/qwen-asr-api-reference: usage.seconds).
var seconds = dsasr.Seconds{Name: "seconds", Whole: true}

// DecodeUsage reads a usage object as the response and stream decoders do (dsasr.SecondsUsage; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := dsasr.DecodeSecondsUsage(Name, seconds, raw)
	return u, "", err
}

var (
	_ wire.TranscriptionCodec   = codec{}
	_ wire.TranscriptionStreams = codec{}
	_ wire.Patcher              = codec{}
)

// Extra keys and private markers, under the dialect.
const (
	markSystem      = "system"      // the system message, as it came
	keyAnnotations  = "annotations" // the message's annotations, as they came
	keyFinishReason = "finish_reason"
	keyRequestID    = "request_id"
	keyOutput       = "output"
)

func (codec) Name() string { return Name }

// RequestIDHeader: the page names none (the request id is in the body).
func (codec) RequestIDHeader() string { return "" }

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
	if len(r.Languages) > 1 {
		d.Add(wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "languages",
			Message: "asr_options.language takes one language", Actions: []wire.Action{
				wire.Set("keep_first", wire.ImpactChangesGenerationControl, "languages", r.Languages[:1]),
				wire.Remove(wire.ImpactRemovesSetting, "languages")}})
	}
	if len(r.Keywords) > 0 {
		dsasr.Unrep(d, Name, "keywords", wire.ImpactChangesGenerationControl, "hot words")
	}
	dsasr.NoDiarization(d, Name, r)
	if r.Speakers != nil && r.Speakers.Count != nil {
		dsasr.Unrep(d, Name, "speakers.count", wire.ImpactRemovesSetting, "a speaker count")
	}
	if len(r.Timestamps) > 0 {
		dsasr.Unrep(d, Name, "timestamps", wire.ImpactRemovesSetting, "timings (the model gives none)")
	}
	if !r.Input.IsZero() {
		dsasr.Unrep(d, Name, "input", wire.ImpactRemovesSetting, "the audio's format")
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
	var b dsapi.EnvelopeBuilder
	msgs := []byte{'['}
	if s := mediawire.Mark(r.Extra, Name, markSystem); s != "" {
		msgs = append(append(msgs, s...), ',')
	}
	msgs = append(msgs, `{"content":[{"audio":`...)
	msgs = dsaudio.AppendString(msgs, dsaudio.Sentinel)
	msgs = append(msgs, `}],"role":"user"}]`...)
	b.Input.Set("messages", json.RawMessage(msgs))
	kept := r.Extra.Of(Name)
	if r.Stream != neutral.FramingNone {
		if _, set := kept["parameters"]; !set || !hasMember(kept["parameters"], "incremental_output") {
			b.Parameters.Set("incremental_output", true)
		}
	}
	if len(r.Languages) > 0 {
		var o wirejson.Builder
		o.Set("language", r.Languages[0])
		if raw, ok := jsonscan.Find(kept["parameters"], "asr_options"); ok {
			if p, err := wirejson.Parse(raw); err == nil {
				o.Merge(p)
			}
		}
		b.Parameters.Set("asr_options", json.RawMessage(o.Bytes()))
	}
	h := wire.JSONHeader()
	if r.Stream != neutral.FramingNone {
		h.Set(dsapi.SSEHeader, dsapi.Enable)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: h,
		Body: dsaudio.MediaBody(b.Bytes(r.Model, r.Extra, Name), r.Audio)}, nil
}

func hasMember(obj []byte, name string) bool {
	_, ok := jsonscan.Find(obj, name)
	return ok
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
	if len(msgs) == 2 && role(msgs[0]) == "system" {
		mediawire.SetMark(&r.Extra, Name, markSystem, string(msgs[0]))
		msgs = msgs[1:]
	}
	if len(msgs) != 1 || role(msgs[0]) != "user" {
		return nil, fmt.Errorf("%s: messages: one user message (after an optional system message) is the request", Name)
	}
	u, err := wirejson.Parse(msgs[0])
	if err != nil {
		return nil, fmt.Errorf("%s: messages: %w", Name, err)
	}
	var content []map[string]json.RawMessage
	if _, err := u.Take("content", &content); err != nil {
		return nil, fmt.Errorf("%s: content: %w", Name, err)
	}
	delete(u, "role")
	if len(content) != 1 || len(content[0]) != 1 || content[0]["audio"] == nil || len(u) > 0 {
		return nil, fmt.Errorf("%s: the user message holds one item, {\"audio\": ...}", Name)
	}
	var a string
	if err := json.Unmarshal(content[0]["audio"], &a); err != nil {
		return nil, fmt.Errorf("%s: audio: %w", Name, err)
	}
	r.Audio = dataurl.Parse(a)
	if raw, ok := e.Parameters["asr_options"]; ok {
		o, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: asr_options: %w", Name, err)
		}
		if l := o.String("language"); l != "" {
			r.Languages = []string{l}
		}
		if len(o) == 0 {
			delete(e.Parameters, "asr_options")
		} else {
			e.Parameters["asr_options"], _ = json.Marshal(map[string]json.RawMessage(o))
		}
	}
	if w.Headers.Get(dsapi.SSEHeader) == dsapi.Enable {
		r.Stream = neutral.FramingEvents
		if string(e.Parameters["incremental_output"]) == "true" {
			delete(e.Parameters, "incremental_output")
		}
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

func role(raw []byte) string {
	v, _ := jsonscan.Find(raw, "role")
	s, _ := jsonscan.String(bytes.TrimSpace(v))
	return s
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
	if raw, ok := r.Output.TakeRaw("choices"); ok {
		var cs []json.RawMessage
		if err := json.Unmarshal(raw, &cs); err != nil {
			return nil, fmt.Errorf("%s response: choices: %w", Name, err)
		}
		if len(cs) != 1 {
			return nil, fmt.Errorf("%s response: %d choices; the answer has one", Name, len(cs))
		}
		m, err := readChoice(cs[0], &resp.Extra)
		if err != nil {
			return nil, err
		}
		resp.Text, resp.Languages = m.text, m.languages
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

type message struct {
	text      string
	languages []string
}

// readChoice reads a choice {finish_reason, message{annotations, content[{text}], role}}: the text, the
// annotations' language; finish_reason and the annotations go in x.
func readChoice(raw []byte, x *neutral.Extra) (message, error) {
	var m message
	o, err := wirejson.Parse(raw)
	if err != nil {
		return m, fmt.Errorf("%s response: choice: %w", Name, err)
	}
	if v, ok := o.TakeRaw("finish_reason"); ok {
		x.Set(Name, keyFinishReason, v)
	}
	msg, err := wirejson.Parse(o["message"])
	if err != nil {
		return m, fmt.Errorf("%s response: message: %w", Name, err)
	}
	var content []struct {
		Text string `json:"text"`
	}
	if _, err := msg.Take("content", &content); err != nil {
		return m, fmt.Errorf("%s response: content: %w", Name, err)
	}
	var sb strings.Builder
	for _, c := range content {
		sb.WriteString(c.Text)
	}
	m.text = sb.String()
	if v, ok := msg.TakeRaw("annotations"); ok && string(v) != "null" {
		m.languages = annotationLanguages(v)
		x.Set(Name, keyAnnotations, v)
	}
	return m, nil
}

// annotationLanguages reads the language of the audio_info annotations.
func annotationLanguages(raw []byte) []string {
	var as []struct {
		Type     string `json:"type"`
		Language string `json:"language"`
	}
	if json.Unmarshal(raw, &as) != nil {
		return nil
	}
	var out []string
	for _, a := range as {
		if a.Type == "audio_info" && a.Language != "" {
			out = append(out, a.Language)
		}
	}
	return out
}

// annotations is what a message's annotations are written as: the ones kept, where their language is still
// the response's, else an audio_info annotation of its language.
func annotations(x neutral.Extra, languages []string) json.RawMessage {
	if raw, ok := x.Of(Name)[keyAnnotations]; ok && equal(annotationLanguages(raw), languages) {
		return raw
	}
	if len(languages) == 0 {
		return nil
	}
	var b wirejson.Builder
	b.Set("language", languages[0])
	b.Set("type", "audio_info")
	return json.RawMessage("[" + string(b.Bytes()) + "]")
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func mustObject(o wirejson.Object) json.RawMessage {
	b, err := json.Marshal(map[string]json.RawMessage(o))
	if err != nil {
		panic(err)
	}
	return b
}

// EncodeResponse writes a whole answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	kept := r.Extra.Of(Name)
	var b wirejson.Builder
	var msg wirejson.Builder
	if a := annotations(r.Extra, r.Languages); a != nil {
		msg.Set("annotations", a)
	}
	var t wirejson.Builder
	t.Set("text", r.Text)
	msg.Set("content", json.RawMessage("["+string(t.Bytes())+"]"))
	msg.Set("role", "assistant")
	var ch wirejson.Builder
	fr := json.RawMessage(`"stop"`)
	if v, ok := kept[keyFinishReason]; ok {
		fr = v
	}
	ch.Set("finish_reason", fr)
	ch.Set("message", json.RawMessage(msg.Bytes()))
	var out wirejson.Builder
	out.Set("choices", json.RawMessage("["+string(ch.Bytes())+"]"))
	if raw, ok := kept[keyOutput]; ok {
		if o, err := wirejson.Parse(raw); err == nil {
			out.Merge(o)
		}
	}
	b.Set("output", json.RawMessage(out.Bytes()))
	if r.Usage != nil {
		b.Set("usage", json.RawMessage(dsasr.AppendSecondsUsage(nil, Name, seconds, r.Usage)))
	}
	if raw, ok := kept[keyRequestID]; ok {
		b.Set("request_id", raw)
	}
	rest := map[string]json.RawMessage{}
	for k, v := range kept {
		switch k {
		case keyRequestID, keyOutput, keyAnnotations, keyFinishReason:
		default:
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

// ---------------------------------------------------------------- streams

// StreamContentType: server-sent events.
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

// NewEventDecoder reads the stream. ctx.Request (a *neutral.TranscriptionRequest) gives the start event's
// model and whether the events' text is incremental (see the package doc); without it, incremental.
func (codec) NewEventDecoder(r io.Reader, ctx wire.StreamContext) wire.EventDecoder[neutral.TranscriptionEvent] {
	d := &decoder{r: sse.NewFrameReader(r, ctx.Buffers()), incremental: true}
	if req, ok := ctx.Request.(*neutral.TranscriptionRequest); ok && req != nil {
		d.model = req.Model
		if v, ok := jsonscan.Find(req.Extra.Of(Name)["parameters"], "incremental_output"); ok && string(bytes.TrimSpace(v)) != "true" {
			d.incremental = false
		}
	}
	return d
}

type decoder struct {
	r           *sse.Reader
	q           transcript.Queue
	model       string
	incremental bool
	started     bool
	done        bool
	text        string // the last snapshot (not incremental)
	lang        string
	usage       *neutral.Usage
}

func (d *decoder) Next() (neutral.TranscriptionEvent, error) {
	for d.q.Len() == 0 {
		if d.done {
			return neutral.TranscriptionEvent{}, io.EOF
		}
		if err := d.step(); err != nil {
			return neutral.TranscriptionEvent{}, err
		}
	}
	return d.q.Pop(), nil
}

func (d *decoder) Raw() wire.RawEvent { return d.q.Raw() }

// Close gives the reader's buffer up.
func (d *decoder) Close() { d.r.Close() }

func (d *decoder) step() error {
	if !d.started {
		d.started = true
		d.q.Cur = wire.RawEvent{}
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, Model: d.model, TextSource: neutral.TextFromText})
		return nil
	}
	ev, err := d.r.Next()
	if err == io.EOF {
		d.r.Close()
		return wire.Truncated(Name, "the event with a finish_reason")
	}
	if err != nil {
		return err
	}
	d.q.Cur = ev.Raw()
	if ev.Comment {
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptHeartbeat})
		return nil
	}
	if ev.Name == dsapi.ErrorEvent {
		d.done = true
		d.r.Close()
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptError, Error: dsaudio.StreamError(Name, ev.Data)})
		return nil
	}
	c, err := scan(ev.Data, nil)
	if err != nil {
		return err
	}
	if c.failed {
		d.done = true
		d.r.Close()
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptError, Error: dsaudio.StreamError(Name, ev.Data)})
		return nil
	}
	if c.hasText {
		text, err := c.textOf(ev.Data)
		if err != nil {
			return err
		}
		switch {
		case d.incremental && text != "":
			d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptDelta, Text: text})
		case !d.incremental && (text != d.text || c.finished):
			d.text = text
			e := neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: text}
			if c.finished {
				e.Stable = len(text)
			}
			d.q.Emit(e)
		}
	}
	if c.annotations != nil {
		if ls := annotationLanguages(c.annotations); len(ls) > 0 && ls[0] != d.lang {
			d.lang = ls[0]
			d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptLanguage, Languages: ls})
		}
	}
	if c.usage != nil {
		raw := append([]byte(nil), c.usage...) // the usage outlives the event, whose bytes the reader reuses
		o, err := wirejson.Parse(raw)
		if err != nil {
			return fmt.Errorf("%s: usage: %w", Name, err)
		}
		d.usage = dsasr.SecondsUsage(Name, seconds, o, raw)
	}
	if c.finished {
		d.done = true
		d.r.Close()
		e := neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Usage: d.usage}
		if !d.incremental {
			e.Response = &neutral.TranscriptionResponse{Model: d.model, Text: d.text, Usage: d.usage, Origin: Name}
			if d.lang != "" {
				e.Response.Languages = []string{d.lang}
			}
		}
		d.q.Emit(e)
	}
	return nil
}

// chunk is what one scan of an event (or a body) tells.
type chunk struct {
	finished    bool
	failed      bool
	hasText     bool
	texts       [4]wire.Span // the content items' text strings, with quotes
	ntexts      int
	more        []wire.Span // those past the first four
	annotations []byte
	usage       []byte
}

// textOf joins the event's content texts.
func (c *chunk) textOf(d []byte) (string, error) {
	if c.ntexts == 1 && c.more == nil {
		s, ok := jsonscan.String(d[c.texts[0].Start:c.texts[0].End])
		if !ok {
			return "", fmt.Errorf("%s: content text is not a string", Name)
		}
		return s, nil
	}
	var sb strings.Builder
	for _, sp := range append(c.texts[:c.ntexts:c.ntexts], c.more...) {
		s, ok := jsonscan.String(d[sp.Start:sp.End])
		if !ok {
			return "", fmt.Errorf("%s: content text is not a string", Name)
		}
		sb.WriteString(s)
	}
	return sb.String(), nil
}

// scan reads an event's members in one pass; with sc, it also spans the texts in sc.
func scan(d []byte, sc *wire.Scan) (chunk, error) {
	var c chunk
	var top, out, cs, ch, msg, items, item jsonscan.Cursor
	top.Reset(d, jsonscan.SkipSpace(d, 0))
	for {
		k, at, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.Is(k, "output"):
			c.finished = false // of an output named twice the last holds, as a decoder reads it
			if d[at] != '{' {
				top.Skip()
				break
			}
			out.Reset(d, at)
			for {
				ok2, os, ok := out.Next()
				if !ok {
					break
				}
				if !jsonscan.Is(ok2, "choices") || d[os] != '[' {
					out.Skip()
					continue
				}
				cs.Reset(d, os)
				for {
					_, cst, ok := cs.Next()
					if !ok {
						break
					}
					if d[cst] != '{' {
						cs.Skip()
						continue
					}
					ch.Reset(d, cst)
					done := false // of a finish_reason named twice, the last
					for {
						ck, vs, ok := ch.Next()
						if !ok {
							break
						}
						switch {
						case jsonscan.Is(ck, "finish_reason"):
							v := d[vs:ch.Skip()]
							done = len(v) > 2 && v[0] == '"' && string(v) != `"null"`
						case jsonscan.Is(ck, "message") && d[vs] == '{':
							msg.Reset(d, vs)
							for {
								mk, ms, ok := msg.Next()
								if !ok {
									break
								}
								switch {
								case jsonscan.Is(mk, "annotations"):
									c.annotations = d[ms:msg.Skip()]
								case jsonscan.Is(mk, "content") && d[ms] == '[':
									items.Reset(d, ms)
									for {
										_, is, ok := items.Next()
										if !ok {
											break
										}
										if d[is] != '{' {
											items.Skip()
											continue
										}
										item.Reset(d, is)
										for {
											ik, ts, ok := item.Next()
											if !ok {
												break
											}
											end := item.Skip()
											if jsonscan.Is(ik, "text") && d[ts] == '"' {
												c.hasText = true
												if c.ntexts < len(c.texts) {
													c.texts[c.ntexts] = wire.Span{Start: ts, End: end}
													c.ntexts++
												} else {
													c.more = append(c.more, wire.Span{Start: ts, End: end})
												}
												if sc != nil {
													if patch.Text(sc, d, ts, end, false) {
														sc.Content = true
													}
												}
											}
										}
										if err := item.Err(); err != nil {
											return c, err
										}
										items.Past(item.End())
									}
									if err := items.Err(); err != nil {
										return c, err
									}
									msg.Past(items.End())
								default:
									msg.Skip()
								}
							}
							if err := msg.Err(); err != nil {
								return c, err
							}
							ch.Past(msg.End())
						default:
							ch.Skip()
						}
					}
					if err := ch.Err(); err != nil {
						return c, err
					}
					c.finished = c.finished || done
					cs.Past(ch.End())
				}
				if err := cs.Err(); err != nil {
					return c, err
				}
				out.Past(cs.End())
			}
			if err := out.Err(); err != nil {
				return c, err
			}
			top.Past(out.End())
		case jsonscan.Is(k, "usage"):
			c.usage = d[at:top.Skip()] // of one named twice the last, as a decoder reads it
			if jsonscan.IsNull(c.usage) {
				c.usage = nil
			}
		case jsonscan.Is(k, "code"):
			v := d[at:top.Skip()]
			c.failed = len(v) > 2 && v[0] == '"'
		default:
			top.Skip()
		}
	}
	if err := top.Err(); err != nil {
		return c, fmt.Errorf("%s: %w", Name, err)
	}
	return c, nil
}

// NewEventEncoder writes the stream through the transcript writer of opt's policy: deltas as events of the
// next piece of text, the done event as the event with finish_reason "stop", its annotations and usage.
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, _ wire.StreamDescriptor) wire.EventEncoder[neutral.TranscriptionEvent] {
	return transcript.NewWriter(&sink{w: dsaudio.NewWriter(w), opt: opt}, opt)
}

type sink struct {
	w     *dsaudio.Writer
	opt   wire.ResponseOptions
	b     []byte
	langs []string
}

func (s *sink) CheckDelta(string) error { return nil }

func (s *sink) Delta(text, _ string) error {
	b := append(s.b[:0], `{"output":{"choices":[{"finish_reason":"null","message":{"content":[{"text":`...)
	b = dsaudio.AppendString(b, text)
	s.b = append(b, `}],"role":"assistant"}}]}}`...)
	return s.w.Result(s.b)
}

func (s *sink) CheckSegment(seg *neutral.Segment, _ []neutral.Word) error {
	return transcript.Lose(s.opt, "transcript_segment", "segments["+seg.ID+"]", "the dialect's stream carries no segments")
}

func (s *sink) Segment(*neutral.Segment, []neutral.Word) error { return nil }

func (s *sink) Language(langs []string) error {
	s.langs = append(s.langs[:0], langs...)
	return nil
}

func (s *sink) CheckDone(d *transcript.Done) error {
	if u := d.Usage; u != nil {
		for k := range u.Units {
			if k != "audio_in_duration" {
				return transcript.Lose(s.opt, "usage_field", "usage.units."+k, "the usage counts audio seconds and tokens only")
			}
		}
		if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) || u.States(neutral.CountOf(neutral.UsageReasoningTokens)) || len(u.CacheWriteTokens) > 0 || len(u.InputByModality) > 0 || len(u.OutputByModality) > 0 {
			return transcript.Lose(s.opt, "usage_field", "usage", "the usage has no place for cache, reasoning or modality counts")
		}
	}
	if r := d.Response; r != nil && r.Seconds != nil {
		return transcript.Lose(s.opt, "response_field", "seconds", "the stream states no audio length beside the usage")
	}
	return nil
}

func (s *sink) Done(d *transcript.Done) error {
	langs := d.Languages
	if len(langs) == 0 {
		langs = s.langs
	}
	b := append(s.b[:0], `{"output":{"choices":[{"finish_reason":"stop","message":{`...)
	if len(langs) > 0 {
		b = append(b, `"annotations":[{"language":`...)
		b = dsaudio.AppendString(b, langs[0])
		b = append(b, `,"type":"audio_info"}],`...)
	}
	b = append(b, `"content":[],"role":"assistant"}}]}`...)
	if d.Usage != nil {
		b = append(b, `,"usage":`...)
		b = dsasr.AppendSecondsUsage(b, Name, seconds, d.Usage)
	}
	s.b = append(b, '}')
	return s.w.Result(s.b)
}

func (s *sink) Heartbeat() error { return s.w.Comment() }

func (s *sink) Error(e *neutral.Error) error { return s.w.Error(Name, e) }

// ---------------------------------------------------------------- passthrough

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"seconds": patch.Leaf, "input_tokens": patch.Leaf, "output_tokens": patch.Leaf, "total_tokens": patch.Leaf,
	"input_tokens_details": patch.Leaf, "output_tokens_details": patch.Leaf,
}}

var responseShape = patch.Obj(patch.KindResponse, []string{"request_id", "status_code", "code", "message"}, map[string]*patch.Shape{
	"output": patch.Obj("", []string{"choices", "finish_reason", "text"}, nil),
	"usage":  usageShape,
})

func spec() *patch.Spec {
	return patch.Cached(Name, func() *patch.Spec {
		return &patch.Spec{
			Body:    responseShape,
			Event:   func(wire.RawEvent) *patch.Shape { return responseShape },
			UsageAt: "usage",
			// output, which every DashScope answer carries ({request_id, output, usage}); an error body has none
			Identity: []patch.Ident{patch.Is("output")},
			DecodeUsage: func(raw []byte) (*neutral.Usage, error) {
				o, err := wirejson.Parse(raw)
				if err != nil {
					return nil, err
				}
				u := dsasr.SecondsUsage(Name, seconds, o, raw)
				u.Extra = nil
				return u, nil
			},
		}
	})
}

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return spec().PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec().ScanBody(body) }

// ReportsModel: the answers name no model.
func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Name == dsapi.ErrorEvent || ev.Comment {
		return wire.Patched{}, nil
	}
	return spec().PatchEvent(dst, ev, p, add, spans)
}

// ScanEvent tells what an event is, in one scan: its content texts spanned (Text), the event with a
// finish_reason ends the stream with the final usage; an error event fails and ends it.
func (codec) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	switch {
	case ev.Comment:
		sc.Heartbeat = true
		return nil
	case ev.Name == dsapi.ErrorEvent:
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	c, err := scan(ev.Data, sc)
	if err != nil {
		return err
	}
	if c.failed {
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	if c.finished {
		sc.Terminal, sc.Complete = true, true
		if c.usage != nil {
			// not an object, the usage is the event's UsageErr: the event is whole
			var usage *neutral.Usage
			o, err := wirejson.Parse(c.usage)
			if err == nil {
				usage = dsasr.SecondsUsage(Name, seconds, o, c.usage)
				usage.Extra = nil
			}
			sc.TakeUsage(ev.Data, c.usage, usage, err)
			sc.FinalUsage = true
		}
	}
	return nil
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return dsaudio.NewRawReader(r, buf)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return dsaudio.NewRawWriter(w) }
