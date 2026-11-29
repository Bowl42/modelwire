// Package speechtotext is the codec of MiniMax's speech to text, minimax.speech_to_text: POST
// v1/speech_to_text (relative to https://api.minimax.io, or https://api.minimax.cn) transcribes an uploaded
// audio file (multipart/form-data) with asr-1.0, answered whole or, with stream, as server-sent events.
//
// The request: model; file, the neutral Audio (its bytes alias the body; the file name is kept by its base
// name only); the language header, a BCP-47 hint of the primary language, the neutral Languages (one; none
// enables mixed-language recognition); response_format json, verbose_json, srt or vtt; timestamp_level;
// stream. response_format and timestamp_level are the neutral Format, Timestamps and Diarize together:
// json is Format json; verbose_json is Format json with timings (Timestamps ["segment"], or ["word"] with
// timestamp_level word, which gives characters for Chinese and words for English: Timestamps word or
// character ask for it, character read back as word and noted; its segments are those words, so segment
// timings beside them are not given, and reported) and speaker labels (Diarize), as the page says it "enable[s] speaker diarization and
// forced alignment"; srt and vtt are those Formats, with the same timings and labels in the subtitles;
// a timestamp_level other than word (empty, sentence) stays in Extra. Encoding, Format json (or none) with
// Timestamps or Diarize is verbose_json. Fields the codec does not know stay in Extra under the dialect's
// name (written back as form fields, in name order).
//
// A whole answer: json and verbose_json are {text, duration, n_speakers, segments [{id, start, end,
// speaker, text}], trace_id}: text the authoritative Text, duration ("The duration of the input audio, in
// seconds. Billing is based on this duration.") both the exact Seconds and Units["audio_in_duration"] from
// its literal (Usage.Raw is nil: the count is not an object); segments the neutral Segments (ID the id in
// decimal, final; with timestamp_level word each is a word or a Chinese character, as the API gives it);
// n_speakers and trace_id stay in Extra. srt and vtt answer with the subtitle document itself (text/plain,
// text/vtt): it is the Text as written, the answer's representation kept in Extra.
//
// A stream: data lines {index, delta, finish, duration}: each non-empty delta a delta event (the text
// channel is the transcript: the start event names TextFromText, with the model of the request it answers
// where given); the event with finish true ends the stream, its duration (seconds) the end event's
// Units["audio_in_duration"] (the stream states no whole text, so the end event's Response is nil). The
// input ending before it is truncated. Encoding goes through the transcript writer policies
// (internal/transcript): deltas numbered from 0, the finish event with the duration; the stream has no
// segments, languages, model or error event (each a loss, refused unless allowed).
//
// Errors are the newer endpoints' OpenAI-style object ({type: "error", error: {type, message (the MiniMax
// code in parentheses at its end), http_code}, request_id}) with the real HTTP status (mmwire).
//
// Passthrough (wire.Patcher): a delta's text is spanned (Facts.Text); the finish event is terminal and
// carries the usage (no usage object: usage members cannot be added). Nothing in an answer names the
// model.
//
// Not documented: an error inside a stream; a request id header (the error object's request_id is kept
// in the error's Extra).
//
// Sources (read 2026-11-20): https://platform.minimax.io/docs/api-reference/speech-to-text (its OpenAPI
// document, api-reference/speech/speech-to-text/api/openapi.json), https://platform.minimax.io/docs/guides/speech-to-text ,
// https://platform.minimax.io/docs/api-reference/errorcode .
package speechtotext

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmspeech"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/transcript"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "minimax.speech_to_text"
	// Path is relative to https://api.minimax.io (https://api.minimax.cn).
	Path = "v1/speech_to_text"
	// LanguageHeader is the request header that hints the spoken language.
	LanguageHeader = "Language"
)

// SpeechToText is the MiniMax speech to text API (minimax.speech_to_text).
var SpeechToText = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

type codec struct{}

var (
	_ wire.TranscriptionCodec   = codec{}
	_ wire.TranscriptionStreams = codec{}
	_ wire.Patcher              = codec{}
	_ wire.FieldPaths           = codec{}
)

const title = "MiniMax speech to text"

// options are the form rules: no field repeats.
var options = form.Options{}

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

// FieldPaths are the request fields whose defaults the dialect's definition states: response_format (the
// neutral Format: json) and stream.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{{Path: "format", Field: "response_format", Value: formatValue}}

// formatValue is a response_format value as the neutral Format: json, srt and vtt as they are;
// verbose_json is more than a format (timings and speakers), so not one neutral value.
func formatValue(v any, _ *catalog.Model) (any, bool) {
	switch s, _ := v.(string); s {
	case "json", "srt", "vtt":
		return s, true
	}
	return nil, false
}

// takes are the request fields the upload carries (or the codec checks itself).
var takes = []string{"model", "audio", "languages", "format", "timestamps", "diarize", "task", "stream", "extra"}

// CheckRequest states the dialect's rules: the audio's bytes are required (uploaded); one language hint;
// the formats json, srt and vtt; segment or word timings; a stream answers in json only, without timings
// or speakers; what the upload has no field for is not representable.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	switch {
	case len(r.Audio.Data) > 0:
		// the upload carries the bytes, their type and the file name: the rest has no place
		wire.UnsentMediaAt(d, audioPath, title+" audio", &r.Audio, "data", "mime_type", "filename")
	case r.Audio.URL != "" || r.Audio.FileID != "":
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: title + " takes the audio as an uploaded file only"})
	default:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "audio",
			Message: title + " requires the audio's bytes"})
	}
	if r.Task == neutral.TaskTranslate {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "task",
			Message: title + " transcribes; it does not translate"})
	}
	if len(r.Languages) > 1 {
		a := wire.Set("keep_first", wire.ImpactChangesGenerationControl, "languages", r.Languages[:1])
		d.Add(wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "languages",
			Message: title + " takes one language hint", Actions: []wire.Action{a, wire.Remove(wire.ImpactChangesGenerationControl, "languages")}})
	}
	switch r.Format {
	case "", "json", "srt", "vtt":
	default:
		d.Add(wire.Unrep("value_unrepresentable", "format", wire.ImpactChangesRepresentation, "%s answers in json, srt or vtt", title))
	}
	for _, t := range r.Timestamps {
		if t != "segment" && t != "word" && t != "character" {
			d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting, "%s gives segment, word or character timings only", title))
			break
		}
	}
	checkLevels(r.Timestamps, d)
	timed := len(r.Timestamps) > 0 || r.Format == "srt" || r.Format == "vtt" || r.Diarize != nil && *r.Diarize
	if r.Diarize != nil && !*r.Diarize && timed {
		d.Add(wire.Unrep("field_unrepresentable", "diarize", wire.ImpactRemovesSetting,
			"%s labels speakers whenever it gives timings or subtitles: diarization cannot be turned off", title))
	}
	switch r.Stream {
	case neutral.FramingNone:
	case neutral.FramingEvents:
		if timed {
			d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "stream",
				Message: title + " streams the json format only: timings, speakers and subtitles cannot be streamed",
				Actions: []wire.Action{wire.Remove(wire.ImpactChangesRepresentation, "stream")}})
		}
	default:
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactChangesRepresentation, "%s streams server-sent events only", title))
	}
	wire.UnsentFields(d, title, r, takes)
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// checkLevels reports the timings timestamp_level cannot give together: with timestamp_level word the
// segments are words (characters for Chinese), so segment timings beside word or character timings are
// not given; word and character timings are the one level (read back as word), so a character entry, and
// any but the first of the two, is noted.
func checkLevels(ts []string, d *wire.Diagnosis) {
	fine := -1
	for i, t := range ts {
		if t == "word" || t == "character" {
			fine = i
			break
		}
	}
	if fine < 0 {
		return
	}
	for i, t := range ts {
		switch {
		case t == "segment":
			p := "timestamps[" + strconv.Itoa(i) + "]"
			d.Add(wire.Unrep("field_unrepresentable", p, wire.ImpactRemovesSetting,
				"%s gives segments or, with timestamp_level word, words in their place: segment timings do not come with %s timings", title, ts[fine]))
		case t == "character" || t == "word" && i != fine:
			d.Note("timestamp_level_word", "timestamps["+strconv.Itoa(i)+"]",
				"timestamp_level word gives characters for Chinese and words for English: %s timings are asked as word", t)
		}
	}
}

// responseFormat is the response_format a request is sent with ("" for none).
func responseFormat(r *neutral.TranscriptionRequest) string {
	switch {
	case r.Format == "srt" || r.Format == "vtt":
		return r.Format
	case len(r.Timestamps) > 0 || r.Diarize != nil && *r.Diarize:
		return "verbose_json"
	}
	return r.Format
}

// EncodeRequest renders the upload: model, file, response_format, timestamp_level, stream, then the Extra
// fields; the language as its header.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var f form.Form
	f.Add("model", r.Model)
	ct := r.Audio.MIMEType
	f.AddFile("file", mediawire.FileName(r.Audio, "audio"), ct, r.Audio.Data)
	x := mediawire.Wire(r.Extra, Name)
	if v := responseFormat(r); v != "" {
		f.Add("response_format", v)
	}
	if _, kept := x["timestamp_level"]; !kept && (slices.Contains(r.Timestamps, "word") || slices.Contains(r.Timestamps, "character")) {
		f.Add("timestamp_level", "word")
	}
	if r.Stream == neutral.FramingEvents {
		f.Add("stream", "true")
	}
	for _, k := range mediawire.SortedKeys(x) {
		f.Add(k, mediawire.FormValue(x[k]))
	}
	b, contentType, err := f.Encode()
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	h := http.Header{wire.HeaderContentType: {contentType}}
	if len(r.Languages) > 0 {
		h.Set(LanguageHeader, r.Languages[0])
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: h, Body: b}, nil
}

// DecodeRequest reads the upload: the audio's bytes alias w.Body, text fields are copied; a field given
// twice is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	parts, err := form.Scan(nil, w.Headers.Get(wire.HeaderContentType), w.Body, options)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.TranscriptionRequest{}
	file := false
	format, level := "", ""
	for i := range parts {
		p := &parts[i]
		if p.Is("file") {
			if !p.File() {
				return nil, fmt.Errorf("%s request: file is not a file", Name)
			}
			r.Audio = neutral.Media{MIMEType: string(p.ContentType), Data: p.Value, Filename: p.BaseName()}
			file = true
			continue
		}
		if p.File() {
			return nil, fmt.Errorf("%s request: unexpected file field %q", Name, p.Name)
		}
		v, err := p.Text()
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", Name, err)
		}
		switch name := string(p.Name); name {
		case "model":
			r.Model = v
		case "response_format":
			format = v
		case "timestamp_level":
			level = v
		case "stream":
			switch v {
			case "true":
				r.Stream = neutral.FramingEvents
			case "false":
				r.Extra.Set(Name, name, mediawire.FormJSON(v))
			default:
				return nil, fmt.Errorf("%s request: stream is not true or false: %.64q", Name, v)
			}
		default:
			r.Extra.Set(Name, name, mediawire.FormJSON(v))
		}
	}
	if !file {
		return nil, errors.New(Name + " request: no file")
	}
	diarized := true
	switch format {
	case "json", "srt", "vtt":
		r.Format = format
		diarized = format != "json"
	case "verbose_json":
		r.Format = "json"
	case "":
		diarized = false
	default:
		r.Extra.Set(Name, "response_format", mediawire.JSON(format))
		diarized = false
	}
	if diarized {
		yes := true
		r.Diarize = &yes
		if format == "verbose_json" {
			r.Timestamps = []string{"segment"}
		}
	}
	switch {
	case level == "word" && (format == "verbose_json" || format == "srt" || format == "vtt"):
		r.Timestamps = []string{"word"}
	case level != "" || formHas(parts, "timestamp_level"):
		r.Extra.Set(Name, "timestamp_level", mediawire.JSON(level))
	}
	if l := w.Headers.Get(LanguageHeader); l != "" {
		r.Languages = []string{l}
	}
	return r, nil
}

func formHas(parts []form.Part, name string) bool {
	for i := range parts {
		if parts[i].Is(name) {
			return true
		}
	}
	return false
}

// Peek reads the model and the stream flag in one scan of the form; the model shares memory with w.Body.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var buf [8]form.Part
	parts, err := form.Scan(buf[:0], w.Headers.Get(wire.HeaderContentType), w.Body, options)
	if err != nil {
		return wire.Peek{}, fmt.Errorf("%s: %w", Name, err)
	}
	var p wire.Peek
	for i := range parts {
		x := &parts[i]
		switch {
		case x.Is("model"):
			if !utf8.Valid(x.Value) {
				return p, fmt.Errorf("%s: model: %w", Name, form.ErrText)
			}
			if len(x.Value) > 0 {
				p.Model = unsafe.String(&x.Value[0], len(x.Value))
			}
		case x.Is("stream"):
			switch string(x.Value) {
			case "true":
				p.Stream = true
			case "false":
			default:
				return p, fmt.Errorf("%s: stream is not true or false: %.64q", Name, x.Value)
			}
		}
	}
	return p, nil
}

