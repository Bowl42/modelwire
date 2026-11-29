// Package gcpwire holds the wire pieces of the Gemini Enterprise Agent Platform's publisher-model
// methods (google.predict_long_running): the path of a publisher model, media objects ({mimeType,
// bytesBase64Encoded | gcsUri}) and Google Cloud error bodies ({"error": {"code", "message", "status",
// "details"}}, and the google.rpc.Status of a failed operation).
package gcpwire

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ModelPrefix starts the path of a Google publisher model, relative to the base URL
// https://{region}-aiplatform.googleapis.com/v1/projects/{project}/locations/{region}.
const ModelPrefix = "publishers/google/models/"

// ModelPath is the path of a method of a publisher model: publishers/google/models/{model}:{method}.
func ModelPath(model, method string) string { return ModelPrefix + model + ":" + method }

// SplitPath reads the model and method from a path ModelPath writes; ok is false for any other path.
func SplitPath(path string) (model, method string, ok bool) {
	p, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "?")
	rest, ok := strings.CutPrefix(p, ModelPrefix)
	if !ok {
		return "", "", false
	}
	model, method, ok = strings.Cut(rest, ":")
	if !ok || model == "" || strings.Contains(model, "/") {
		return "", "", false
	}
	return model, method, true
}

// ReadMedia reads a media object; the fields it does not take stay in rest.
func ReadMedia(raw json.RawMessage) (neutral.Media, map[string]json.RawMessage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Media{}, nil, err
	}
	m := neutral.Media{MIMEType: o.String("mimeType")}
	if s := o.String("bytesBase64Encoded"); s != "" {
		if m.Data, err = base64.StdEncoding.DecodeString(s); err != nil {
			return m, nil, fmt.Errorf("bytesBase64Encoded: %w", err)
		}
	}
	m.URL = o.String("gcsUri")
	return m, o.Rest(), nil
}

// WriteMedia writes a media object: inline bytes as bytesBase64Encoded, a URL as gcsUri (the API takes
// only gs:// URIs); ok is false for media it cannot carry (a file id, an http URL).
func WriteMedia(m neutral.Media, extra map[string]json.RawMessage) (json.RawMessage, bool) {
	var b wirejson.Builder
	if m.MIMEType != "" {
		b.Set("mimeType", m.MIMEType)
	}
	switch {
	case m.Data != nil:
		b.Set("bytesBase64Encoded", base64.StdEncoding.EncodeToString(m.Data))
	case strings.HasPrefix(m.URL, "gs://"):
		b.Set("gcsUri", m.URL)
	default:
		return nil, false
	}
	b.Merge(extra)
	return b.Bytes(), true
}

// rpcCodes are the google.rpc.Code numbers and names.
var rpcCodes = map[int]string{1: "CANCELLED", 2: "UNKNOWN", 3: "INVALID_ARGUMENT", 4: "DEADLINE_EXCEEDED", 5: "NOT_FOUND",
	6: "ALREADY_EXISTS", 7: "PERMISSION_DENIED", 8: "RESOURCE_EXHAUSTED", 9: "FAILED_PRECONDITION", 10: "ABORTED",
	11: "OUT_OF_RANGE", 12: "UNIMPLEMENTED", 13: "INTERNAL", 14: "UNAVAILABLE", 15: "DATA_LOSS", 16: "UNAUTHENTICATED"}

var statusKinds = map[string]neutral.ErrorKind{"INVALID_ARGUMENT": neutral.ErrInvalidRequest, "FAILED_PRECONDITION": neutral.ErrInvalidRequest,
	"OUT_OF_RANGE": neutral.ErrInvalidRequest, "UNAUTHENTICATED": neutral.ErrAuthentication, "PERMISSION_DENIED": neutral.ErrPermission,
	"NOT_FOUND": neutral.ErrNotFound, "RESOURCE_EXHAUSTED": neutral.ErrRateLimit, "UNAVAILABLE": neutral.ErrOverloaded,
	"INTERNAL": neutral.ErrServer, "UNKNOWN": neutral.ErrServer, "DATA_LOSS": neutral.ErrServer, "DEADLINE_EXCEEDED": neutral.ErrTimeout}

// kindStatus is the status name and HTTP status a kind is written with.
var kindStatus = map[neutral.ErrorKind]struct {
	name string
	rpc  int
	http int
}{
	neutral.ErrInvalidRequest: {"INVALID_ARGUMENT", 3, 400}, neutral.ErrAuthentication: {"UNAUTHENTICATED", 16, 401},
	neutral.ErrPayment: {"FAILED_PRECONDITION", 9, 400}, neutral.ErrPermission: {"PERMISSION_DENIED", 7, 403},
	neutral.ErrNotFound: {"NOT_FOUND", 5, 404}, neutral.ErrTooLarge: {"INVALID_ARGUMENT", 3, 400},
	neutral.ErrRateLimit: {"RESOURCE_EXHAUSTED", 8, 429}, neutral.ErrOverloaded: {"UNAVAILABLE", 14, 503},
	neutral.ErrServer: {"INTERNAL", 13, 500}, neutral.ErrTimeout: {"DEADLINE_EXCEEDED", 4, 504}, neutral.ErrOther: {"UNKNOWN", 2, 500},
}

// DecodeError reads {"error": {"code": <HTTP status>, "message", "status", "details"}}: Type is the
// status name; details and other members stay in Extra. A body of another shape becomes the message.
func DecodeError(origin string, status int, body []byte) *neutral.Error {
	e := &neutral.Error{Status: status, Origin: origin}
	var w struct {
		Error json.RawMessage `json:"error"`
	}
	o, err := wirejson.Object(nil), error(nil)
	if json.Unmarshal(body, &w) == nil && len(w.Error) > 0 && w.Error[0] == '{' {
		o, err = wirejson.Parse(w.Error)
	}
	if o == nil || err != nil {
		e.Message = string(body)
		e.Kind = wire.KindOfStatus(status)
		return e
	}
	var code int
	_, _ = o.Take("code", &code)
	if e.Status == 0 {
		e.Status = code
	}
	e.Message, e.Type = o.String("message"), o.String("status")
	delete(o, "message")
	delete(o, "status")
	mediawire.Keep(&e.Extra, origin, o.Rest())
	e.Kind = kindOf(e.Status, e.Type)
	return e
}

func kindOf(status int, name string) neutral.ErrorKind {
	if k, ok := statusKinds[name]; ok && !(name == "RESOURCE_EXHAUSTED" && status != 0 && status != 429) {
		return k
	}
	return wire.KindOfStatus(status)
}

// EncodeError writes an error body and its status; the status name and the details are the error's own
// when it came from origin.
func EncodeError(origin string, e *neutral.Error) (int, []byte) {
	ks, ok := kindStatus[e.Kind]
	if !ok {
		ks = kindStatus[neutral.ErrOther]
	}
	name, status := ks.name, ks.http
	if e.Origin == origin {
		if e.Type != "" {
			name = e.Type
		}
		if e.Status != 0 {
			status = e.Status
		}
	}
	var b wirejson.Builder
	b.Set("code", status)
	b.Set("message", e.Message)
	b.Set("status", name)
	if e.Origin == origin {
		b.Merge(mediawire.Wire(e.Extra, origin))
	}
	out, _ := json.Marshal(map[string]json.RawMessage{"error": b.Bytes()})
	return status, out
}

// DecodeStatus reads the google.rpc.Status a failed operation carries ({"code": <rpc code>, "message",
// "details"}): Code is the code's number, Type its name.
func DecodeStatus(origin string, raw json.RawMessage) (*neutral.Error, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	e := &neutral.Error{Origin: origin, Message: o.String("message")}
	delete(o, "message")
	var code int
	if ok, err := o.Take("code", &code); err != nil {
		return nil, err
	} else if ok {
		e.Code, e.Type = strconv.Itoa(code), rpcCodes[code]
	}
	mediawire.Keep(&e.Extra, origin, o.Rest())
	e.Kind = kindOf(0, e.Type)
	if e.Kind == "" {
		e.Kind = neutral.ErrOther
	}
	return e, nil
}

// EncodeStatus writes a google.rpc.Status: the error's own code when it came from origin, else its
// kind's.
func EncodeStatus(origin string, e *neutral.Error) json.RawMessage {
	var b wirejson.Builder
	code := 0
	if e.Origin == origin {
		code, _ = strconv.Atoi(e.Code)
	}
	if code == 0 {
		ks, ok := kindStatus[e.Kind]
		if !ok {
			ks = kindStatus[neutral.ErrOther]
		}
		code = ks.rpc
	}
	b.Set("code", code)
	b.Set("message", e.Message)
	if e.Origin == origin {
		b.Merge(mediawire.Wire(e.Extra, origin))
	}
	return b.Bytes()
}
