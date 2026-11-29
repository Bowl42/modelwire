// Package filetrans is the codec of Model Studio's Qwen-ASR file transcription jobs, dashscope.filetrans
// (qwen3-asr-flash-filetrans): POST api/v1/services/audio/asr/transcription with X-DashScope-Async: enable
// submits a task; GET api/v1/tasks/{task_id} polls it (wire.Jobs); the finished task's
// output.result.transcription_url links the recognition result file, read with ReadResultFile
// (wire.ResultFiles). The task API's cancel and list requests are dsapi's.
//
// Read from Alibaba Cloud Model Studio's pages (2026-11-20):
//   - https://www.alibabacloud.com/help/en/model-studio/qwen-asr-api-reference ("DashScope asynchronous
//     invocation": submit, poll, the result file)
//   - https://help.aliyun.com/zh/model-studio/manage-asynchronous-tasks (cancel, list; dsapi)
//
// The request is {"model", "input": {"file_url"}, "parameters": {...}}:
//
//   - input.file_url: Audio.URL (the audio goes by URL only).
//   - parameters.language, one code ("you can specify only one language"): Languages of one.
//   - parameters.enable_words true: Timestamps ["word"] (word timings; false, the default, gives sentence
//     timings: Timestamps ["segment"] or none asks nothing more). enable_words false as written stays in
//     Extra.
//   - parameters.enable_itn (default false), channel_id (default [0]) and any other member (corpus, which
//     appears only in a commented example) stay in Extra.
//
// Answers: the submit and poll answers are task answers (dsasr.Job): Job, Result
// (output.result.transcription_url), Usage (usage.seconds as Units audio_in_duration). The result file
// (dsasr.ResultFile: file_url, audio_info {format, sample_rate}, transcripts[{channel_id, text,
// sentences[{sentence_id, begin_time, end_time, language, emotion, text, words}]}]) is the whole
// transcript; it states no length.
//
// The page names no diarization: Diarize true is unrepresentable, Diarize false (what the model does
// anyway) noted; the audio's file name has no field (media_field_unrepresentable).
package filetrans

import (
	"fmt"
	"io"
	"net/http"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsasr"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "dashscope.filetrans"
	Path = "api/v1/services/audio/asr/transcription"
)

// Filetrans is the DashScope Qwen-ASR file transcription API (dashscope.filetrans).
var Filetrans = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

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
	_ wire.ResultFiles[neutral.TranscriptionResponse] = codec{}
)

var (
	job    = dsasr.Job{Name: Name, Seconds: dsasr.Seconds{Name: "seconds", Whole: true}} // usage.seconds is typed integer (qwen-asr-api-reference)
	result = dsasr.ResultFile{Name: Name, Info: "audio_info"}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the page names none (the request id is in the body).
func (codec) RequestIDHeader() string { return "" }

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	dsasr.CheckCommon(d, Name, r)
	dsasr.CheckAudioURL(d, Name, &r.Audio)
	if len(r.Languages) > 1 {
		d.Add(wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "languages",
			Message: "language takes one language", Actions: []wire.Action{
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
	if !r.Input.IsZero() {
		dsasr.Unrep(d, Name, "input", wire.ImpactRemovesSetting, "the audio's format (it reads it from the file)")
	}
	for _, ts := range r.Timestamps {
		if ts != "word" && ts != "segment" {
			dsasr.Unrep(d, Name, "timestamps", wire.ImpactRemovesSetting, ts+" timings")
			break
		}
	}
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " answers with a task, not a stream", Actions: []wire.Action{wire.Remove(wire.ImpactChangesRepresentation, "stream")}})
	}
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

func words(ts []string) bool {
	for _, t := range ts {
		if t == "word" {
			return true
		}
	}
	return false
}

// EncodeRequest renders the request as it is, with X-DashScope-Async: enable.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Audio.URL == "" {
		return nil, fmt.Errorf("%s: the audio goes by URL only", Name)
	}
	var b dsapi.EnvelopeBuilder
	b.Input.Set("file_url", r.Audio.URL)
	if len(r.Languages) > 0 {
		b.Parameters.Set("language", r.Languages[0])
	}
	if words(r.Timestamps) {
		b.Parameters.Set("enable_words", true)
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
	r.Audio.URL = e.Input.String("file_url")
	if l := e.Parameters.String("language"); l != "" {
		r.Languages = []string{l}
	}
	if string(e.Parameters["enable_words"]) == "true" {
		delete(e.Parameters, "enable_words")
		r.Timestamps = []string{"word"}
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
