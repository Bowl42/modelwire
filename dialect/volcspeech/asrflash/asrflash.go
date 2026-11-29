// Package asrflash is the codec of Doubao Speech's flash recognition of recorded audio,
// volcspeech.asr_flash (Volcano Engine, openspeech.bytedance.com): POST recognize/flash, under the
// recognition API's base https://openspeech.bytedance.com/api/v3/auc/bigmodel, answers with the
// transcript at once ("one request returns the result, no submit/query polling").
//
// The model is the X-Api-Resource-Id header (the page: "fixed value volc.bigasr.auc_turbo"), the neutral
// Model, required. X-Api-Request-Id (a random UUID recommended) is kept in Extra (vsapi.SetRequestID) and
// written where the request carries one; X-Api-Sequence is written as -1, "a fixed value". The
// credentials (X-Api-Key, or X-Api-App-Key and X-Api-Access-Key) are the signer's.
//
// The body is the recorded-file recognition's ("the request fields are the standard version's, less
// callback, callback_data and the customer-service fields enable_lid, enable_emotion_detection,
// enable_gender_detection, show_volume, show_speech_rate"), with the audio by url or as base64 data, one of
// the two: see package vsasr for the mapping. The answer is the result object (vsasr), its status in
// X-Api-Status-Code and X-Api-Message: 20000000 success; any other code (20000003 silent audio, 45000001
// invalid parameters, 45000002 empty audio, 45000151 bad audio format, 550xxxx internal errors, 55000031
// server busy) is the error DecodeResponse returns. The answer's message, where not OK, is kept in Extra
// ("@message").
//
// Passthrough (wire.BodyPatcher): the answer reports no usage and names no model, so a patch changes
// nothing and adds nothing.
//
// Not documented: the HTTP status and body of an error answer (the status headers are read, and a
// code/message body where one comes; an error is written as the status headers over an empty body, with
// the status of its kind); whether audio_info.duration (milliseconds) is what is billed (it is the
// answer's Seconds, not usage).
//
// Sources (read 2026-11-20): https://www.volcengine.com/docs/6561/1631584 (its markdown
// https://docs.volcengine.com/docs/zh/doubao-voice/large-model-recording-file-lite-recognition-api.md),
// and for the fields, https://www.volcengine.com/docs/6561/1354868.
package asrflash

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsasr"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "volcspeech.asr_flash"
	// Path is relative to the recognition API's base, https://openspeech.bytedance.com/api/v3/auc/bigmodel.
	Path = "recognize/flash"
)

// Flash is the Doubao Speech flash recognition API (volcspeech.asr_flash).
var Flash = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

type codec struct{}

var (
	_ wire.TranscriptionCodec = codec{}
	_ wire.BodyPatcher        = codec{}
	_ wire.FieldPaths         = codec{}
)

var asr = vsasr.Dialect{Name: Name, Title: "Doubao Speech flash recognition", Data: true}

func (codec) Name() string { return Name }

// RequestIDHeader is X-Tt-Logid, the server's log id of the request.
func (codec) RequestIDHeader() string { return vsapi.LogIDHeader }

// FieldPaths are the request fields whose defaults the recorded-file page states (the flash page's fields
// are its): the input's codec, rate and channels, and speaker clustering.
func (codec) FieldPaths() []wire.FieldPath { return vsasr.FieldPaths }

// CheckRequest states the dialect's rules (package vsasr) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	asr.Check(r, opt, d)
	if r.Deferred {
		d.Add(wire.Unrep("field_unrepresentable", "deferred", wire.ImpactChangesRepresentation, "%s answers at once", Name))
	}
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// EncodeRequest renders the request as it is, with X-Api-Sequence -1.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Audio.URL == "" && r.Audio.Data == nil {
		return nil, errors.New(Name + ": the audio goes by URL or as data")
	}
	h := vsapi.Header(r.Model, r.Extra, Name)
	h.Set(vsapi.SequenceHeader, "-1")
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: h, Body: asr.Body(r)}, nil
}

func checkPath(p string) error {
	p, _, _ = strings.Cut(strings.Trim(p, "/"), "?")
	if p != "" && p != Path {
		return fmt.Errorf("%s request: %s is not the dialect's path", Name, p)
	}
	return nil
}

// DecodeRequest reads a request: the headers carry the model and the request id; a member named twice is
// an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	if err := checkPath(w.Path); err != nil {
		return nil, err
	}
	r := &neutral.TranscriptionRequest{}
	if w.Headers != nil {
		vsapi.ReadHeader(w.Headers, &r.Model, &r.Extra, Name)
	}
	if err := asr.Decode(w.Body, r); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	return r, nil
}

// Peek reads the model (the resource id header); the dialect does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if err := checkPath(w.Path); err != nil {
		return wire.Peek{}, err
	}
	if _, err := vsapi.Parse(w.Body); err != nil {
		return wire.Peek{}, fmt.Errorf("%s request: %w", Name, err)
	}
	var p wire.Peek
	if w.Headers != nil {
		p.Model = w.Headers.Get(vsapi.ResourceHeader)
	}
	return p, nil
}

// DecodeResponse reads the answer: an error status, or a status code other than success, is the error.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	code, msg := vsapi.StatusOf(w.Headers)
	if code != 0 && code != vsapi.Success {
		return nil, vsapi.ErrorOf(Name, w.Status, code, msg)
	}
	r := &neutral.TranscriptionResponse{Origin: Name}
	if err := asr.Result(w.Body, r); err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if msg != "" && msg != "OK" {
		mediawire.SetMark(&r.Extra, Name, "message", msg)
	}
	return r, nil
}

// EncodeResponse writes the answer with its status headers; what of it the dialect does not carry is
// reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w := wire.JSONResponse(asr.ResultBody(r))
	w.Headers.Set(vsapi.StatusHeader, strconv.Itoa(vsapi.Success))
	msg := mediawire.Mark(r.Extra, Name, "message")
	if msg == "" {
		msg = "OK"
	}
	w.Headers.Set(vsapi.MessageHeader, msg)
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return vsapi.DecodeError(Name, w) }

// EncodeError writes the status headers over an empty body, with the status of the error's kind.
func (codec) EncodeError(e *neutral.Error) *wire.Response { return vsasr.EncodeError(Name, e) }

// The answer reports no usage and names no model: a patch has nothing to change.

var errNoUsage = errors.New(Name + ": the answer carries no usage to add members to")

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	if _, err := jsonscan.Skip(body, 0); err != nil && len(body) > 0 {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	return body, nil
}

// ScanBody tells the answer, the result object (vsasr.ScanResult).
func (codec) ScanBody(b []byte) (wire.BodyScan, error) { return vsasr.ScanResult(b) }

func (codec) ReportsModel() bool                 { return false }
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }
