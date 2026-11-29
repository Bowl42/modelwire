// Package transcriptions is the codec of fal's Queue API for speech-to-text endpoints,
// fal.queue_transcriptions, under the base URL https://queue.fal.run: POST {endpoint id} submits the
// endpoint's own input (the model is the path, not a body field); GET {job id}/status polls the queue
// status; GET {job id} reads the result once the status is COMPLETED (wire.Results); PUT {job id}/cancel
// cancels (wire.Cancels). A job id is {owner}/{app}/requests/{request_id}, the submit answer's
// response_url under the base (see dialect/fal/internal/queue). Every request is deferred: a submit
// answers with the queued job (TranscriptionResponse.Job), the result with the endpoint's output. The
// queue does not stream an endpoint's output, so the codec has no stream.
//
// # Request
//
// Every fal endpoint has its own input schema; the codec writes the neutral request in the spellings fal's
// speech-to-text schemas use, read from every endpoint of the category the models API listed on
// 2026-11-20 (https://api.fal.ai/v1/models?category=speech-to-text&expand=openapi-3.0, 12 endpoints, and
// fal-ai/whisper, whose metadata names the category but which the category listing leaves out):
//
//	audio            audio_url   (every endpoint; required in every schema)
//	task             task        (transcribe or translate: Whisper, Wizper)
//	language         language, language_code
//	prompt           prompt
//	keywords         keyterms, keywords   (lists of strings)
//	diarize          diarize, diarization
//	speaker count    num_speakers
//
// Where several spellings exist, the catalog model (an offer's parameters, which the fal package reads
// from each endpoint's OpenAPI schema) says which the endpoint takes, the first it names winning; a value
// the decoder read keeps its field unless the model's parameters do not name it; without a model the first
// spelling is written (or the field the value was read from). Where the model states
// parameters and names none of a value's spellings, the endpoint takes no such value: CheckRequest reports
// it (a translation on an endpoint without task: operation_unrepresentable). The audio is a URL, or the
// bytes as a base64 data URL written lazily (fal's CDN page: file inputs are URLs, "some models also accept
// data URIs"; which ones is not documented). Values are written as they
// are: a language is the endpoint's own word for it (ISO 639-1 on Whisper, ISO 639-3 such as eng on
// ElevenLabs Scribe), never translated; "auto" (in any case) is not a language and stays in Extra. With a
// model, a value its parameter's enum or range does not take is the model's issue (value_unsupported).
//
// Not common to the category, so kept in Extra and reported where the neutral request sets them:
// timestamps (Whisper's chunk_level, Kotoba's with_timestamps), the response format (fal answers with the
// endpoint's JSON output; json is noted as what happens anyway), keyword weights, known speakers, the
// input format, temperature, a translation target, user.
//
// # Result
//
// The member the category's output schemas share is text, the transcript (Whisper, Wizper, ElevenLabs
// Scribe v1 and v2, Cohere Transcribe, Kotoba STT; Whisper's page: "text: Transcription of the audio
// file"); that is what the codec reads, into Text. The rest is endpoint-specific and stays in Extra:
// timings (Whisper's and Wizper's chunks with timestamp pairs, ElevenLabs' and Kotoba's words, Cohere's
// timings), languages (Whisper's inferred_languages, Wizper's languages, ElevenLabs' language_code and
// language_probability), Whisper's diarization_segments, Kotoba's audio_duration_secs. fal-ai/speech-to-text
// answers {output, partial} and ElevenLabs forced alignment no text at all: their results have no Text. The
// X-Fal-Billable-Units header counts as the billing_units meter (Usage.Units); the body states no usage, so
// Usage.Raw is nil.
//
// Not documented: field defaults common to the dialect (each endpoint states its own in its schema, which
// the catalog's parameters carry), so the codec has no wire.FieldPaths.
//
// Sources (read 2026-11-20): https://fal.ai/docs/api-reference/inference-api/index.md and the queue
// operation pages under https://fal.ai/docs/api-reference/inference-api/queue/ ,
// https://fal.ai/docs/documentation/model-apis/fal-cdn.md ,
// https://fal.ai/docs/model-api-reference/audio-api/whisper.md ,
// https://fal.ai/docs/examples/audio-speech/convert-speech-to-text.md ,
// https://fal.ai/models/fal-ai/wizper/llms.txt ,
// https://fal.ai/models/fal-ai/elevenlabs/speech-to-text/scribe-v2/llms.txt , and the endpoints' OpenAPI
// documents from https://api.fal.ai/v1/models?category=speech-to-text&expand=openapi-3.0 .
package transcriptions

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/fal/internal/queue"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const Name = "fal.queue_transcriptions"

// Transcriptions is fal's queue for speech-to-text endpoints (fal.queue_transcriptions).
var Transcriptions = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

// codec is the fal.queue_transcriptions codec.
type codec struct{}

var (
	_ wire.TranscriptionCodec = codec{}
	_ wire.Jobs               = codec{}
	_ wire.Results            = codec{}
	_ wire.Cancels            = codec{}
)

const title = "fal speech-to-text endpoints"

func (codec) Name() string { return Name }

// RequestIDHeader: fal names a request's id in x-fal-request-id.
func (codec) RequestIDHeader() string { return "x-fal-request-id" }

// The spellings of each value, commonest first, and the private mark the decoder keeps a value's field
// under.
var (
	audioFields    = []string{"audio_url"}
	taskFields     = []string{"task"}
	languageFields = []string{"language", "language_code"}
	promptFields   = []string{"prompt"}
	keywordFields  = []string{"keyterms", "keywords"}
	diarizeFields  = []string{"diarize", "diarization"}
	speakersFields = []string{"num_speakers"}
)

const (
	markLanguage = "language"
	markKeywords = "keywords"
	markDiarize  = "diarize"
)

// takes are the request fields the body carries (or the codec checks itself).
var takes = []string{"model", "audio", "task", "languages", "prompt", "keywords", "diarize", "speakers", "deferred", "extra"}

func pick(r *neutral.TranscriptionRequest, m *catalog.Model, mark string, fields []string) string {
	return queue.Pick(Name, m, r.Extra, mark, fields...)
}

// CheckRequest states the dialect's rules: the model (the endpoint id) is the path; the audio is a URL or
// bytes; each value goes in one of its spellings the endpoint takes; what fal's speech-to-text schemas
// have no common field for is not representable. Checking, it adds what the catalog says of the model, and
// the values the endpoint's parameters do not take.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	m := opt.Model
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "the model (the endpoint id) is the request path; none given"})
	}
	untaken := func(path string, impact wire.Impact, what string) {
		d.Add(wire.Unrep("field_unrepresentable", path, impact, "%s takes no %s", m.ID, what))
	}
	a := &r.Audio
	switch {
	case a.FileID != "" && a.URL == "" && a.Data == nil:
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: title + " take the audio as a URL or a data URL, not a file id"})
	case a.URL == "" && a.Data == nil:
		if _, ok := r.Extra.Of(Name)["audio_url"]; !ok {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "audio",
				Message: title + " require the audio (audio_url)"})
		}
	case pick(r, m, "", audioFields) == "":
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: m.ID + " takes no audio_url"})
	default:
		wire.UnsentMediaAt(d, func() string { return "audio" }, "a fal audio URL", a, "data", "url", "mime_type")
	}
	if r.Task != "" && pick(r, m, "", taskFields) == "" {
		if r.Task == neutral.TaskTranslate {
			d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "task",
				Message: m.ID + " has no task field: it transcribes; it does not translate"})
		} else {
			wire.AsAsked(d, "task", m.ID+" transcribes")
		}
	}
	switch {
	case len(r.Languages) > 1:
		keep := wire.Set("keep_first", wire.ImpactChangesGenerationControl, "languages", r.Languages[:1])
		d.Add(wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "languages",
			Message: title + " take one language", Actions: []wire.Action{keep, wire.Remove(wire.ImpactChangesGenerationControl, "languages")}})
	case len(r.Languages) == 1 && pick(r, m, markLanguage, languageFields) == "":
		untaken("languages", wire.ImpactChangesGenerationControl, "language (language or language_code)")
	}
	if r.Prompt != "" && pick(r, m, "", promptFields) == "" {
		untaken("prompt", wire.ImpactChangesGenerationControl, "prompt")
	}
	if len(r.Keywords) > 0 {
		if pick(r, m, markKeywords, keywordFields) == "" {
			untaken("keywords", wire.ImpactChangesGenerationControl, "keywords (keyterms or keywords)")
		} else {
			for i := range r.Keywords {
				if r.Keywords[i].Weight != nil {
					d.Add(wire.Unrep("field_unrepresentable", "keywords["+strconv.Itoa(i)+"].weight", wire.ImpactChangesGenerationControl,
						"%s take keywords without weights", title))
				}
			}
		}
	}
	if r.Diarize != nil && pick(r, m, markDiarize, diarizeFields) == "" {
		untaken("diarize", wire.ImpactRemovesSetting, "diarization setting (diarize or diarization)")
	}
	if s := r.Speakers; s != nil {
		if s.Count != nil && pick(r, m, "", speakersFields) == "" {
			untaken("speakers.count", wire.ImpactRemovesSetting, "speaker count (num_speakers)")
		}
		if len(s.Known) > 0 {
			d.Add(wire.Unrep("field_unrepresentable", "speakers.known", wire.ImpactRemovesInput, "%s have no common field for known speakers", title))
		}
	}
	switch r.Format {
	case "":
	case "json":
		wire.AsAsked(d, "format", "fal answers with the endpoint's JSON output")
	default:
		d.Add(wire.Unrep("field_unrepresentable", "format", wire.ImpactChangesRepresentation, "fal answers with the endpoint's JSON output only"))
	}
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactChangesRepresentation,
			"fal's queue answers with the endpoint's whole output; it does not stream"))
	}
	wire.UnsentFields(d, title, r, takes, "format", "stream")
	if d.Checking() {
		if m != nil {
			checkValues(r, m, d)
		}
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// checkValues reports the values the model's parameters do not take, in the fields they go in.
func checkValues(r *neutral.TranscriptionRequest, m *catalog.Model, d *wire.Diagnosis) {
	if r.Task != "" {
		queue.CheckValue(d, m, "task", "task", string(r.Task), wire.ImpactChangesGenerationControl)
	}
	if len(r.Languages) == 1 {
		if f := pick(r, m, markLanguage, languageFields); f != "" {
			queue.CheckValue(d, m, "languages", f, r.Languages[0], wire.ImpactChangesGenerationControl)
		}
	}
	if s := r.Speakers; s != nil && s.Count != nil {
		queue.CheckValue(d, m, "speakers.count", "num_speakers", strconv.Itoa(*s.Count), wire.ImpactRemovesSetting)
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold): the audio first (its
// bytes as a data URL whose base64 is written while the body is sent), each value in the field Pick
// chooses, then the endpoint's own fields kept in Extra.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the model (the endpoint id) is the request path; none given", Name)
	}
	m := opt.Model
	var b wirejson.Builder
	audioField := ""
	if a := r.Audio; a.URL != "" || a.Data != nil {
		if f := pick(r, m, "", audioFields); f != "" {
			audioField = f
			if a.URL == "" {
				b.Set(f, queue.DataURLPrefix(a))
			} else {
				b.Set(f, a.URL)
			}
		}
	}
	set := func(mark string, fields []string, v any) {
		if f := pick(r, m, mark, fields); f != "" {
			b.Set(f, v)
		}
	}
	if r.Task != "" {
		set("", taskFields, string(r.Task))
	}
	if len(r.Languages) > 0 {
		set(markLanguage, languageFields, r.Languages[0])
	}
	if r.Prompt != "" {
		set("", promptFields, r.Prompt)
	}
	if len(r.Keywords) > 0 {
		ks := make([]string, len(r.Keywords))
		for i, k := range r.Keywords {
			ks[i] = k.Text
		}
		set(markKeywords, keywordFields, ks)
	}
	if r.Diarize != nil {
		set(markDiarize, diarizeFields, *r.Diarize)
	}
	if s := r.Speakers; s != nil && s.Count != nil {
		set("", speakersFields, *s.Count)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	out := queue.Submit(r.Model, nil)
	out.Body = queue.Lazy(b.Bytes(), audioField, r.Audio)
	return out, nil
}

// DecodeRequest reads a submit: the endpoint id from the path, each value from the first of its spellings
// the body holds with a value of its type (the field kept for Pick); the rest, other spellings included,
// stays in Extra. The audio of a data URL aliases nothing (it is decoded from base64). A member named
// twice is an error. Every queue request answers with a job: Deferred.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	if !queue.IsSubmit(w) {
		return nil, fmt.Errorf("%s: not a submit request: %s %s", Name, w.Method, w.Path)
	}
	o, err := queue.ParseStrict(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.TranscriptionRequest{Model: queue.ModelOf(w.Path), Deferred: true}
	if u, ok := queue.TakeString(o, "audio_url"); ok {
		r.Audio = dataurl.Parse(u)
	}
	if s, ok := jsonscan.String(o["task"]); ok && (s == string(neutral.TaskTranscribe) || s == string(neutral.TaskTranslate)) {
		delete(o, "task")
		r.Task = neutral.TranscriptionTask(s)
	}
	for _, f := range languageFields {
		if s, ok := jsonscan.String(o[f]); ok && strings.EqualFold(s, "auto") {
			continue // "auto" is not a language: it stays in Extra
		}
		if s, ok := queue.TakeString(o, f); ok {
			r.Languages = []string{s}
			queue.Remember(&r.Extra, Name, markLanguage, f)
			break
		}
	}
	r.Prompt, _ = queue.TakeString(o, "prompt")
	for _, f := range keywordFields {
		if l, ok := queue.TakeStrings(o, f); ok {
			r.Keywords = make([]neutral.Keyword, len(l))
			for i, s := range l {
				r.Keywords[i].Text = s
			}
			queue.Remember(&r.Extra, Name, markKeywords, f)
			break
		}
	}
	for _, f := range diarizeFields {
		if v, ok := queue.TakeBool(o, f); ok {
			r.Diarize = &v
			queue.Remember(&r.Extra, Name, markDiarize, f)
			break
		}
	}
	if n, ok := queue.TakeInt(o, "num_speakers"); ok && n == int64(int(n)) {
		c := int(n)
		r.Speakers = &neutral.SpeakerHints{Count: &c}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// Peek reads the model from the path; a queue request does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if !queue.IsSubmit(w) {
		return wire.Peek{}, fmt.Errorf("%s: not a submit request: %s", Name, w.Path)
	}
	return wire.Peek{Model: queue.ModelOf(w.Path)}, nil
}

func (codec) EncodePoll(id string) *wire.Outbound         { return queue.Poll(id) }
func (codec) DecodePoll(w *wire.Inbound) (string, bool)   { return queue.DecodePoll(w) }
func (codec) EncodeResult(id string) *wire.Outbound       { return queue.Result(id) }
func (codec) DecodeResult(w *wire.Inbound) (string, bool) { return queue.DecodeResult(w) }
func (codec) EncodeCancel(id string) *wire.Outbound       { return queue.Cancel(id) }
func (codec) DecodeCancel(w *wire.Inbound) (string, bool) { return queue.DecodeCancel(w) }
func (codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	return queue.DecodeCancelled(Name, w)
}
func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	return queue.EncodeCancelled(Name, c), nil
}

// DecodeResponse reads a queue status (the submit answer and each poll: Job) or a result (the endpoint's
// output: its text; the rest in Extra).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	u := queue.Usage(w)
	r := &neutral.TranscriptionResponse{Origin: Name, Usage: u}
	queue.StatusCode(w, &r.Extra, Name)
	if queue.IsStatus(o) {
		j := queue.ReadStatus(Name, o, &r.Extra)
		r.Job = &j
		mediawire.Keep(&r.Extra, Name, o.Rest())
		return r, nil
	}
	mediawire.SetMark(&r.Extra, Name, "result", "true")
	if s, ok := jsonscan.String(o["text"]); ok {
		delete(o, "text")
		r.Text = s
	} else {
		mediawire.SetMark(&r.Extra, Name, "text", "none")
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// EncodeResponse writes a queue status where the answer is a job without a transcript, else a result;
// what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(c.Name(), r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(r *neutral.TranscriptionResponse) (*wire.Response, error) {
	var b wirejson.Builder
	own := r.Origin == Name
	result := r.Text != "" || (own && mediawire.Mark(r.Extra, Name, "result") == "true") || r.Job == nil
	if !result {
		queue.WriteStatus(Name, &b, r.Job, r.Origin, r.Extra)
	} else if r.Text != "" || !own || mediawire.Mark(r.Extra, Name, "text") != "none" {
		b.Set("text", r.Text)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	w := queue.Respond(b.Bytes(), r.Extra, Name)
	queue.WriteUsage(w, r.Usage)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return queue.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return queue.EncodeError(Name, e) }

// ReadMeta reads fal's retry hint (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.Retryable = ratelimit.FalNeedsRetry(h)
	return m
}