// ---------------------------------------------------------------- whole answers

// subtitleTypes are the Content-Types of the subtitle answers, by format.
var subtitleTypes = map[string]string{"srt": "text/plain", "vtt": "text/vtt"}

// DecodeResponse reads a whole answer: json or verbose_json, or (by its Content-Type) an srt or vtt
// document.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	switch wire.MediaType(w.Headers) {
	case "text/plain", "text/vtt":
		r := &neutral.TranscriptionResponse{Text: string(w.Body), Origin: Name}
		f := "srt"
		if wire.MediaType(w.Headers) == "text/vtt" {
			f = "vtt"
		}
		mediawire.SetMark(&r.Extra, Name, "format", f)
		return r, nil
	}
	o, err := mmspeech.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if e := mmwire.Failed(Name, w.Status, o["base_resp"]); e != nil {
		return nil, e
	}
	r := &neutral.TranscriptionResponse{Origin: Name}
	if _, err := o.Take("text", &r.Text); err != nil {
		return nil, fmt.Errorf("%s response: text: %w", Name, err)
	}
	if v, ok := o["duration"]; ok && string(v) != "null" {
		// a duration written as none is left out, kept as it came, and named in the usage's Unread
		r.Usage = usageOf(v)
		if d, ok := r.Usage.Units["audio_in_duration"]; ok {
			r.Seconds = &d
			delete(o, "duration")
		}
	}
	if raw, ok := o.TakeRaw("segments"); ok && string(raw) != "null" {
		var segs []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &segs); err != nil {
			return nil, fmt.Errorf("%s response: segments: %w", Name, err)
		}
		r.Segments = make([]neutral.Segment, len(segs))
		for i, m := range segs {
			s, err := segmentOf(wirejson.Object(m))
			if err != nil {
				return nil, fmt.Errorf("%s response: segments[%d]: %w", Name, i, err)
			}
			r.Segments[i] = s
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// segmentOf reads a segment {id, start, end, speaker, text}: final; members the codec does not know kept in
// its Extra.
func segmentOf(o wirejson.Object) (neutral.Segment, error) {
	s := neutral.Segment{Final: true}
	var id int
	if ok, err := o.Take("id", &id); err != nil {
		return s, fmt.Errorf("id: %w", err)
	} else if ok {
		s.ID = strconv.Itoa(id)
	}
	for _, f := range []struct {
		name string
		v    *float64
	}{{"start", &s.Start}, {"end", &s.End}} {
		if _, err := o.Take(f.name, f.v); err != nil {
			return s, fmt.Errorf("%s: %w", f.name, err)
		}
	}
	for _, f := range []struct {
		name string
		v    *string
	}{{"speaker", &s.Speaker}, {"text", &s.Text}} {
		if _, err := o.Take(f.name, f.v); err != nil {
			return s, fmt.Errorf("%s: %w", f.name, err)
		}
	}
	mediawire.Keep(&s.Extra, Name, o.Rest())
	return s, nil
}

// EncodeResponse writes a whole answer (a subtitle document where the answer was read as one); what of
// it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.TranscriptionResponse) (*wire.Response, error) {
	if ct, ok := subtitleTypes[mediawire.Mark(r.Extra, Name, "format")]; ok {
		return &wire.Response{Status: 200, Headers: http.Header{wire.HeaderContentType: {ct}}, Body: []byte(r.Text)}, nil
	}
	var b wirejson.Builder
	b.Set("text", r.Text)
	// duration is the billed audio_in_duration: unread, it is the value as it came in this dialect's
	// answer (none in another's), never one made from Seconds
	billed := neutral.CountIn(neutral.UsageUnits, "audio_in_duration")
	if r.Usage != nil && r.Usage.Unstated(billed) {
		if v, ok := r.Usage.UnreadValue(billed); ok && r.Origin == Name {
			b.Set("duration", v)
		}
	} else if d, ok := mmwire.Unit(r.Usage, "audio_in_duration"); r.Seconds != nil && r.Seconds.Sign() >= 0 {
		b.Set("duration", json.RawMessage(*r.Seconds))
	} else if ok {
		b.Set("duration", json.RawMessage(d))
	}
	x := mediawire.Wire(r.Extra, Name)
	if n, ok := x["n_speakers"]; ok {
		b.Set("n_speakers", n)
	}
	if r.Segments != nil {
		segs := make([]json.RawMessage, len(r.Segments))
		for i := range r.Segments {
			s := &r.Segments[i]
			var sb wirejson.Builder
			if id, err := strconv.Atoi(s.ID); err == nil {
				sb.Set("id", id)
			}
			sb.Set("start", s.Start)
			sb.Set("end", s.End)
			if s.Speaker != "" {
				sb.Set("speaker", s.Speaker)
			}
			sb.Set("text", s.Text)
			sb.Merge(mediawire.Wire(s.Extra, Name))
			segs[i] = sb.Bytes()
		}
		b.Set("segments", segs)
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeTyped(Name, e) }

// ---------------------------------------------------------------- streams

func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

// event is what one scan of a stream event tells.
type event struct {
	delta    []byte    // the delta's text, as written (escapes and all)
	deltaAt  wire.Span // its span in the data
	finish   bool
	duration []byte // the duration's literal; nil where absent
}

func scanEvent(d []byte) (event, error) {
	var e event
	_, err := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		v := d[m.Start:m.End]
		switch {
		case m.Is("delta"):
			if sp := wire.StringSpan(d, m.Start, m.End); sp.End > 0 {
				e.delta, e.deltaAt = d[sp.Start:sp.End], sp
			}
		case m.Is("finish"):
			e.finish = string(v) == "true"
		case m.Is("duration"):
			e.duration = v // of one named twice the last, as a decoder reads it
			if jsonscan.IsNull(v) {
				e.duration = nil
			}
		}
		return true
	})
	if err != nil {
		return event{}, fmt.Errorf("%s: an event that is not a JSON object: %w", Name, err)
	}
	return e, nil
}

// usageOf is a duration literal as the usage it bills; nil for none. A duration that is not a number of
// 0 or more is left out and named in the usage's Unread ("duration"), the usage holding only that.
func usageOf(lit []byte) *neutral.Usage {
	if lit == nil {
		return nil
	}
	d, err := neutral.ParseDecimal(string(lit))
	if err != nil || d.Sign() < 0 {
		u := &neutral.Usage{}
		u.AddUnread("duration", lit, neutral.CountIn(neutral.UsageUnits, "audio_in_duration"))
		return u
	}
	return &neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": d}}
}

// NewEventDecoder reads the stream; ctx.Request (a *neutral.TranscriptionRequest) gives the start event's
// model.
func (codec) NewEventDecoder(r io.Reader, ctx wire.StreamContext) wire.EventDecoder[neutral.TranscriptionEvent] {
	d := &decoder{r: sse.NewFrameReader(r, ctx.Buffers())}
	if req, ok := ctx.Request.(*neutral.TranscriptionRequest); ok && req != nil {
		d.model = req.Model
	}
	return d
}

type decoder struct {
	r       *sse.Reader
	model   string
	started bool
	ended   bool
	q       [3]neutral.TranscriptionEvent
	qraw    [3]wire.RawEvent
	head, n int
	cur     wire.RawEvent // the wire event being read, given to the first event it produces
	raw     wire.RawEvent
}

func (d *decoder) push(e neutral.TranscriptionEvent) {
	d.q[d.n], d.qraw[d.n] = e, d.cur
	d.cur = wire.RawEvent{}
	d.n++
}

func (d *decoder) Next() (neutral.TranscriptionEvent, error) {
	for d.head == d.n {
		d.head, d.n = 0, 0
		if d.ended {
			d.raw = wire.RawEvent{}
			return neutral.TranscriptionEvent{}, io.EOF
		}
		if err := d.step(); err != nil {
			return neutral.TranscriptionEvent{}, err
		}
	}
	e := d.q[d.head]
	d.raw = d.qraw[d.head]
	d.q[d.head], d.qraw[d.head] = neutral.TranscriptionEvent{}, wire.RawEvent{}
	d.head++
	return e, nil
}

