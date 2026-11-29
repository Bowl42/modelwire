// Package filetranscription is the codec of Model Studio's recorded-speech recognition jobs,
// dashscope.file_transcription (Fun-ASR, Paraformer): POST api/v1/services/audio/asr/transcription with
// X-DashScope-Async: enable submits a task; GET api/v1/tasks/{task_id} polls it (wire.Jobs); the finished
// task's results[].transcription_url links the recognition result file, read with ReadResultFile
// (wire.ResultFiles). The task API's cancel and list requests are dsapi's.
//
// Read from Alibaba Cloud Model Studio's pages (2026-11-20):
//   - https://www.alibabacloud.com/help/en/model-studio/fun-asr-recorded-speech-recognition-restful-api
//     (request, submit and poll answers, result file)
//   - https://help.aliyun.com/zh/model-studio/manage-asynchronous-tasks (cancel, list; dsapi)
//
// The request is {"model", "input": {"file_urls": [url]}, "parameters": {...}}:
//
//   - input.file_urls, one URL ("a single request supports only one URL"): Audio.URL; the audio goes by
//     URL only (http, https, or an oss:// temporary URL).
//   - parameters.language_hints: Languages ("you can set up to 1 value", a catalog fact).
//   - parameters.vocabulary {"word": weight}: Keywords, each with its weight, in the order written.
//   - parameters.diarization_enabled: Diarize (default false); parameters.speaker_count: Speakers.Count.
//   - parameters.vocabulary_id, channel_id (default [0]), special_word_filter and any other member stay
//     in Extra.
//
// The page says a task submitted on a workspace host without a parameters object is accepted and then
// fails: a request is written with parameters, {} where nothing is set, unless it was read from this
// dialect without one (it is then written back as it came).
//
// Timings: the result file always holds sentence and word timings, and the request has no field for
// them, so Timestamps asks nothing the request must carry (word and segment are noted as asked, and not
// sent; any other granularity is unrepresentable).
//
// Answers: the submit and poll answers are task answers (dsasr.Job): Job (task_id, task_status), Result
// (the first results[] item's transcription_url), Usage (usage.duration, seconds, as Units
// audio_in_duration). A subtask that failed (results[].code and message; the page's example shows the
// task SUCCEEDED with its one subtask FAILED) is the job's Error, and the job is failed (Detail keeps
// the task_status). The result file (dsasr.ResultFile, properties.original_duration_in_milliseconds as
// Seconds) is the whole transcript.
package filetranscription

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsasr"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "dashscope.file_transcription"
	Path = "api/v1/services/audio/asr/transcription"
)

// FileTranscription is the DashScope recorded-speech recognition API (dashscope.file_transcription).
var FileTranscription = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

type codec struct{}

// DecodeUsage reads a usage object as the task decoder does (dsasr.SecondsUsage; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := dsasr.DecodeSecondsUsage(Name, job.Seconds, raw)
	return u, "", err
}

var (
	_ wire.TranscriptionCodec                         = codec{}
	_ wire.Jobs                                       = codec{}
	_ wire.Cancels                                    = codec{}
	_ wire.Lists                                      = codec{}
	_ wire.FieldPaths                                 = codec{}
	_ wire.ResultFiles[neutral.TranscriptionResponse] = codec{}
)

var (
	job    = dsasr.Job{Name: Name, Results: true, Seconds: dsasr.Seconds{Name: "duration"}} // the page gives usage.duration no type: a fraction is read
	result = dsasr.ResultFile{Name: Name, Info: "properties", Duration: "original_duration_in_milliseconds"}
)

// noParameters marks a request read without a parameters object.
const noParameters = "no_parameters"

func (codec) Name() string { return Name }

// RequestIDHeader: the page names none (the request id is in the body).
func (codec) RequestIDHeader() string { return "" }

// FieldPaths: diarization_enabled, whose default (false) the page states.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{{Path: "diarize", Field: "parameters.diarization_enabled"}}

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	dsasr.CheckCommon(d, Name, r)
	dsasr.CheckAudioURL(d, Name, &r.Audio)
	dsasr.CheckVocabulary(d, r.Keywords)
	if !r.Input.IsZero() {
		dsasr.Unrep(d, Name, "input", wire.ImpactRemovesSetting, "the audio's format (it reads it from the file)")
	}
	timed := len(r.Timestamps) > 0
	for _, ts := range r.Timestamps {
		if ts != "word" && ts != "segment" {
			dsasr.Unrep(d, Name, "timestamps", wire.ImpactRemovesSetting, ts+" timings (the result gives sentences and words)")
			timed = false
			break
		}
	}
	if timed {
		wire.AsAsked(d, "timestamps", "the result file always holds sentence and word timings")
	}
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " answers with a task, not a stream", Actions: []wire.Action{wire.Remove(wire.ImpactChangesRepresentation, "stream")}})
	}
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// EncodeRequest renders the request as it is, with X-DashScope-Async: enable.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Audio.URL == "" {
		return nil, fmt.Errorf("%s: the audio goes by URL only", Name)
	}
	var b dsapi.EnvelopeBuilder
	b.EmptyParameters = mediawire.Mark(r.Extra, Name, noParameters) == ""
	b.Input.Set("file_urls", []string{r.Audio.URL})
	if len(r.Keywords) > 0 {
		b.Parameters.Set("vocabulary", json.RawMessage(dsasr.AppendVocabulary(nil, r.Keywords)))
	}
	if r.Diarize != nil {
		b.Parameters.Set("diarization_enabled", *r.Diarize)
	}
	if r.Speakers != nil && r.Speakers.Count != nil {
		b.Parameters.Set("speaker_count", *r.Speakers.Count)
	}
	if len(r.Languages) > 0 {
		b.Parameters.Set("language_hints", r.Languages)
	}
	h := wire.JSONHeader()
	h.Set(dsapi.AsyncHeader, dsapi.Enable)
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: h, Body: body.Bytes(b.Bytes(r.Model, r.Extra, Name))}, nil
}

// DecodeRequest reads a request strictly (a member named twice is an error).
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
	r := &neutral.TranscriptionRequest{Model: e.Model, Deferred: true}
	var urls []string
	if _, err := e.Input.Take("file_urls", &urls); err != nil {
		return nil, fmt.Errorf("%s: file_urls: %w", Name, err)
	}
	if len(urls) != 1 {
		return nil, fmt.Errorf("%s: file_urls holds %d URLs; a request takes one", Name, len(urls))
	}
	r.Audio.URL = urls[0]
	if raw, ok := e.Parameters.TakeRaw("vocabulary"); ok && string(raw) != "null" {
		if r.Keywords, err = dsasr.Vocabulary(Name, raw); err != nil {
			return nil, err
		}
	}
	var on bool
	if ok, err := e.Parameters.Take("diarization_enabled", &on); err != nil {
		return nil, fmt.Errorf("%s: diarization_enabled: %w", Name, err)
	} else if ok {
		r.Diarize = &on
	}
	var n int
	if ok, err := e.Parameters.Take("speaker_count", &n); err != nil {
		return nil, fmt.Errorf("%s: speaker_count: %w", Name, err)
	} else if ok {
		r.Speakers = &neutral.SpeakerHints{Count: &n}
	}
	if _, err := e.Parameters.Take("language_hints", &r.Languages); err != nil {
		return nil, fmt.Errorf("%s: language_hints: %w", Name, err)
	}
	if !e.HasParameters {
		mediawire.SetMark(&r.Extra, Name, noParameters, "1")
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

// Peek reads the model; the dialect does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return peek.Body(w.Body, false) }

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

func (codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	return job.Decode(w)
}

// EncodeResponse writes a task answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	b, err := job.Encode(r)
	if err != nil {
		return nil, err
	}
	w := wire.JSONResponse(b)
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }

// ReadResultFile reads the recognition result file a finished task links to (Result's URL).
func (codec) ReadResultFile(r io.Reader, h http.Header, limits wire.BodyLimits) (*neutral.TranscriptionResponse, error) {
	return result.Read(r, h, limits)
}

// ---------------------------------------------------------------- the task API

func (codec) EncodePoll(id string) *wire.Outbound { return dsapi.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return dsapi.DecodePoll(w) }

func (codec) EncodeCancel(id string) *wire.Outbound { return dsapi.EncodeCancel(id) }

func (codec) DecodeCancel(w *wire.Inbound) (string, bool) { return dsapi.DecodeCancel(w) }

func (codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	return dsapi.DecodeCancelled(Name, w)
}

func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	return dsapi.EncodeCancelled(Name, c)
}

func (codec) EncodeList(q *neutral.JobQuery) *wire.Outbound { return dsapi.EncodeList(Name, q) }

func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) { return dsapi.DecodeList(Name, w) }

func (codec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) { return dsapi.DecodeJobs(Name, w) }

func (codec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) { return dsapi.EncodeJobs(Name, p) }

// ---------------------------------------------------------------- passthrough

// The task answers forwarded as they came (wire.BodyPatcher): the usage read in one scan; the answers name
// no model.

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return job.Spec().PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return job.Spec().ScanBody(body) }

func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

var _ wire.BodyPatcher = codec{}
