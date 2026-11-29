// Package vsapi is what the Doubao Speech codecs share (openspeech.bytedance.com): the headers of its
// HTTP APIs, the request id a request carries in its Extra, strict JSON reading, and the API's status
// codes and errors.
//
// The pages (read 2026-11-20): https://www.volcengine.com/docs/6561/1598757 (TTS v3 over HTTP),
// https://www.volcengine.com/docs/6561/1631584 (flash recognition),
// https://www.volcengine.com/docs/6561/1354868 (recorded-file recognition). Every API takes the model as
// the X-Api-Resource-Id header ("the resource the call uses: it chooses the model version and decides the
// billing"); a request id as X-Api-Request-Id (TTS: the client's id of the request; recognition: "the
// task's id for submitting and querying, a random UUID recommended"); the server's log id comes back in
// X-Tt-Logid. Recognition answers say their status in X-Api-Status-Code and X-Api-Message (20000000 OK);
// TTS objects carry code and message (20000000 ends a synthesis, other codes but 0 are errors).
package vsapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Header names, in canonical form.
const (
	ResourceHeader    = "X-Api-Resource-Id"
	RequestHeader     = "X-Api-Request-Id"
	SequenceHeader    = "X-Api-Sequence"
	StatusHeader      = "X-Api-Status-Code"
	MessageHeader     = "X-Api-Message"
	LogIDHeader       = "X-Tt-Logid"
	UsageReturnHeader = "X-Control-Require-Usage-Tokens-Return"
)

// Status codes the pages document.
const (
	// Success: a synthesis's end; a recognition, or a task submitted, that succeeded.
	Success = 20000000
	// Processing and Queued: a recognition task not done yet.
	Processing = 20000001
	Queued     = 20000002
)

// requestIDMark is the private marker the request id is kept under in a request's Extra.
const requestIDMark = "request_id"

// RequestID is the request id (X-Api-Request-Id) a request carries in its Extra under dialect; "" for
// none.
func RequestID(x neutral.Extra, dialect string) string {
	return mediawire.Mark(x, dialect, requestIDMark)
}

// SetRequestID sets the request id (X-Api-Request-Id) a request carries in its Extra under dialect.
func SetRequestID(x *neutral.Extra, dialect, id string) {
	mediawire.SetMark(x, dialect, requestIDMark, id)
}

// Header is the header set of a request for the resource (the model) and the request id: Content-Type
// application/json, X-Api-Resource-Id where the model is set, X-Api-Request-Id where the request carries
// one.
func Header(model string, x neutral.Extra, dialect string) http.Header {
	h := wire.JSONHeader()
	if model != "" {
		h.Set(ResourceHeader, model)
	}
	if id := RequestID(x, dialect); id != "" {
		h.Set(RequestHeader, id)
	}
	return h
}

// ReadHeader reads what a request's headers carry into a neutral request's model and Extra: the resource
// id is the model, the request id is kept.
func ReadHeader(h http.Header, model *string, x *neutral.Extra, dialect string) {
	*model = h.Get(ResourceHeader)
	if id := h.Get(RequestHeader); id != "" {
		SetRequestID(x, dialect, id)
	}
}

// Parse reads a JSON object, refusing a member named twice.
func Parse(b []byte) (wirejson.Object, error) {
	it := jsonscan.Open(b)
	o := wirejson.Object{}
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		n := m.Name()
		if _, dup := o[n]; dup {
			return nil, fmt.Errorf("the object names %s twice", n)
		}
		o[n] = b[m.Start:m.End:m.End]
	}
	if err := it.Err(); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}
	if end, _ := jsonscan.Skip(b, 0); jsonscan.SkipSpace(b, end) != len(b) {
		return nil, fmt.Errorf("not a JSON object: text after its end")
	}
	return o, nil
}

// ParseLax reads a JSON object of an answer, a member named twice taking its last value (the recognition
// page's own answer example names audio_info twice).
func ParseLax(b []byte) (wirejson.Object, error) {
	o, err := wirejson.Parse(b)
	if err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}
	return o, nil
}

// LastPath is jsonscan.Path where a member named twice has its last value, as ParseLax reads it: the
// raw scans of an answer read what its decoder reads.
func LastPath(b []byte, names ...string) ([]byte, bool) {
	for _, n := range names {
		var v []byte
		found := false
		if _, err := jsonscan.Each(b, 0, func(m jsonscan.Member) bool {
			if m.Is(n) {
				v, found = b[m.Start:m.End], true
			}
			return true
		}); err != nil || !found {
			return nil, false
		}
		b = v
	}
	return b, true
}

// StatusOf reads a recognition answer's status headers: the code (0 where absent or not a number) and the
// message.
func StatusOf(h http.Header) (int, string) {
	n, err := strconv.Atoi(strings.TrimSpace(h.Get(StatusHeader)))
	if err != nil {
		n = 0
	}
	return n, h.Get(MessageHeader)
}

// KindOf classifies a status code: as the pages describe the codes they list (45000000 is a voice's
// permission denied, or with "quota exceeded" a concurrency limit; 45000131 too much audio submitted in
// half an hour, "lower the rate of submission"; 45000132 audio over the size limit; 55000031 the server
// busy), else by its leading digit (4: the request, 5: the server). ok is false for a code that does not
// tell (status: a 2xxxxxxx that is not success).
func KindOf(code int, message string) (neutral.ErrorKind, bool) {
	switch code {
	case 45000000:
		if strings.Contains(strings.ToLower(message), "quota exceeded") {
			return neutral.ErrRateLimit, true
		}
		return neutral.ErrPermission, true
	case 45000131:
		return neutral.ErrRateLimit, true
	case 45000132:
		return neutral.ErrTooLarge, true
	case 55000031:
		return neutral.ErrOverloaded, true
	}
	switch s := strconv.Itoa(code); {
	case len(s) >= 7 && s[0] == '4':
		return neutral.ErrInvalidRequest, true
	case len(s) >= 7 && s[0] == '5':
		return neutral.ErrServer, true
	}
	return neutral.ErrOther, false
}

// ErrorOf is the neutral error of a status code and message; status is the HTTP status (0: none). The
// kind is the code's where it tells, else the status's; a status under 400 (an error inside an answer
// that succeeded) is not kept.
func ErrorOf(origin string, status, code int, message string) *neutral.Error {
	if status < 400 {
		status = 0 // an error inside an answer that succeeded
	}
	e := &neutral.Error{Status: status, Message: message, Origin: origin}
	if code != 0 {
		e.Code = strconv.Itoa(code)
	}
	k, ok := KindOf(code, message)
	if !ok && status != 0 {
		k = wire.KindOfStatus(status)
	}
	e.Kind = k
	return e
}

// DecodeError reads an error response: the status headers (recognition), or a body object of code and
// message (TTS), its other members kept; a body that is neither is the message.
func DecodeError(origin string, w *wire.Response) *neutral.Error {
	code, msg := StatusOf(w.Headers)
	var body struct {
		Code    *json.Number `json:"code"`
		Message *string      `json:"message"`
	}
	if len(w.Body) > 0 && json.Unmarshal(w.Body, &body) == nil && (body.Code != nil || body.Message != nil) {
		if body.Code != nil {
			if n, err := strconv.Atoi(body.Code.String()); err == nil {
				code = n
			}
		}
		if body.Message != nil {
			msg = *body.Message
		}
		e := ErrorOf(origin, w.Status, code, msg)
		wire.KeepMembers(e, w.Body, wire.BodyMember, "code", "message")
		e.RetryAfter = wire.RetryAfter(w.Headers)
		return e
	}
	if msg == "" {
		msg = string(w.Body)
	}
	e := ErrorOf(origin, w.Status, code, msg)
	e.RetryAfter = wire.RetryAfter(w.Headers)
	return e
}

// codes are the codes an error of another origin is written with, by kind: those the pages list for it,
// else the general server error.
var codes = map[neutral.ErrorKind]int{
	neutral.ErrInvalidRequest: 45000001, neutral.ErrPermission: 45000000, neutral.ErrTooLarge: 45000132,
	neutral.ErrRateLimit: 45000131, neutral.ErrOverloaded: 55000031,
}

var statuses = map[neutral.ErrorKind]int{
	neutral.ErrInvalidRequest: 400, neutral.ErrAuthentication: 401, neutral.ErrPayment: 402,
	neutral.ErrPermission: 403, neutral.ErrNotFound: 404, neutral.ErrTooLarge: 413, neutral.ErrRateLimit: 429,
	neutral.ErrServer: 500, neutral.ErrOverloaded: 503, neutral.ErrTimeout: 504, neutral.ErrOther: 500,
}

// CodeOf is the status code an error is written with: its own where it came from origin with one, else
// its kind's.
func CodeOf(origin string, e *neutral.Error) int {
	if e.Origin == origin {
		if n, err := strconv.Atoi(e.Code); err == nil {
			return n
		}
	}
	if c, ok := codes[e.Kind]; ok {
		return c
	}
	return 55000000
}

// HTTPStatus is the HTTP status an error response is written with: its own where it came from origin,
// else its kind's.
func HTTPStatus(origin string, e *neutral.Error) int {
	if e.Status != 0 && e.Origin == origin {
		return e.Status
	}
	if s, ok := statuses[e.Kind]; ok {
		return s
	}
	return 500
}

// AppendObject appends an error as a TTS object {code, message, data: null} with the members kept from a
// body of origin (in name order).
func AppendObject(b []byte, origin string, e *neutral.Error) []byte {
	b = append(b, `{"code":`...)
	b = strconv.AppendInt(b, int64(CodeOf(origin, e)), 10)
	b = append(b, `,"message":`...)
	m, _ := json.Marshal(e.Message)
	b = append(append(b, m...), `,"data":null`...)
	kept := wire.KeptMembers(e, origin, wire.BodyMember)
	for _, k := range wire.SortedKeys(kept) {
		if k == "data" {
			continue
		}
		n, _ := json.Marshal(k)
		b = append(append(append(append(b, ','), n...), ':'), kept[k]...)
	}
	return append(b, '}')
}