func (d *decoder) step() error {
	ev, err := d.r.Next()
	if err == io.EOF {
		return wire.Truncated(Name, "the event with finish true")
	}
	if err != nil {
		return err
	}
	if !d.started {
		d.started = true
		d.push(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, Model: d.model, TextSource: neutral.TextFromText})
	}
	d.cur = ev.Raw()
	if ev.Comment {
		d.push(neutral.TranscriptionEvent{Type: neutral.TranscriptHeartbeat})
		return nil
	}
	e, err := scanEvent(ev.Data)
	if err != nil {
		return err
	}
	if len(e.delta) > 0 {
		text, ok := jsonscan.String(ev.Data[e.deltaAt.Start-1 : e.deltaAt.End+1])
		if !ok {
			return fmt.Errorf("%s: delta is not a JSON string", Name)
		}
		d.push(neutral.TranscriptionEvent{Type: neutral.TranscriptDelta, Text: text})
	}
	if e.finish {
		d.ended = true
		d.push(neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Usage: usageOf(e.duration)})
		return nil
	}
	if len(e.delta) == 0 {
		d.push(neutral.TranscriptionEvent{Type: neutral.TranscriptHeartbeat}) // an event without text
	}
	return nil
}

func (d *decoder) Raw() wire.RawEvent { return d.raw }

// Close gives up the decoder's buffers.
func (d *decoder) Close() { d.r.Close() }

// NewEventEncoder writes the stream through the transcript writer of opt's policy.
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, _ wire.StreamDescriptor) wire.EventEncoder[neutral.TranscriptionEvent] {
	return transcript.NewWriter(&sink{w: w, opt: opt}, opt)
}

// sink writes the dialect's data lines.
type sink struct {
	w     io.Writer
	opt   wire.ResponseOptions
	index int
	b     []byte
	// segmentIDs: a delta's segment was reported lost (once a stream)
	segmentIDs bool
}

func (s *sink) write(b []byte) error {
	b = append(b, "}\n\n"...)
	s.b = b
	s.index++
	_, err := s.w.Write(b)
	return err
}

func (s *sink) head() []byte {
	b := append(s.b[:0], `data: {"index":`...)
	return strconv.AppendInt(b, int64(s.index), 10)
}

func (s *sink) CheckDelta(segment string) error {
	if segment != "" && !s.segmentIDs {
		if err := transcript.Lose(s.opt, "delta_segment", "segment_id", "the dialect's deltas do not name their segment"); err != nil {
			return err
		}
		s.segmentIDs = true
	}
	return nil
}

func (s *sink) Delta(text, _ string) error {
	b := transcript.AppendString(append(s.head(), `,"delta":`...), text)
	return s.write(append(b, `,"finish":false`...))
}

func (s *sink) CheckSegment(seg *neutral.Segment, _ []neutral.Word) error {
	return transcript.Lose(s.opt, "transcript_segment", "segments["+seg.ID+"]", "the dialect's stream carries no segments")
}

func (s *sink) Segment(*neutral.Segment, []neutral.Word) error { return nil }

func (s *sink) Language(langs []string) error {
	if len(langs) == 0 {
		return nil
	}
	return transcript.Lose(s.opt, "languages", "languages", "the dialect's stream names no language")
}

func (s *sink) CheckDone(d *transcript.Done) error {
	if len(d.Languages) > 0 {
		if err := transcript.Lose(s.opt, "languages", "languages", "the dialect's stream names no language"); err != nil {
			return err
		}
	}
	if u := d.Usage; u != nil {
		if u.Reported != 0 || // a scalar count the usage states (neutral.Usage.States)
			len(u.CacheWriteTokens) > 0 || len(u.InputByModality) > 0 || len(u.OutputByModality) > 0 || u.Cost != nil {
			if err := transcript.Lose(s.opt, "usage_field", "usage", "the finishing event states the audio's duration only"); err != nil {
				return err
			}
		}
		for _, k := range slices.Sorted(maps.Keys(u.Units)) {
			if k != "audio_in_duration" {
				if err := transcript.Lose(s.opt, "usage_field", "usage.units."+k, "the finishing event states the audio's duration only"); err != nil {
					return err
				}
			}
		}
	}
	if r := d.Response; r != nil && r.Seconds != nil && (d.Usage == nil || d.Usage.Units["audio_in_duration"].Cmp(*r.Seconds) != 0) {
		if d.Usage != nil && d.Usage.Units["audio_in_duration"] != "" {
			if err := transcript.Lose(s.opt, "response_field", "seconds", "the finishing event states one duration, the billed one"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *sink) Done(d *transcript.Done) error {
	b := append(s.head(), `,"delta":"","finish":true`...)
	dur, _ := mmwire.Unit(d.Usage, "audio_in_duration")
	// an unread duration is not made from Seconds: left out (the stream writes no value as it came)
	if dur == "" && (d.Usage == nil || !d.Usage.Unstated(neutral.CountIn(neutral.UsageUnits, "audio_in_duration"))) &&
		d.Response != nil && d.Response.Seconds != nil && d.Response.Seconds.Sign() >= 0 {
		dur = *d.Response.Seconds
	}
	if dur != "" {
		b = append(append(b, `,"duration":`...), dur...)
	}
	return s.write(b)
}

func (s *sink) Heartbeat() error {
	_, err := io.WriteString(s.w, ":\n\n")
	return err
}

func (s *sink) Error(*neutral.Error) error {
	return transcript.Lose(s.opt, "stream_error", "error", "the dialect documents no error event in a stream")
}

// ---------------------------------------------------------------- passthrough

var spec = func() *patch.Spec {
	seg := patch.Obj("", []string{"id", "start", "end", "speaker", "text"}, nil)
	// one shape for every event, made once: a shape's summary is made on its first walk
	event := patch.Obj(patch.KindResponse, []string{"index", "delta", "finish", "duration"}, nil)
	return &patch.Spec{
		Body:  patch.Obj(patch.KindResponse, []string{"text", "duration", "n_speakers", "trace_id"}, map[string]*patch.Shape{"segments": patch.List(seg)}),
		Event: func(wire.RawEvent) *patch.Shape { return event },
		BodyUsage: func(body []byte) (*neutral.Usage, error) {
			v, ok := jsonscan.Find(body, "duration")
			if !ok || jsonscan.IsNull(v) {
				return nil, nil
			}
			return usageOf(v), nil
		},
		// text and duration, which a json and a verbose_json answer carry (the package doc)
		Identity: []patch.Ident{patch.Is("text"), patch.Is("duration")},
	}
}()

// errNoUsage is the error of usage members added to an answer, which has no usage object.
var errNoUsage = errors.New(Name + ": the answer has no usage object to add members to")

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	if b := strings.TrimSpace(string(body[:min(len(body), 16)])); !strings.HasPrefix(b, "{") {
		return body, nil // a subtitle document
	}
	return spec.PatchBody(dst, body, p, nil)
}

// ScanBody reads a json or verbose_json answer's duration; a subtitle document (srt, which begins with
// its first cue's number, or vtt, which begins with WEBVTT) is taken as it is, any other body that is not
// a JSON object refused.
func (codec) ScanBody(body []byte) (wire.BodyScan, error) {
	b := strings.TrimPrefix(strings.TrimSpace(string(body[:min(len(body), 16)])), "\uFEFF")
	switch {
	case strings.HasPrefix(b, "{"):
		return spec.ScanBody(body)
	case strings.HasPrefix(b, "WEBVTT") || b != "" && b[0] >= '0' && b[0] <= '9':
		return wire.BodyScan{}, nil // a subtitle document
	}
	return wire.BodyScan{}, fmt.Errorf("%w: neither a JSON object nor an srt or vtt document", wire.ErrNotDialectBody)
}

func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	if len(add) > 0 {
		return wire.Patched{}, errNoUsage
	}
	return spec.PatchEvent(dst, ev, p, nil, spans)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, nil)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

// ScanEvent: a delta is content with its text spanned; the finishing event ends the stream with the usage
// (its duration).
func (codec) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	if ev.Comment {
		sc.Heartbeat = true
		return nil
	}
	e, err := scanEvent(ev.Data)
	if err != nil {
		return err
	}
	if len(e.delta) > 0 {
		sc.Content = true
		sc.AddText(e.deltaAt.Start, e.deltaAt.End, false)
	}
	if e.finish {
		sc.Terminal = true
		if u := usageOf(e.duration); u != nil {
			sc.TakeUsage(ev.Data, nil, u, nil)
			sc.FinalUsage = true
		}
	}
	if !sc.Content && !sc.Terminal {
		sc.Heartbeat = true
	}
	return nil
}

func audioPath() string { return "audio" }
