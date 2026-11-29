// Package asr is the codec of DeepSeek's speech to text tool, deepseek.asr: POST v1/tools/asr (relative
// to https://api.deepseek.com), a multipart/form-data upload of one field, file (16-bit PCM WAV or Ogg
// Opus, detected from the file's content; at most 8 MiB and 120 seconds), answered with
// {request_id, text, duration_ms}.
//
// The tool takes no model id: it is a service of the deepseek provider (catalog service asr), and a
// request's Model is not on the wire (CheckRequest notes it, model_not_on_wire, and the encoder ignores
// it). It has no language, prompt, format, timestamp or diarization field, and no streaming: a request
// setting them is not representable. Form fields other than file are kept in Extra under the dialect's
// name and written back. The audio is uploaded: a request giving it by URL or file id is not
// representable. A decoded file's bytes alias the request body; its file name is the base name only.
//
// The answer: text is the transcript; duration_ms ("the duration of the audio, in milliseconds") is the
// response's Seconds and the usage Units["audio_in_duration"], both exact decimal seconds scaled from the
// integer (the guide bills "by audio duration to the second; a fraction of a second counts as 1 second":
// the reported quantity is the audio's length, catalog transcription.usage_reports audio_length, and the
// increment is the price rule's). The usage is not one JSON object, so Usage.Raw stays nil. request_id
// stays in Extra.
//
// Not documented: the body of an error response (the guide lists only statuses: 400 not 16-bit PCM WAV or
// Ogg Opus, or no file field; 408; 413; 429; 503; 504); errors are read as the OpenAI-style error object
// DeepSeek's other APIs use, else the body as the message, the kind from the status, and written in that
// shape. A request id header is not named (the body's request_id is).
//
// Sources (read 2026-11-20): https://api-docs.deepseek.com/guides/asr ,
// https://api-docs.deepseek.com/api/asr , https://api-docs.deepseek.com/quick_start/error_codes .
package asr

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	ipatch "github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

const (
	Name = "deepseek.asr"
	// Path is relative to https://api.deepseek.com.
	Path = "v1/tools/asr"
)

// ASR is the DeepSeek speech to text API (deepseek.asr).
var ASR = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

type codec struct{}

var (
	_ wire.TranscriptionCodec = codec{}
	_ wire.BodyPatcher        = codec{}
)

// options are the form rules: no field repeats.
var options = form.Options{}

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return "" }

// takes are the request fields the upload carries (or the codec handles itself).
var takes = []string{"model", "audio", "task", "stream", "extra"}

// CheckRequest states the dialect's rules: the audio's bytes are required (uploaded); the tool
// transcribes, without streaming, and has no field for anything else. The model is noted as not sent.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Model != "" {
		d.Note("model_not_on_wire", "model", "DeepSeek speech to text takes no model id: %s is not sent", r.Model)
	}
	switch {
	case len(r.Audio.Data) > 0:
		// the upload carries the bytes, their type and the file name: the rest has no place
		wire.UnsentMediaAt(d, audioPath, "the uploaded audio", &r.Audio, "data", "mime_type", "filename")
	case r.Audio.URL != "" || r.Audio.FileID != "":
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: "DeepSeek speech to text takes the audio as an upload only"})
	default:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "audio",
			Message: "DeepSeek speech to text requires the audio's bytes"})
	}
	if r.Task == neutral.TaskTranslate {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "task",
			Message: "DeepSeek speech to text transcribes; it does not translate"})
	}
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactChangesRepresentation,
			"DeepSeek speech to text does not stream: the whole transcript is returned"))
	}
	wire.UnsentFields(d, "DeepSeek speech to text", r, takes)
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// EncodeRequest renders the upload: file, then the Extra fields in name order. The file's bytes are not
// copied.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var f form.Form
	f.AddFile("file", mediawire.FileName(r.Audio, "audio"), r.Audio.MIMEType, r.Audio.Data)
	x := mediawire.Wire(r.Extra, Name)
	for _, k := range mediawire.SortedKeys(x) {
		f.Add(k, mediawire.FormValue(x[k]))
	}
	b, ct, err := f.Encode()
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: http.Header{wire.HeaderContentType: {ct}}, Body: b}, nil
}

// DecodeRequest reads the upload: the file's bytes are a subslice of w.Body; other fields go to Extra.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	parts, err := form.Scan(nil, w.Headers.Get(wire.HeaderContentType), w.Body, options)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.TranscriptionRequest{Task: neutral.TaskTranscribe}
	file := false
	for i := range parts {
		x := &parts[i]
		if x.Is("file") {
			if !x.File() {
				return nil, fmt.Errorf("%s request: file is not a file", Name)
			}
			r.Audio = neutral.Media{MIMEType: string(x.ContentType), Data: x.Value, Filename: x.BaseName()}
			file = true
			continue
		}
		if x.File() {
			return nil, fmt.Errorf("%s request: unexpected file field %q", Name, x.Name)
		}
		v, err := x.Text()
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", Name, err)
		}
		r.Extra.Set(Name, string(x.Name), mediawire.FormJSON(v))
	}
	if !file {
		return nil, errors.New(Name + " request: no file")
	}
	return r, nil
}

// Peek validates the form; it names no model and never streams.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var buf [8]form.Part
	if _, err := form.Scan(buf[:0], w.Headers.Get(wire.HeaderContentType), w.Body, options); err != nil {
		return wire.Peek{}, fmt.Errorf("%s: %w", Name, err)
	}
	return wire.Peek{}, nil
}

// parse reads a JSON object, refusing a member named twice.
func parse(b []byte) (wirejson.Object, error) {
	it := jsonscan.Open(b)
	o := wirejson.Object{}
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		n := m.Name()
		if _, dup := o[n]; dup {
			return nil, fmt.Errorf("the body names %s twice", n)
		}
		o[n] = b[m.Start:m.End:m.End]
	}
	if err := it.Err(); err != nil {
		return nil, fmt.Errorf("the body is not a JSON object: %w", err)
	}
	return o, nil
}

// seconds reads duration_ms, a non-negative integer literal, as exact decimal seconds.
func seconds(raw []byte) (neutral.Decimal, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return "", fmt.Errorf("duration_ms is not a non-negative integer: %.32s", s)
	}
	return neutral.ParseDecimal(mediawire.Shift(s, -3))
}

// usage is the usage duration_ms reports: Units audio_in_duration.
func usage(d neutral.Decimal) *neutral.Usage {
	return &neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": d}}
}

// unread is the usage of a duration_ms that is no count of milliseconds: it holds only its Unread entry.
func unread(raw []byte) *neutral.Usage {
	u := &neutral.Usage{}
	u.AddUnread("duration_ms", raw, neutral.CountIn(neutral.UsageUnits, "audio_in_duration"))
	return u
}

// DecodeResponse reads {request_id, text, duration_ms}; a duration_ms that is no count of milliseconds
// leaves Seconds nil, is named in the usage's Unread and kept as it came.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.TranscriptionResponse{Origin: Name}
	if _, err := o.Take("text", &r.Text); err != nil {
		return nil, fmt.Errorf("%s response: text: %w", Name, err)
	}
	switch raw, ok := o.TakeRaw("duration_ms"); {
	case !ok:
		// left out, though the schema requires it: written again without it, no loss (EncodeResponse)
		r.Extra.Set(Name, "@no_duration_ms", json.RawMessage("true"))
	case jsonscan.IsNull(raw):
		o["duration_ms"] = raw // kept as it came
	default:
		if d, err := seconds(raw); err == nil {
			r.Seconds, r.Usage = &d, usage(d)
		} else {
			// no length: left out, kept as it came, and named in the usage's Unread (partial)
			r.Usage = unread(raw)
			o["duration_ms"] = raw
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// EncodeResponse writes the answer; duration_ms from Seconds (else the usage's audio_in_duration) where it
// is a whole number of milliseconds. What the answer does not carry is reported (not_read_back).
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var b wirejson.Builder
	x := mediawire.Wire(r.Extra, Name)
	if v, ok := x["request_id"]; ok {
		b.Set("request_id", v)
	}
	b.Set("text", r.Text)
	// duration_ms is the billed audio_in_duration: where it is unread, it is never made from Seconds (this
	// dialect's own answer carries it as it came, in Extra)
	billed := neutral.CountIn(neutral.UsageUnits, "audio_in_duration")
	var d neutral.Decimal
	switch {
	case r.Usage != nil && r.Usage.Unstated(billed):
	case r.Seconds != nil:
		d = *r.Seconds
	case r.Usage != nil && r.Usage.States(billed):
		d = r.Usage.Units["audio_in_duration"]
	}
	if d != "" {
		if ms := mediawire.Shift(string(d), 3); !strings.ContainsAny(ms, ".eE") && !strings.HasPrefix(ms, "-") {
			b.Set("duration_ms", json.RawMessage(ms))
		}
	}
	// the schema requires duration_ms, an integer (https://api-docs.deepseek.com/api/asr, 200 response
	// schema, checked 2026-11-22): one the answer cannot state, and that its own answer did not leave out
	// or carry raw, is left out and reported (wire.UsageUnstated; EncodeResponse refuses from the Diag)
	if _, kept := x["duration_ms"]; !b.Has("duration_ms") && !kept && r.Extra.Of(Name)["@no_duration_ms"] == nil {
		_ = wire.UsageUnstated(opt, "duration_ms")
	}
	b.Merge(x)
	w := wire.JSONResponse(b.Bytes())
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return apierror.DecodeResponse(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	status, b := apierror.Encode(Name, e)
	return wire.JSONError(status, b)
}

// ---------------------------------------------------------------- passthrough

// spec is the answer's shape for a patch's edits of kind response; it has no usage object.
var spec = func() *ipatch.Spec {
	body := ipatch.Obj(patch.Response, []string{"request_id", "text", "duration_ms"}, nil)
	body.Open = true
	return &ipatch.Spec{Body: body}
}()

var errNoUsage = errors.New(Name + ": the answer has no usage object to add members to")

// PatchBody applies a patch's edits of the response; members to add to a usage object are refused (the
// answer's usage is its duration_ms, not an object).
func (codec) PatchBody(dst, b []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	return spec.PatchBody(dst, b, p, nil)
}

// ScanBody reads the usage duration_ms reports (Raw nil: it is not one object; a duration_ms that is no
// count is left out and named in its Unread, as DecodeResponse reads it), and tells an answer by
// its request_id and text, in one pass over the top-level members.
func (codec) ScanBody(b []byte) (wire.BodyScan, error) {
	if !jsonscan.OneValue(b) {
		return wire.BodyScan{}, fmt.Errorf("%w: not one JSON value", wire.ErrNotDialectBody)
	}
	var raw []byte
	id, text := false, false
	it := jsonscan.Open(b)
	for { // every member: of one named twice the last holds, as a decoder reads it
		m, ok := it.Next()
		if !ok {
			break
		}
		switch v := b[m.Start:m.End]; {
		case m.Is("duration_ms"):
			raw = v
		case m.Is("request_id"):
			id = !jsonscan.IsNull(v)
		case m.Is("text"):
			text = !jsonscan.IsNull(v)
		}
	}
	switch {
	case it.Err() != nil:
		return wire.BodyScan{}, fmt.Errorf("%w: not a well-formed JSON object", wire.ErrNotDialectBody)
	case !id || !text:
		return wire.BodyScan{}, fmt.Errorf("%w: no top-level \"request_id\" and \"text\"", wire.ErrNotDialectBody)
	case jsonscan.IsNull(raw):
		return wire.BodyScan{}, nil
	}
	d, err := seconds(raw)
	if err != nil {
		return wire.BodyScan{Usage: unread(raw)}, nil
	}
	return wire.BodyScan{Usage: usage(d)}, nil
}

func (codec) ReportsModel() bool                      { return false }
func (codec) BodyReasoning(body []byte) (bool, error) { return false, nil }

func audioPath() string { return "audio" }
