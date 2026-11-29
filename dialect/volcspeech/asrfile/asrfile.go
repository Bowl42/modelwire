// Package asrfile is the codec of Doubao Speech's recorded-file recognition, volcspeech.asr_file
// (Volcano Engine, openspeech.bytedance.com): POST submit submits a task, POST query (with an empty JSON
// object) reads its state and result (wire.Jobs), both relative to the recognition API's base,
// https://openspeech.bytedance.com/api/v3/auc/bigmodel. The off-peak edition (闲时版, resource id
// volc.bigasr.auc_idle) takes the same requests under another base,
// https://openspeech.bytedance.com/api/v3/auc/bigmodel/idle (https://www.volcengine.com/docs/6561/2608618,
// task submission, and https://www.volcengine.com/docs/6561/2608619, result query, read 2026-11-20): a
// catalog fact, the endpoint the id is served at (ids[].endpoints), so the codec's paths are the same for
// both and the caller's base URL chooses.
//
// The model is the X-Api-Resource-Id header (volc.bigasr.auc for recognition model 1.0, volc.seedasr.auc
// for 2.0), the neutral Model, required. The task's id is the client's: X-Api-Request-Id ("the task id for
// submitting and querying, a random UUID recommended") names the task on submit and on every query. A
// request carries it in its Extra (vsapi.SetRequestID, SetRequestID), required; the encoder never makes
// one up (encoding is deterministic). X-Api-Sequence is written as -1 on submit, "a fixed value". The
// credentials (X-Api-Key, or X-Api-App-Key and X-Api-Access-Key) are the signer's.
//
// A query needs the resource id as much as the task id, so the neutral job id is both:
// "<X-Api-Resource-Id>/<X-Api-Request-Id>" (JobID gives it for a request; resource ids hold no slash).
// Neither answer names the task: the submit answer has an empty body, the query answer only the result.
// Job.ID in a decoded answer is therefore empty; the caller polls with the id its request made.
//
// The body is package vsasr's (audio by URL only; audio.format required), plus callback and callback_data
// (kept in Extra).
//
// Answers say their state in X-Api-Status-Code (and X-Api-Message): on submit 20000000 is a task accepted
// (Job pending, Detail 20000000, empty body); on query 20000000 is done (Job completed, the result in the
// body: vsasr), 20000001 processing (running), 20000002 queued (pending); any other code is a failed task
// (Job failed, Error with the code and message: 20000003 silent audio, 45000001 invalid parameters or a
// repeated request, 45000002 empty audio, 45000131 too much audio submitted in half an hour, 45000132
// audio over the size limit (512 MB), 45000151 bad audio format, 550xxxx internal errors, 55000031 server
// busy). Detail is the status code as it came; a message other than OK is kept in Extra ("@message").
// Encoding writes the status from Detail where it is a code, else from Status (pending 20000002, running
// 20000001, completed 20000000, failed the error's code).
//
// Passthrough (wire.BodyPatcher): the answers report no usage and name no model, so a patch changes
// nothing and adds nothing.
//
// Not documented: the HTTP status and body of an error answer (the status headers are read, and a
// code/message body where one comes; an error is written as the status headers over an empty body);
// whether audio_info.duration (milliseconds) is what is billed (it is the answer's Seconds, not usage);
// what the callback delivers. The page's result example names audio_info twice; the last is read.
//
// Source (read 2026-11-20): https://www.volcengine.com/docs/6561/1354868 (its markdown
// https://docs.volcengine.com/docs/zh/doubao-voice/large-model-recording-file-recognition-standard-version-api.md
// and the page's Go demo, auc_go.zip, for the query loop).
package asrfile

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsasr"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "volcspeech.asr_file"
	// SubmitPath and QueryPath are relative to the recognition API's base,
	// https://openspeech.bytedance.com/api/v3/auc/bigmodel (the off-peak edition's:
	// https://openspeech.bytedance.com/api/v3/auc/bigmodel/idle).
	SubmitPath = "submit"
	QueryPath  = "query"
)

// FileRecognition is the Doubao Speech recorded-file recognition API (volcspeech.asr_file).
var FileRecognition = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

type codec struct{}

var (
	_ wire.TranscriptionCodec = codec{}
	_ wire.Jobs               = codec{}
	_ wire.BodyPatcher        = codec{}
	_ wire.FieldPaths         = codec{}
)

var asr = vsasr.Dialect{Name: Name, Title: "Doubao Speech recorded-file recognition", FormatRequired: true}

// SetRequestID sets the task id (X-Api-Request-Id) a request submits its task under.
func SetRequestID(r *neutral.TranscriptionRequest, id string) { vsapi.SetRequestID(&r.Extra, Name, id) }

// JobID is the job id a request's task is polled by: its resource id and its task id; "" where either
// is missing.
func JobID(r *neutral.TranscriptionRequest) string {
	id := vsapi.RequestID(r.Extra, Name)
	if r.Model == "" || id == "" {
		return ""
	}
	return r.Model + "/" + id
}

// splitJob reads a job id into its resource id and task id.
func splitJob(id string) (resource, task string, ok bool) {
	resource, task, ok = strings.Cut(id, "/")
	return resource, task, ok && resource != "" && task != ""
}

func (codec) Name() string { return Name }

// RequestIDHeader is X-Tt-Logid, the server's log id of the request.
func (codec) RequestIDHeader() string { return vsapi.LogIDHeader }

// FieldPaths are the request fields whose defaults the page states: the input's codec, rate, bits and
// channels, and speaker clustering.
func (codec) FieldPaths() []wire.FieldPath { return vsasr.FieldPaths }

// CheckRequest states the dialect's rules (package vsasr; the task id is required) and, checking, what
// the catalog says.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	asr.Check(r, opt, d)
	if vsapi.RequestID(r.Extra, Name) == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "extra[" + Name + "][@request_id]",
			Message: Name + " requires the task id the client chooses (X-Api-Request-Id; asrfile.SetRequestID)"})
	}
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// EncodeRequest renders the submit request as it is, with X-Api-Sequence -1.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Audio.URL == "" {
		return nil, errors.New(Name + ": the audio goes by URL only")
	}
	h := vsapi.Header(r.Model, r.Extra, Name)
	h.Set(vsapi.SequenceHeader, "-1")
	return &wire.Outbound{Method: http.MethodPost, Path: SubmitPath, Headers: h, Body: asr.Body(r)}, nil
}

func trimPath(p string) string {
	p, _, _ = strings.Cut(strings.Trim(p, "/"), "?")
	return p
}

// DecodeRequest reads a submit request: the headers carry the model and the task id; a member named twice
// is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	r := &neutral.TranscriptionRequest{Deferred: true}
	if w.Headers != nil {
		vsapi.ReadHeader(w.Headers, &r.Model, &r.Extra, Name)
	}
	if p := trimPath(w.Path); p != "" && p != SubmitPath {
		return nil, fmt.Errorf("%s request: %s is not the submit path", Name, p)
	}
	if err := asr.Decode(w.Body, r); err != nil {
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

// EncodePoll is the query: POST query with the resource id and the task id, body {}.
func (codec) EncodePoll(id string) *wire.Outbound {
	resource, task, ok := splitJob(id)
	if !ok {
		resource, task = "", id // an id naming no resource: the task alone
	}
	h := wire.JSONHeader()
	if resource != "" {
		h.Set(vsapi.ResourceHeader, resource)
	}
	h.Set(vsapi.RequestHeader, task)
	return &wire.Outbound{Method: http.MethodPost, Path: QueryPath, Headers: h, Body: body.Bytes([]byte("{}"))}
}

// DecodePoll reads the job id from a query: its resource id and task id headers.
func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	if w.Method != http.MethodPost || w.Headers == nil {
		return "", false
	}
	resource, task := w.Headers.Get(vsapi.ResourceHeader), w.Headers.Get(vsapi.RequestHeader)
	if task == "" || strings.Contains(resource, "/") {
		return "", false
	}
	if trimPath(w.Path) != QueryPath {
		return "", false
	}
	if resource == "" {
		return task, true // a query naming no resource: the id is the task alone, as EncodePoll takes it
	}
	return resource + "/" + task, true
}

// DecodeResponse reads a submit or query answer by its status code (see the package doc).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	code, msg := vsapi.StatusOf(w.Headers)
	r := &neutral.TranscriptionResponse{Origin: Name, Job: &neutral.Job{Detail: strconv.Itoa(code)}}
	empty := len(w.Body) == 0 || jsonscan.SkipSpace(w.Body, 0) == len(w.Body)
	switch code {
	case vsapi.Success:
		r.Job.Status = neutral.JobCompleted
		if empty {
			r.Job.Status = neutral.JobPending // a task accepted
		}
	case vsapi.Processing:
		r.Job.Status = neutral.JobRunning
	case vsapi.Queued:
		r.Job.Status = neutral.JobPending
	case 0:
		return nil, fmt.Errorf("%s response: no status code (%s)", Name, vsapi.StatusHeader)
	default:
		r.Job.Status = neutral.JobFailed
		r.Job.Error = vsapi.ErrorOf(Name, w.Status, code, msg)
		msg = ""
	}
	if !empty {
		if err := asr.Result(w.Body, r); err != nil {
			return nil, fmt.Errorf("%s response: %w", Name, err)
		}
	}
	if msg != "" && msg != "OK" {
		mediawire.SetMark(&r.Extra, Name, "message", msg)
	}
	return r, nil
}

// statusOf is the status code an answer is written with: the job's Detail where it is a code, else its
// status's.
func statusOf(r *neutral.TranscriptionResponse) int {
	j := r.Job
	if j == nil {
		return vsapi.Success
	}
	if n, err := strconv.Atoi(j.Detail); err == nil && n != 0 {
		return n
	}
	switch j.Status {
	case neutral.JobPending:
		return vsapi.Queued
	case neutral.JobRunning:
		return vsapi.Processing
	case neutral.JobCompleted, "":
		return vsapi.Success
	}
	if j.Error != nil {
		return vsapi.CodeOf(Name, j.Error)
	}
	return 55000000
}

// EncodeResponse writes a submit or query answer: the status headers, and the result where the job is
// done; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	code := statusOf(r)
	w := &wire.Response{Status: http.StatusOK, Headers: http.Header{}}
	if code == vsapi.Success && (r.Job == nil || r.Job.Status != neutral.JobPending) || asr.HasResult(r) {
		w.Headers.Set(wire.HeaderContentType, "application/json")
		w.Body = asr.ResultBody(r)
	}
	w.Headers.Set(vsapi.StatusHeader, strconv.Itoa(code))
	msg := mediawire.Mark(r.Extra, Name, "message")
	switch {
	case r.Job != nil && r.Job.Error != nil:
		msg = r.Job.Error.Message
	case msg == "" && code == vsapi.Success:
		msg = "OK"
	}
	if msg != "" {
		w.Headers.Set(vsapi.MessageHeader, msg)
	}
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return vsapi.DecodeError(Name, w) }

// EncodeError writes the status headers over an empty body, with the status of the error's kind.
func (codec) EncodeError(e *neutral.Error) *wire.Response { return vsasr.EncodeError(Name, e) }

// The answers report no usage and name no model: a patch has nothing to change.

var errNoUsage = errors.New(Name + ": the answer carries no usage to add members to")

func (codec) PatchBody(dst, b []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	return b, nil
}

// ScanBody tells an answer: the submit answer's empty body; the query answer's result object
// (vsasr.ScanResult), or, while the task is queued or processing (whose body the page does not show), an
// empty object.
func (codec) ScanBody(b []byte) (wire.BodyScan, error) {
	i := jsonscan.SkipSpace(b, 0)
	if i == len(b) {
		return wire.BodyScan{}, nil
	}
	if b[i] == '{' {
		if j := jsonscan.SkipSpace(b, i+1); j < len(b) && b[j] == '}' && jsonscan.SkipSpace(b, j+1) == len(b) {
			return wire.BodyScan{}, nil
		}
	}
	return vsasr.ScanResult(b)
}

func (codec) ReportsModel() bool                 { return false }
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }
