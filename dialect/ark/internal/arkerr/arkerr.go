// Package arkerr reads and writes the error body of Volcano Engine Ark's inference APIs,
// {"error": {"code", "message", "param", "type"}}, whose type is the HTTP status's name (BadRequest,
// Unauthorized, Forbidden, NotFound, TooManyRequests, InternalServerError, ...) and whose code is Ark's
// error code (InvalidParameter, ModelNotOpen, ...).
//
// Read from https://docs.volcengine.com/docs/zh/ark/error-codes.md (error codes, checked 2026-11-18). A
// failed task's error object (https://docs.volcengine.com/docs/zh/ark/get-video-generation-task-api.md)
// carries the same codes. internal/apierror reads them (its ark.go: reasons, categories, rate-limit
// sources), as it does for the chat and responses APIs Ark serves under the OpenAI dialects.
package arkerr

import (
	"encoding/json"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/neutral"
)

// Decode reads an error response.
func Decode(origin string, w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(origin, w)
}

// Event reads a body {"error": {...}} that came without an error status (an image answer that made no
// image, an error event).
func Event(origin string, data []byte) *neutral.Error {
	return apierror.Event(origin, data)
}

// Job reads a failed task's or image's error object ({"code", "message"}); nil for none.
func Job(origin string, raw json.RawMessage) *neutral.Error {
	return apierror.Job(origin, raw)
}

// types are the error types Ark writes for each kind, with the codes used for errors of other dialects.
var types = map[neutral.ErrorKind][2]string{
	neutral.ErrInvalidRequest: {"BadRequest", "InvalidParameter"},
	neutral.ErrAuthentication: {"Unauthorized", "AuthenticationError"},
	neutral.ErrPermission:     {"Forbidden", "AccessDenied"},
	neutral.ErrNotFound:       {"NotFound", "InvalidEndpointOrModel.NotFound"},
	neutral.ErrTooLarge:       {"PayloadTooLarge", "RequestTooLarge"},
	neutral.ErrRateLimit:      {"TooManyRequests", "RateLimitExceeded.EndpointRPMExceeded"},
	neutral.ErrOverloaded:     {"ServiceUnavailable", "NoAvailableService"},
	neutral.ErrServer:         {"InternalServerError", "InternalServiceError"},
	neutral.ErrTimeout:        {"RequestTimeout", "RequestTimeout"},
	neutral.ErrOther:          {"InternalServerError", "InternalServiceError"},
}

// Encode writes an error response: the error's own type, code and param when it came from origin, else
// those of its kind and an empty param.
func Encode(origin string, e *neutral.Error) *wire.Response {
	t := types[e.Kind]
	if t[0] == "" {
		t = types[neutral.ErrOther]
	}
	typ, code, param := t[0], t[1], ""
	if e.Origin == origin {
		if e.Type != "" {
			typ = e.Type
		}
		code, param = e.Code, e.Param
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": e.Message, "param": param, "type": typ}})
	return wire.JSONError(apierror.Status(origin, e), b)
}
