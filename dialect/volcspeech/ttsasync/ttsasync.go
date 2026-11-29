// Package ttsasync is the codec of Doubao Speech's asynchronous long-text speech synthesis,
// volcspeech.tts_async (Volcano Engine, openspeech.bytedance.com): POST api/v3/tts/submit submits a task
// ("up to 100,000 characters"), POST api/v3/tts/query {task_id} reads its state, and once done the link
// to the audio and the sentences' timings (wire.Jobs).
//
// # Model and headers
//
// The model is the X-Api-Resource-Id header (seed-tts-2.0, seed-icl-2.0), the neutral Model, required on
// submit and on query. X-Api-Request-Id is kept in Extra and written back (vsapi.SetRequestID). The
// credentials (X-Api-Key, or the former console's X-Api-App-Id and X-Api-Access-Key) are the signer's.
//
// A query needs the resource id as well as the task id, so the job id polled is both:
// "<X-Api-Resource-Id>/<task_id>" (PollID). The answers name the task_id only: a decoded answer's Job.ID
// is that task_id, and the caller polls with PollID(model, Job.ID).
//
// # Request
//
// The body is volcspeech.tts's req_params (package vstts: text or ssml, speaker, audio_params, additions,
// user.uid), with these differences the submit page states: audio_params.format is mp3, pcm or ogg_opus
// (default mp3); timings are audio_params.enable_timestamp ("returns word-level timestamps"), for either
// resource; the audio comes by link only (Deliver url; data has no place); the answer is a task (Deferred,
// no stream). unique_id ("the request's unique id, 20 to 64 characters; when given, the task_id is it")
// and the members the codec does not know stay in Extra.
//
// # Answers
//
// Both answers are {code, message, data}: code 20000000 is a request that succeeded, any other code an
// error (DecodeResponse returns it). data.task_id is Job.ID; data.task_status is the job's state (1
// running, 2 success, 3 failure; Detail keeps it); data.audio_url is the audio's link (Audio.URL; "valid
// for one hour", until data.url_expire_time, which is Job.ExpiresAt; the audio is kept seven days and a
// new query gives a new link); data.sentences [{text, startTime, endTime, words [{word, startTime,
// endTime, confidence}]}] are the Sentences (ID s0, s1, ...; times in seconds) and their Words
// (confidence kept in Extra). data.req_text_length ("the request's characters") and
// data.synthesize_text_length ("the characters synthesized") are kept in Extra: the page does not say
// either is what is billed. A failed task's state carries no error of its own: Job.Error holds the
// answer's message.
//
// Passthrough (wire.BodyPatcher): the answers report no usage and name no model, so a patch changes
// nothing and adds nothing.
//
// Not documented: the HTTP status and body of an error (read as the status headers or a code/message
// object, written as a code/message object with the status of its kind); a state word for a task not
// started (a submitted task reads task_status 1); the audio's format in the answer (the asked format is
// the request's, which the answer does not restate).
//
// Sources (read 2026-11-20): https://docs.volcengine.com/docs/zh/doubao-voice/task-sub-mission.md and
// https://docs.volcengine.com/docs/zh/doubao-voice/result-query.md (the pages "任务提交" and "结果查询"
// of the Doubao Speech library, https://www.volcengine.com/docs/6561), with
// https://www.volcengine.com/docs/6561/2534847 (the former console's headers).
package ttsasync

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vstts"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "volcspeech.tts_async"
	// SubmitPath and QueryPath are relative to https://openspeech.bytedance.com.
	SubmitPath = "api/v3/tts/submit"
	QueryPath  = "api/v3/tts/query"
	// The format's default is not taken from the pages, which disagree (mp3 on this page, pcm on another
	// of the publisher's): an omitted format is unknown.
)

// TTSAsync is the Doubao Speech asynchronous long-text synthesis API (volcspeech.tts_async).
var TTSAsync = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

var (
	_ wire.SpeechCodec = codec{}
	_ wire.Jobs        = codec{}
	_ wire.BodyPatcher = codec{}
	_ wire.FieldPaths  = codec{}
)

// Formats are the audio_params.format values the submit page lists.
var Formats = []wire.AudioFormatValue{
	{Value: "mp3", Format: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}},
	{Value: "pcm", Format: neutral.AudioFormat{Container: "none", Codec: "pcm"}},
	{Value: "ogg_opus", Format: neutral.AudioFormat{Container: "ogg", Codec: "opus"}},
}

var params = vstts.Params{Name: Name, Title: "Doubao Speech long-text synthesis", Formats: Formats,
	DefaultTimestampField: vstts.FieldTimestamp, Deliver: neutral.DeliverURL,
	Takes: []string{"model", "text", "ssml", "voice", "instructions", "language", "speed", "output", "timestamps", "deliver", "deferred", "user", "extra"},
}

// FormatOf is what a format value is (the default where v is empty).
func FormatOf(v string) (neutral.AudioFormat, bool) { return params.FormatOf(v, "") }

// PollID is the job id a task is polled by: the resource id and the task_id.
func PollID(model, taskID string) string { return model + "/" + taskID }

func (codec) Name() string { return Name }

// RequestIDHeader is X-Tt-Logid, the server's log id of the request.
func (codec) RequestIDHeader() string { return vsapi.LogIDHeader }

// FieldPaths: the format, the sample rate and the speech rate, whose defaults the page states.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = params.FieldPaths("")

// CheckRequest states the dialect's rules (vstts.Params.Check), and that the audio comes by link, as a
// task.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	params.Check(r, opt, d)
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " answers with a task, not a stream", Actions: []wire.Action{wire.Remove(wire.ImpactChangesRepresentation, "stream")}})
	}
}

// EncodeRequest renders the submit request as it is.
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	return &wire.Outbound{Method: http.MethodPost, Path: SubmitPath, Headers: vsapi.Header(r.Model, r.Extra, Name),
		Body: body.Bytes(params.Body(r, opt))}, nil
}

func trimPath(p string) string {
	p, _, _ = strings.Cut(strings.Trim(p, "/"), "?")
	return p
}

// DecodeRequest reads a submit request; a member named twice is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	if p := trimPath(w.Path); p != "" && p != SubmitPath {
		return nil, fmt.Errorf("%s request: %s is not the submit path", Name, p)
	}
	r := &neutral.SpeechRequest{Deferred: true}
	if err := params.Decode(w, r); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	return r, nil
}

// Peek reads the model (the resource id header); the dialect does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if _, err := vsapi.Parse(w.Body); err != nil {
		return wire.Peek{}, fmt.Errorf("%s request: %w", Name, err)
	}
	var p wire.Peek
	if w.Headers != nil {
		p.Model = w.Headers.Get(vsapi.ResourceHeader)
	}
	return p, nil
}

// EncodePoll is the query: POST api/v3/tts/query {task_id} with the resource id.
func (codec) EncodePoll(id string) *wire.Outbound {
	h := wire.JSONHeader()
	if resource, task, ok := strings.Cut(id, "/"); ok && resource != "" {
		h.Set(vsapi.ResourceHeader, resource)
		id = task
	}
	b, _ := json.Marshal(map[string]string{"task_id": id})
	return &wire.Outbound{Method: http.MethodPost, Path: QueryPath, Headers: h, Body: body.Bytes(b)}
}

// DecodePoll reads the job id from a query: the resource id header and the body's task_id.
func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	if trimPath(w.Path) != QueryPath || w.Method != http.MethodPost || w.Headers == nil {
		return "", false
	}
	o, err := vsapi.Parse(w.Body)
	if err != nil {
		return "", false
	}
	var task string
	if ok, err := o.Take("task_id", &task); !ok || err != nil || task == "" {
		return "", false
	}
	resource := w.Headers.Get(vsapi.ResourceHeader)
	switch {
	case strings.Contains(resource, "/"):
		return "", false
	case resource == "":
		return task, true // a query naming no resource: the id is the task alone, as EncodePoll takes it
	}
	return PollID(resource, task), true
}

// statuses are the task states.
var statuses = map[string]neutral.JobStatus{"1": neutral.JobRunning, "2": neutral.JobCompleted, "3": neutral.JobFailed}

type wireWord struct {
	Word      string  `json:"word"`
	StartTime float64 `json:"startTime"`
	EndTime   float64 `json:"endTime"`
}

// DecodeResponse reads a submit or query answer; a code other than success is the error.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := vsapi.ParseLax(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	var code int
	if _, err := o.Take("code", &code); err != nil {
		return nil, fmt.Errorf("%s response: code: %w", Name, err)
	}
	var msg string
	if v, ok := o.TakeRaw("message"); ok {
		msg, _ = jsonscan.String(v)
	}
	if code != vsapi.Success {
		e := vsapi.ErrorOf(Name, w.Status, code, msg)
		wire.KeepMembers(e, w.Body, wire.BodyMember, "code", "message")
		return nil, e
	}
	r := &neutral.SpeechResponse{Origin: Name, Job: &neutral.Job{}}
	if msg != "ok" {
		mediawire.SetMark(&r.Extra, Name, "message", msg)
	}
	if raw, ok := o.TakeRaw("data"); ok && !jsonscan.IsNull(raw) {
		if err := readData(raw, r); err != nil {
			return nil, fmt.Errorf("%s response: data.%w", Name, err)
		}
	}
	if r.Job.Status == neutral.JobFailed {
		r.Job.Error = &neutral.Error{Kind: neutral.ErrOther, Message: msg, Origin: Name}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func readData(raw []byte, r *neutral.SpeechResponse) error {
	d, err := vsapi.ParseLax(raw)
	if err != nil {
		return err
	}
	if _, err := d.Take("task_id", &r.Job.ID); err != nil {
		return fmt.Errorf("task_id: %w", err)
	}
	if v, ok := d["task_status"]; ok {
		if s, known := statuses[string(v)]; known {
			r.Job.Status, r.Job.Detail = s, string(v)
			delete(d, "task_status")
		}
	}
	if _, err := d.Take("audio_url", &r.Audio.URL); err != nil {
		return fmt.Errorf("audio_url: %w", err)
	}
	if v, ok := d["url_expire_time"]; ok {
		if n, err := strconv.ParseInt(string(v), 10, 64); err == nil {
			r.Job.ExpiresAt = n
			delete(d, "url_expire_time")
		}
	}
	if raw, ok := d.TakeRaw("sentences"); ok && !jsonscan.IsNull(raw) {
		var ss []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &ss); err != nil {
			return fmt.Errorf("sentences: %w", err)
		}
		for i, s := range ss {
			seg := neutral.Segment{ID: "s" + strconv.Itoa(i)}
			for _, f := range [...]struct {
				name string
				v    any
			}{{"text", &seg.Text}, {"startTime", &seg.Start}, {"endTime", &seg.End}} {
				if v, ok := s[f.name]; ok {
					if err := json.Unmarshal(v, f.v); err != nil {
						return fmt.Errorf("sentences.%s: %w", f.name, err)
					}
					delete(s, f.name)
				}
			}
			if v, ok := s["words"]; ok && !jsonscan.IsNull(v) {
				var ws []json.RawMessage
				if err := json.Unmarshal(v, &ws); err != nil {
					return fmt.Errorf("sentences.words: %w", err)
				}
				for _, wr := range ws {
					var x map[string]json.RawMessage
					var w wireWord
					if err := json.Unmarshal(wr, &x); err != nil {
						return fmt.Errorf("sentences.words: %w", err)
					}
					if err := json.Unmarshal(wr, &w); err != nil {
						return fmt.Errorf("sentences.words: %w", err)
					}
					word := neutral.Word{Text: w.Word, Start: w.StartTime, End: w.EndTime, SegmentID: seg.ID}
					for _, k := range wire.SortedKeys(x) {
						if k != "word" && k != "startTime" && k != "endTime" {
							word.Extra.Set(Name, k, x[k])
						}
					}
					r.Words = append(r.Words, word)
				}
				delete(s, "words")
			}
			for _, k := range wire.SortedKeys(s) {
				seg.Extra.Set(Name, k, s[k])
			}
			r.Sentences = append(r.Sentences, seg)
		}
	}
	if len(d) > 0 {
		var b wirejson.Builder
		b.Merge(d)
		r.Extra.Set(Name, "@data", b.Bytes())
	}
	return nil
}

// wireStatus is a job's task_status: its Detail where it is one, else its state's (pending and running
// 1, completed 2, failed 3).
func wireStatus(j *neutral.Job) string {
	if _, ok := statuses[j.Detail]; ok {
		return j.Detail
	}
	switch j.Status {
	case neutral.JobCompleted:
		return "2"
	case neutral.JobFailed, neutral.JobCancelled, neutral.JobExpired:
		return "3"
	}
	return "1"
}

func marshal(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// appendFloat appends a time in seconds.
func appendFloat(b []byte, f float64) []byte { return strconv.AppendFloat(b, f, 'f', -1, 64) }

// EncodeResponse writes an answer {code, message, data}; what of it the dialect does not carry is
// reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var d wirejson.Builder
	if j := r.Job; j != nil {
		if j.ID != "" {
			d.Set("task_id", j.ID)
		}
		d.Set("task_status", json.RawMessage(wireStatus(j)))
		if j.ExpiresAt != 0 {
			d.Set("url_expire_time", j.ExpiresAt)
		}
	}
	if r.Audio.URL != "" {
		d.Set("audio_url", r.Audio.URL)
	}
	if len(r.Sentences) > 0 {
		b := []byte{'['}
		for i := range r.Sentences {
			s := &r.Sentences[i]
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, `{"startTime":`...)
			b = appendFloat(b, s.Start)
			b = append(append(b, `,"endTime":`...), appendFloat(nil, s.End)...)
			b = append(append(b, `,"text":`...), marshal(s.Text)...)
			b = append(b, `,"words":[`...)
			n := 0
			for _, w := range r.Words {
				if w.SegmentID != s.ID && !(len(r.Sentences) == 1 && w.SegmentID == "") {
					continue
				}
				if n > 0 {
					b = append(b, ',')
				}
				n++
				b = append(append(b, `{"word":`...), marshal(w.Text)...)
				b = append(append(b, `,"startTime":`...), appendFloat(nil, w.Start)...)
				b = append(append(b, `,"endTime":`...), appendFloat(nil, w.End)...)
				kept := w.Extra.Of(Name)
				for _, k := range wire.SortedKeys(kept) {
					b = append(append(append(append(b, ','), marshal(k)...), ':'), kept[k]...)
				}
				b = append(b, '}')
			}
			b = append(b, ']')
			kept := s.Extra.Of(Name)
			for _, k := range wire.SortedKeys(kept) {
				b = append(append(append(append(b, ','), marshal(k)...), ':'), kept[k]...)
			}
			b = append(b, '}')
		}
		d.Set("sentences", json.RawMessage(append(b, ']')))
	}
	if raw, ok := r.Extra.Of(Name)["@data"]; ok {
		if o, err := wirejson.Parse(raw); err == nil {
			d.Merge(o)
		}
	}
	var b wirejson.Builder
	b.Set("code", vsapi.Success)
	msg := mediawire.Mark(r.Extra, Name, "message")
	if r.Job != nil && r.Job.Error != nil {
		msg = r.Job.Error.Message
	} else if msg == "" {
		msg = "ok"
	}
	b.Set("message", msg)
	b.Set("data", json.RawMessage(d.Bytes()))
	b.Merge(mediawire.Wire(r.Extra, Name))
	w := wire.JSONResponse(b.Bytes())
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return vsapi.DecodeError(Name, w) }

// EncodeError writes a code/message object with the status of the error's kind.
func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(vsapi.HTTPStatus(Name, e), vsapi.AppendObject(nil, Name, e))
}

// The answers report no usage and name no model: a patch has nothing to change.

var errNoUsage = errors.New(Name + ": the answer carries no usage to add members to")

func (codec) PatchBody(dst, b []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	return b, nil
}

// answerSpec tells an answer, a submit's or a query's: code 20000000 (success: any other code is the
// error body) and data.
var answerSpec = &patch.Spec{Identity: []patch.Ident{patch.Is("code", strconv.Itoa(vsapi.Success)), patch.Is("data")}}

// ScanBody tells an answer (answerSpec), in one pass over the top-level members that stops once it has
// both; the answers report no usage and name no model.
func (codec) ScanBody(b []byte) (wire.BodyScan, error) { return answerSpec.ScanBody(b) }

func (codec) ReportsModel() bool                 { return false }
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }
