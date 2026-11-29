// Package mmwire holds what the MiniMax codecs share: the status MiniMax's own endpoints report in the
// body (base_resp, with HTTP 200 even on failure), the error bodies of its newer endpoints, and the
// mapping of its error codes to kinds.
//
// Sources (checked 2026-11-18): https://platform.minimax.io/docs/api-reference/errorcode.md and the
// BaseResp / OaiError schemas of the API reference pages (video-generation-t2v.md,
// image-generation-h3-generations.md, video-generation-v2-create.md); the rate-limit sources (checked
// 2026-11-20) from the same error-code page, https://platform.minimax.io/docs/guides/rate-limits.md ("The
// rate limits applied to your account") and image-generation-h3-generations.md (1002: the IPM limit).
// No code names unsupported input or a media fetch.
package mmwire

import (
	"encoding/json"
	"regexp"
	"strconv"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/neutral"
)

// Base is the base_resp object: status_code 0 is success.
type Base struct {
	StatusCode int    `json:"status_code"`
	StatusMsg  string `json:"status_msg"`
}

// kinds maps MiniMax error codes to kinds; a code not listed takes the HTTP status's kind.
var kinds = map[int]neutral.ErrorKind{
	1000: neutral.ErrServer, 1001: neutral.ErrTimeout, 1002: neutral.ErrRateLimit,
	1004: neutral.ErrAuthentication, 1008: neutral.ErrPayment, 1024: neutral.ErrServer,
	1026: neutral.ErrInvalidRequest, 1027: neutral.ErrInvalidRequest, 1033: neutral.ErrServer,
	1039: neutral.ErrRateLimit, 1040: neutral.ErrInvalidRequest, 1041: neutral.ErrRateLimit,
	1042: neutral.ErrInvalidRequest, 1043: neutral.ErrInvalidRequest, 1044: neutral.ErrInvalidRequest,
	1045: neutral.ErrRateLimit, 1046: neutral.ErrInvalidRequest, 2013: neutral.ErrInvalidRequest,
	20132: neutral.ErrInvalidRequest, 2014: neutral.ErrInvalidRequest, 2022: neutral.ErrNotFound,
	2037: neutral.ErrInvalidRequest, 2038: neutral.ErrPermission, 2039: neutral.ErrInvalidRequest,
	2042: neutral.ErrPermission, 2043: neutral.ErrInvalidRequest, 2045: neutral.ErrRateLimit,
	2046: neutral.ErrRateLimit, 2047: neutral.ErrRateLimit, 2048: neutral.ErrInvalidRequest,
	2049: neutral.ErrAuthentication, 2051: neutral.ErrInvalidRequest, 2052: neutral.ErrOther,
	2053: neutral.ErrPayment, 2054: neutral.ErrNotFound, 2056: neutral.ErrRateLimit,
	2057: neutral.ErrAuthentication, 2061: neutral.ErrPermission, 2062: neutral.ErrRateLimit,
	2064: neutral.ErrOverloaded, 2066: neutral.ErrTimeout, 2067: neutral.ErrOther,
	2068: neutral.ErrPermission, 2069: neutral.ErrNotFound, 2160: neutral.ErrOverloaded,
}

// reasons are the codes the error-code page gives a cause finer than a kind: insufficient balance (1008)
// and credit (2053); a usage limit reached (2056, 2067); content flagged as sensitive (1026 input, 1027
// output, 1040 input audio) and a prompt rejected by the identity policy (1046).
var reasons = map[int]neutral.ErrorReason{
	1008: neutral.ReasonInsufficientBalance, 2053: neutral.ReasonInsufficientBalance,
	2056: neutral.ReasonQuotaExhausted, 2067: neutral.ReasonQuotaExhausted,
	1026: neutral.ReasonModeration, 1027: neutral.ReasonModeration, 1040: neutral.ReasonModeration,
	1046: neutral.ReasonModeration,
}

// sources are the rate-limit codes whose limit is the account's own: 1002 (the account's RPM, TPM or,
// on the image endpoints, IPM; the rate-limits guide sets them per account), 1045 (the account's task
// concurrency) and 2062 (its M Plan's rate).
var sources = map[int]neutral.RateLimitSource{
	1002: neutral.RateLimitAccount, 1045: neutral.RateLimitAccount, 2062: neutral.RateLimitAccount,
}

// reason sets an error's reason and rate-limit source from its MiniMax code.
func reason(e *neutral.Error, code int) {
	if r, ok := reasons[code]; ok {
		e.Reason = r
	}
	if s, ok := sources[code]; ok {
		e.RateLimitSource = s
	}
}

// codes is the code written for an error of another origin, by kind.
var codes = map[neutral.ErrorKind]int{
	neutral.ErrInvalidRequest: 2013, neutral.ErrAuthentication: 1004, neutral.ErrPayment: 1008, neutral.ErrPermission: 2068,
	neutral.ErrNotFound: 2022, neutral.ErrTooLarge: 2013, neutral.ErrRateLimit: 1002,
	neutral.ErrOverloaded: 2064, neutral.ErrServer: 1000, neutral.ErrTimeout: 1001, neutral.ErrOther: 1000,
}

// Failed returns the error a base_resp reports, or nil when it reports success or there is none.
func Failed(origin string, status int, raw json.RawMessage) *neutral.Error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var b Base
	if json.Unmarshal(raw, &b) != nil || b.StatusCode == 0 {
		return nil
	}
	return FromCode(origin, status, b.StatusCode, b.StatusMsg)
}

// FromCode makes the error of a MiniMax status code.
func FromCode(origin string, status, code int, msg string) *neutral.Error {
	e := &neutral.Error{Status: status, Message: msg, Code: strconv.Itoa(code), Origin: origin}
	if k, ok := kinds[code]; ok {
		e.Kind = k
	} else {
		e.Kind = wire.KindOfStatus(status)
	}
	reason(e, code)
	return e
}

// trailing finds the MiniMax code the newer endpoints put in parentheses at the end of the message.
var trailing = regexp.MustCompile(`\((\d+)\)\s*$`)

// Decode reads an error response: a body with base_resp; the error object of the newer endpoints
// ({"type": "error", "error": {"type", "message", "http_code"}}), whose MiniMax code ends the message in
// parentheses; or {"error": <code>, "message"}. Anything else becomes the message.
func Decode(origin string, status int, body []byte) *neutral.Error {
	var w struct {
		BaseResp json.RawMessage `json:"base_resp"`
		Error    json.RawMessage `json:"error"`
		Message  string          `json:"message"`
	}
	if json.Unmarshal(body, &w) != nil {
		return &neutral.Error{Kind: wire.KindOfStatus(status), Status: status, Message: string(body), Origin: origin}
	}
	if e := Failed(origin, status, w.BaseResp); e != nil {
		return e
	}
	var code int
	if json.Unmarshal(w.Error, &code) == nil && code != 0 {
		return FromCode(origin, status, code, w.Message)
	}
	var d struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if len(w.Error) > 0 && w.Error[0] == '{' && json.Unmarshal(w.Error, &d) == nil {
		e := &neutral.Error{Kind: wire.KindOfStatus(status), Status: status, Message: d.Message, Type: d.Type, Origin: origin}
		wire.KeepMembers(e, w.Error, "", "type", "message", "http_code")
		wire.KeepMembers(e, body, wire.BodyMember, "type", "error")
		if k, ok := typeKinds[d.Type]; ok {
			e.Kind = k
		}
		if d.Type == "insufficient_balance_error" {
			e.Reason = neutral.ReasonInsufficientBalance
		}
		if m := trailing.FindStringSubmatch(d.Message); m != nil {
			n, _ := strconv.Atoi(m[1])
			e.Code = m[1]
			if k, ok := kinds[n]; ok && (status == 0 || status == 200) {
				e.Kind = k
			}
			reason(e, n)
		}
		return e
	}
	return &neutral.Error{Kind: wire.KindOfStatus(status), Status: status, Message: string(body), Origin: origin}
}

// Code is the MiniMax code to write for an error: its own when it came from origin, else its kind's.
func Code(origin string, e *neutral.Error) int {
	if e.Origin == origin {
		if n, err := strconv.Atoi(e.Code); err == nil && n != 0 {
			return n
		}
	}
	if c, ok := codes[e.Kind]; ok {
		return c
	}
	return 1000
}

// BaseOf is the base_resp of an error (nil: success).
func BaseOf(origin string, e *neutral.Error) Base {
	if e == nil {
		return Base{StatusCode: 0, StatusMsg: "success"}
	}
	return Base{StatusCode: Code(origin, e), StatusMsg: e.Message}
}

// EncodeBase writes an error as MiniMax's own endpoints do: HTTP 200 with the code in base_resp.
func EncodeBase(origin string, e *neutral.Error) *wire.Response {
	b, _ := json.Marshal(map[string]any{"base_resp": BaseOf(origin, e)})
	return wire.JSONResponse(b)
}

// oaiTypes are the error types of the newer endpoints, by kind: bad_request_error (400),
// authorized_error (401), insufficient_balance_error (402), unprocessable_entity_error (422),
// rate_limit_error (429), server_error (500).
var oaiTypes = map[neutral.ErrorKind]string{
	neutral.ErrInvalidRequest: "bad_request_error", neutral.ErrAuthentication: "authorized_error",
	neutral.ErrPayment: "insufficient_balance_error", neutral.ErrPermission: "authorized_error", neutral.ErrNotFound: "bad_request_error",
	neutral.ErrTooLarge: "bad_request_error", neutral.ErrRateLimit: "rate_limit_error",
	neutral.ErrOverloaded: "server_error", neutral.ErrServer: "server_error", neutral.ErrTimeout: "server_error",
	neutral.ErrOther: "server_error",
}

var statuses = map[neutral.ErrorKind]int{
	neutral.ErrInvalidRequest: 400, neutral.ErrAuthentication: 401, neutral.ErrPayment: 402,
	neutral.ErrPermission: 403, neutral.ErrNotFound: 404, neutral.ErrTooLarge: 413, neutral.ErrRateLimit: 429,
	neutral.ErrServer: 500, neutral.ErrOverloaded: 503, neutral.ErrTimeout: 504, neutral.ErrOther: 500,
}

// typeKinds classifies the newer endpoints' error types where the status alone does not (402 is a
// depleted balance).
var typeKinds = map[string]neutral.ErrorKind{"insufficient_balance_error": neutral.ErrPayment,
	"unprocessable_entity_error": neutral.ErrInvalidRequest}

// EncodeTyped writes an error as the newer endpoints do: the HTTP status is the error's, the body
// {"type": "error", "error": {"type", "message", "http_code"}}, the MiniMax code at the end of the
// message.
func EncodeTyped(origin string, e *neutral.Error) *wire.Response {
	status := e.Status
	if status == 0 || e.Origin != origin {
		status = statuses[e.Kind]
		if status == 0 {
			status = 500
		}
	}
	typ := e.Type
	if typ == "" || e.Origin != origin {
		typ = oaiTypes[e.Kind]
	}
	msg := e.Message
	if !trailing.MatchString(msg) {
		msg += " (" + strconv.Itoa(Code(origin, e)) + ")"
	}
	obj := wire.Merge(map[string]any{"type": typ, "message": msg, "http_code": strconv.Itoa(status)}, wire.KeptMembers(e, origin, ""))
	b, _ := json.Marshal(wire.Merge(map[string]any{"type": "error", "error": obj}, wire.KeptMembers(e, origin, wire.BodyMember)))
	return wire.JSONError(status, b)
}

// TraceHeader is the response header MiniMax names a request's trace id in: its error code page asks for
// "the trace_id in the Header" when reporting a problem
// (https://platform.minimaxi.com/docs/api-reference/errorcode, checked 2026-11-19; the mainland China
// site says so, the international one does not). Canonical form.
const TraceHeader = "Trace_id"
