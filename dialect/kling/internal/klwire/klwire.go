// Package klwire holds what the Kling codecs share: the {"code", "message", "request_id", "data"}
// envelope every answer comes in, error bodies, task states, and Extra fields of nested objects.
//
// Sources (checked 2026-11-18): https://kling.ai/document-api/api/get-started/error-codes ,
// https://kling.ai/document-api/api/get-started/authentication ; the reasons and the rate-limit source
// re-checked 2026-11-20 against the error-code table and
// https://kling.ai/document-api/api/get-started/concurrency-rules (1303: the account's concurrency).
// A failed task says why only in task_status_msg, free text, so it has no reason.
package klwire

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// JSONRequest is a request with a JSON body.
func JSONRequest(method, path string, body []byte) *wire.Outbound {
	w := &wire.Outbound{Method: method, Path: path}
	if body != nil {
		w.Headers = wire.JSONHeader()
		w.Body = ibody.Bytes(body)
	}
	return w
}

// Envelope is an answer's wrapper: code 0 for success, the message, the request id, and data.
type Envelope struct {
	Code      json.RawMessage
	Message   string
	RequestID string
	Data      json.RawMessage
	// Rest are other members of the wrapper.
	Rest map[string]json.RawMessage
}

// Open reads an answer's wrapper.
func Open(body []byte) (*Envelope, error) {
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, err
	}
	e := &Envelope{}
	e.Code, _ = o.TakeRaw("code")
	e.Message, e.RequestID = o.String("message"), o.String("request_id")
	e.Data, _ = o.TakeRaw("data")
	e.Rest = o.Rest()
	return e, nil
}

// Keep stores the wrapper's code, message and request id (and anything else) in x under the codec's
// name, so that the same codec writes them back; Seal writes them.
func (e *Envelope) Keep(x *neutral.Extra, name string) {
	if e.Code != nil {
		x.Set(name, "@code", e.Code)
	}
	x.Set(name, "@message", mediawire.JSON(e.Message))
	if e.RequestID != "" {
		x.Set(name, "@request_id", mediawire.JSON(e.RequestID))
	}
	for k, v := range e.Rest {
		x.Set(name, "@envelope."+k, v)
	}
}

// Seal wraps data in the envelope the codec kept in x, else {"code": 0, "message": "SUCCEED"}.
func Seal(data any, x neutral.Extra, name string) []byte {
	var b wirejson.Builder
	kept := x.Of(name)
	if c, ok := kept["@code"]; ok {
		b.Set("code", c)
	} else {
		b.Set("code", 0)
	}
	if m, ok := kept["@message"]; ok {
		b.Set("message", m)
	} else {
		b.Set("message", "SUCCEED")
	}
	if r, ok := kept["@request_id"]; ok {
		b.Set("request_id", r)
	}
	b.Set("data", data)
	for _, k := range mediawire.SortedKeys(kept) {
		if f, ok := strings.CutPrefix(k, "@envelope."); ok {
			b.Set(f, kept[k])
		}
	}
	return b.Bytes()
}

// Statuses are the task states (task_status of the v1 APIs says succeed, status of the tasks API
// succeeded).
var Statuses = map[string]neutral.JobStatus{"submitted": neutral.JobPending, "processing": neutral.JobRunning,
	"succeed": neutral.JobCompleted, "succeeded": neutral.JobCompleted, "failed": neutral.JobFailed}

// WireStatus is the word for a job state: its own where it came from the codec (detail), else the
// dialect's word for its state (succeeded the tasks API's, succeed the v1 APIs').
func WireStatus(j *neutral.Job, own bool, succeeded string) string {
	if own && j.Detail != "" {
		return j.Detail
	}
	switch j.Status {
	case neutral.JobPending:
		return "submitted"
	case neutral.JobRunning:
		return "processing"
	case neutral.JobCompleted:
		return succeeded
	}
	return "failed"
}

// codes classifies the service codes of the error code table: 1101 (account in arrears) and 1102
// (resource pack used up or expired) are an insufficient balance; 1303 (concurrency or QPS over the
// prepaid resource package's limit) is the account's own rate limit.
var codes = map[string]struct {
	kind   neutral.ErrorKind
	reason neutral.ErrorReason
}{
	"1000": {neutral.ErrAuthentication, ""}, "1001": {neutral.ErrAuthentication, ""},
	"1002": {neutral.ErrAuthentication, ""}, "1003": {neutral.ErrAuthentication, ""},
	"1004": {neutral.ErrAuthentication, ""}, "1100": {neutral.ErrPermission, ""},
	"1101": {neutral.ErrPayment, neutral.ReasonInsufficientBalance},
	"1102": {neutral.ErrPayment, neutral.ReasonInsufficientBalance}, "1103": {neutral.ErrPermission, ""},
	"1200": {neutral.ErrInvalidRequest, ""}, "1201": {neutral.ErrInvalidRequest, ""},
	"1202": {neutral.ErrNotFound, ""}, "1203": {neutral.ErrNotFound, ""},
	"1300": {neutral.ErrInvalidRequest, ""}, "1301": {neutral.ErrInvalidRequest, neutral.ReasonModeration},
	"1302": {neutral.ErrRateLimit, ""}, "1303": {neutral.ErrRateLimit, ""}, "1304": {neutral.ErrPermission, ""},
	"5000": {neutral.ErrServer, ""}, "5001": {neutral.ErrOverloaded, ""}, "5002": {neutral.ErrTimeout, ""},
}

// Decode reads an error answer ({"code", "message", "request_id"} with the HTTP status of the error code
// table): the service code classifies it (1101, account in arrears, and 1102, resource pack used up,
// come with status 429 but are payment errors).
func Decode(origin string, status int, body []byte) *neutral.Error {
	e := &neutral.Error{Status: status, Origin: origin, Kind: wire.KindOfStatus(status)}
	env, err := Open(body)
	if err != nil {
		e.Message = string(body)
		return e
	}
	e.Message, e.Code = env.Message, codeString(env.Code)
	if c, ok := codes[e.Code]; ok {
		e.Kind, e.Reason = c.kind, c.reason
	}
	if e.Code == "1303" {
		e.RateLimitSource = neutral.RateLimitAccount
	}
	if env.RequestID != "" {
		e.Extra.Set(origin, "request_id", mediawire.JSON(env.RequestID))
	}
	if env.Data != nil && string(env.Data) != "null" {
		e.Extra.Set(origin, "data", env.Data)
	}
	if e.Kind == "" {
		e.Kind = neutral.ErrOther
	}
	return e
}

// kindCodes and statuses are what an error of another origin is written as.
var kindCodes = map[neutral.ErrorKind]int{neutral.ErrInvalidRequest: 1201, neutral.ErrAuthentication: 1000,
	neutral.ErrPayment: 1101, neutral.ErrPermission: 1103, neutral.ErrNotFound: 1203, neutral.ErrTooLarge: 1201,
	neutral.ErrRateLimit: 1302, neutral.ErrOverloaded: 5001, neutral.ErrServer: 5000, neutral.ErrTimeout: 5002,
	neutral.ErrOther: 5000}

var statuses = map[int]int{1000: 401, 1101: 429, 1103: 403, 1201: 400, 1203: 404, 1302: 429, 1301: 400,
	1102: 429, 5000: 500, 5001: 503, 5002: 504}

// Encode writes an error answer: its own code and status where it came from origin, else those the
// error code table gives its kind.
func Encode(origin string, e *neutral.Error) *wire.Response {
	code, status := 0, e.Status
	if e.Origin == origin && e.Code != "" {
		code, _ = strconv.Atoi(e.Code)
	}
	if code == 0 {
		code = kindCodes[e.Kind]
		if e.Reason == neutral.ReasonModeration {
			code = 1301
		}
		if code == 0 {
			code = 5000
		}
	}
	if e.Origin != origin || status == 0 {
		status = statuses[code]
		if status == 0 {
			status = 500
		}
	}
	var b wirejson.Builder
	b.Set("code", code)
	b.Set("message", e.Message)
	x := e.Extra.Of(origin)
	if e.Origin == origin {
		if r, ok := x["request_id"]; ok {
			b.Set("request_id", r)
		}
		if d, ok := x["data"]; ok {
			b.Set("data", d)
		}
	}
	return wire.JSONError(status, b.Bytes())
}

func codeString(raw json.RawMessage) string {
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// MergeExtra writes a codec's Extra fields into b: a dotted name (settings.multi_shot) at its path.
func MergeExtra(b *wirejson.Builder, x neutral.Extra, name string) {
	for _, k := range mediawire.SortedKeys(mediawire.Wire(x, name)) {
		v := x.Of(name)[k]
		if strings.Contains(k, ".") {
			b.SetPath(k, v)
		} else {
			b.Set(k, v)
		}
	}
}

// KeepNested stores the fields left in a nested object of the request in x under dotted names
// (settings.multi_shot), or the whole value where it is not an object.
func KeepNested(x *neutral.Extra, name, field string, raw json.RawMessage) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		x.Set(name, field, raw)
		return
	}
	if len(o) == 0 {
		x.Set(name, field, raw)
		return
	}
	for k, v := range o {
		x.Set(name, field+"."+k, v)
	}
}

// Decimal reads a JSON number or a numeric string (Kling writes durations as strings in answers) exactly, as
// written; str says it was a string.
func Decimal(raw json.RawMessage) (neutral.Decimal, bool, error) {
	var s string
	str := json.Unmarshal(raw, &s) == nil
	if str {
		raw = json.RawMessage(s)
	}
	d, err := neutral.ParseDecimal(string(raw))
	if err != nil {
		return "", str, fmt.Errorf("not a number: %s", raw)
	}
	return d, str, nil
}

// Float reads a JSON number or a numeric string (Kling writes durations as strings in answers).
func Float(raw json.RawMessage) (float64, bool, error) {
	var s string
	str := json.Unmarshal(raw, &s) == nil
	if str {
		raw = json.RawMessage(s)
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return 0, str, fmt.Errorf("not a number: %s", raw)
	}
	return v, str, nil
}
