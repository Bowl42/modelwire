// Package t2aasync is the codec of MiniMax's asynchronous long text to speech, minimax.t2a_async: POST
// v1/t2a_async_v2 (relative to https://api.minimax.io, or https://api.minimax.cn) starts a task that
// synthesizes up to 100,000 billable characters (text), or a text file uploaded through MiniMax's files API
// (text_file_id), with the speech-2.8, 2.6, 02 and 01 models; GET v1/query/t2a_async_query_v2?task_id=
// polls it (wire.Jobs).
//
// The request: text is the neutral Text; voice_setting.voice_id a voice by id, voice_setting.speed the
// neutral Speed; audio_setting's format the neutral Output's container and codec through the table of
// mmspeech.Formats (the default mp3), its audio_sample_rate, bitrate and channel the Output's own. The
// rest of voice_setting (vol, pitch, emotion, english_normalization, latex_read), text_file_id,
// pronunciation_dict, language_boost (not BCP-47 tags), voice_modify and any member the codec does not know
// stay in Extra under the dialect's name. The request always runs as a task: DecodeRequest sets Deferred.
// The task's audio comes with sentence-level subtitles, which the request does not choose: Timestamps of
// sentences are noted as what the API does anyway, word timings are not representable. There is no voice
// mix, stream or delivery field.
//
// The answers, both read by DecodeResponse: the task started, {task_id, task_token, file_id,
// usage_characters, base_resp}; a poll, {task_id, status (processing, success, failed, expired), file_id,
// base_resp}. task_id is the Job's ID, status its Status (read without regard to case: the page's example
// writes Processing) with the word as Detail, file_id the neutral Audio's FileID: the file holding the
// result, downloaded with the minimax.files API (NewContent; its download URL is valid for 9 hours).
// usage_characters ("Number of billed characters") is Units["text_in_characters"], from its literal (the
// count is a member of the answer, not an object: Usage.Raw is nil). A base_resp with a code other than 0 is
// the error (the request's, or the poll's).
//
// Passthrough (wire.BodyPatcher): ScanBody reads the usage; patches of kind response apply; usage members
// cannot be added (the answer has no usage object). Nothing in an answer names the model.
//
// Not documented: what the file of file_id holds (the audio alone, or the audio with its subtitles; its
// format); the type of task_id (a string in the start answer's schema, an integer in the poll's and in
// every example: an id given as a number is written back as one); why a failed task failed (the poll
// answer carries no reason). A request id header (the error code page asks for the Trace_id header).
//
// Sources (read 2026-11-20): https://platform.minimax.io/docs/api-reference/speech-t2a-async-create ,
// https://platform.minimax.io/docs/api-reference/speech-t2a-async-query (their OpenAPI document
// https://platform.minimax.io/docs/api-reference/speech/t2a-async/api/openapi.json),
// https://platform.minimax.io/docs/guides/speech-t2a-async ,
// https://platform.minimax.io/docs/api-reference/errorcode .
package t2aasync

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmspeech"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "minimax.t2a_async"
	// Path and QueryPath are relative to https://api.minimax.io (https://api.minimax.cn).
	Path      = "v1/t2a_async_v2"
	QueryPath = "v1/query/t2a_async_query_v2"
)

// T2AAsync is the MiniMax asynchronous text to speech API (minimax.t2a_async).
var T2AAsync = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

var (
	_ wire.SpeechCodec = codec{}
	_ wire.Jobs        = codec{}
	_ wire.BodyPatcher = codec{}
	_ wire.FieldPaths  = codec{}
)

const title = "MiniMax asynchronous text to speech"

var fields = mmspeech.Fields{Origin: Name, SampleRate: "audio_sample_rate"}

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

// FieldPaths are the request fields whose defaults the dialect's definition states: audio_setting's
// format, audio_sample_rate, bitrate and channel, and voice_setting.speed.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "audio_setting.format", Format: true, Value: mmspeech.FormatValue},
	{Path: "output.sample_rate", Field: "audio_setting.audio_sample_rate", Format: true, Value: mmspeech.IntValue},
	{Path: "output.bitrate", Field: "audio_setting.bitrate", Format: true, Value: mmspeech.IntValue},
	{Path: "output.channels", Field: "audio_setting.channel", Format: true, Value: mmspeech.IntValue},
	{Path: "speed", Field: "voice_setting.speed", Value: mmspeech.FloatValue},
}

// takes are the request fields the body carries (or the codec checks itself).
var takes = []string{"model", "text", "voice", "speed", "output", "timestamps", "deferred", "extra"}

// CheckRequest states the dialect's rules: the text (or a text file in Extra's text_file_id) is required;
// a voice is chosen by id; the format is one audio_setting.format describes; what the body has no field
// for is not representable.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Text == "" && r.Extra.Of(Name)["text_file_id"] == nil {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text",
			Message: title + " requires the text, or a text file (text_file_id)"})
	}
	switch v := r.Voice; {
	case v == nil:
	case v.Reference != nil || len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable("voice", false, "%s takes a voice by id only", title))
	default:
		if v.ReferenceText != "" {
			d.Add(wire.VoiceUnrepresentable("voice.reference_text", true, "%s takes a voice by id only, not a recording's transcript", title))
		}
		// the body has no place for a voice's members of any dialect
		wire.ForeignExtra(d, "voice", v.Extra)
	}
	mmspeech.CheckOutput(r.Output, opt.Model, d, title)
	if len(r.Timestamps) > 0 {
		words := false
		for _, t := range r.Timestamps {
			words = words || t != "sentence"
		}
		if words {
			d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting, "%s gives sentence-level subtitles only", title))
		} else {
			wire.AsAsked(d, "timestamps", "the task's audio always comes with sentence-level subtitles")
		}
	}
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactChangesRepresentation, "%s runs as a task: it does not stream", title))
	}
	wire.UnsentFields(d, title, r, takes, "stream")
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	b.Set("model", r.Model)
	if r.Text != "" {
		b.Set("text", r.Text)
	}
	fields.WriteVoice(&b, r)
	format, _, _ := mmspeech.Pick(r.Output, opt.Model)
	fields.WriteAudio(&b, r, format)
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
}

// DecodeRequest reads a request; a member named twice is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	o, err := mmspeech.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.SpeechRequest{Deferred: true}
	for _, f := range []struct {
		name string
		v    *string
	}{{"model", &r.Model}, {"text", &r.Text}} {
		if _, err := o.Take(f.name, f.v); err != nil {
			return nil, fmt.Errorf("%s request: %s: %w", Name, f.name, err)
		}
	}
	if err := fields.ReadVoice(o, r); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	if err := fields.ReadAudio(o, r); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// Peek reads the model; the request does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return peek.Body(w.Body, false) }

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

func (codec) EncodePoll(id string) *wire.Outbound {
	return mmwire.EncodeQuery(QueryPath, "task_id", id)
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	return mmwire.DecodeQuery(w, QueryPath, "task_id")
}

var statuses = map[string]neutral.JobStatus{"processing": neutral.JobRunning, "success": neutral.JobCompleted,
	"failed": neutral.JobFailed, "expired": neutral.JobExpired}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "processing", neutral.JobRunning: "processing",
	neutral.JobCompleted: "success", neutral.JobFailed: "failed", neutral.JobCancelled: "failed", neutral.JobExpired: "expired"}

// id reads task_id or file_id, a string or a number (numeric reports a number).
func id(raw json.RawMessage) (s string, numeric, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false, false
	}
	if raw[0] == '"' {
		s, ok := jsonscan.String(raw)
		return s, false, ok
	}
	if strings.Trim(string(raw), "0123456789") == "" {
		return string(raw), true, true
	}
	return "", false, false
}

// DecodeResponse reads the answer that started a task or a poll's answer; a base_resp reporting an error
// is returned as the error.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := mmspeech.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if e := mmwire.Failed(Name, w.Status, o["base_resp"]); e != nil {
		return nil, e
	}
	r := &neutral.SpeechResponse{Origin: Name, Job: &neutral.Job{}}
	if s, num, ok := id(o["task_id"]); ok {
		r.Job.ID = s
		delete(o, "task_id")
		if num {
			mediawire.SetMark(&r.Extra, Name, "task_id", "number")
		}
	}
	var st string
	if ok, err := o.Take("status", &st); err != nil {
		return nil, fmt.Errorf("%s response: status: %w", Name, err)
	} else if ok {
		r.Job.Status, r.Job.Detail = statuses[strings.ToLower(st)], st
	}
	if s, num, ok := id(o["file_id"]); ok {
		r.Audio.FileID = s
		delete(o, "file_id")
		if !num {
			mediawire.SetMark(&r.Extra, Name, "file_id", "string")
		}
	}
	if v, ok := o["usage_characters"]; ok && string(v) != "null" {
		if r.Usage = charactersUsage(v); len(r.Usage.Unread) == 0 {
			delete(o, "usage_characters") // else kept as it came
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// EncodeResponse writes a start or poll answer (a poll's where the job has a status); what of it the
// dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.SpeechResponse) (*wire.Response, error) {
	if r.Job == nil {
		return nil, errors.New(Name + ": an answer of this dialect is a task's")
	}
	var b wirejson.Builder
	writeID := func(name, v string, number bool) {
		if number && v != "" && strings.Trim(v, "0123456789") == "" {
			b.Set(name, json.RawMessage(v))
		} else {
			b.Set(name, v)
		}
	}
	writeID("task_id", r.Job.ID, mediawire.Mark(r.Extra, Name, "task_id") == "number")
	if r.Job.Status != "" {
		st := r.Job.Detail
		if statuses[strings.ToLower(st)] != r.Job.Status {
			st = wireStatuses[r.Job.Status]
		}
		b.Set("status", st)
	}
	if r.Audio.FileID != "" {
		writeID("file_id", r.Audio.FileID, mediawire.Mark(r.Extra, Name, "file_id") != "string")
	}
	if n, ok := mmwire.Unit(r.Usage, "text_in_characters"); ok {
		b.Set("usage_characters", json.RawMessage(n))
	}
	x := mediawire.Wire(r.Extra, Name)
	if _, ok := x["base_resp"]; !ok {
		b.Set("base_resp", mmwire.BaseOf(Name, nil))
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeBase(Name, e) }

// ---------------------------------------------------------------- passthrough

var spec = &patch.Spec{
	Body: patch.Obj(patch.KindResponse, []string{"task_id", "task_token", "file_id", "usage_characters", "status", "base_resp"}, nil),
	BodyUsage: func(body []byte) (*neutral.Usage, error) {
		v, ok := jsonscan.Find(body, "usage_characters")
		if !ok || jsonscan.IsNull(v) {
			return nil, nil
		}
		return charactersUsage(v), nil
	},
	// task_id and base_resp, which the start and the poll answers both carry (the package doc); an error
	// inside a 200 answer has no task
	Identity: []patch.Ident{patch.Is("task_id"), patch.Is("base_resp")},
}

// charactersUsage is the usage a usage_characters value (not null) bills: Units["text_in_characters"]. It
// is an integer (https://platform.minimax.io/docs/api-reference/speech/t2a-async/api/openapi.json,
// T2AAsyncV2Resp.usage_characters, checked 2026-11-22): a value that is not an integer of 0 or more (a
// fraction too) is left out and named in Unread, the usage holding only that.
func charactersUsage(v []byte) *neutral.Usage {
	n, ok := mmwire.Integer(v)
	if !ok {
		u := &neutral.Usage{}
		u.AddUnread("usage_characters", v, neutral.CountIn(neutral.UsageUnits, "text_in_characters"))
		return u
	}
	return &neutral.Usage{Units: map[string]neutral.Decimal{"text_in_characters": n}}
}

// errNoUsage is the error of usage members added to an answer, which has no usage object.
var errNoUsage = errors.New(Name + ": the answer has no usage object to add members to")

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	return spec.PatchBody(dst, body, p, nil)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }
