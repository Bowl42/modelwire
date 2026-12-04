// Package apierror reads and writes the error bodies of OpenAI-style APIs, {"error": {"message", "type",
// "param", "code"}}, which OpenAI, the OpenAI-compatible APIs (DeepSeek, OpenRouter, ...) and the media
// endpoints of OpenAI, xAI and OpenRouter share in shape; FastAPI's {"detail": ...} bodies read too.
//
// Classification (Kind, Reason, Category, RateLimitSource) follows only what the publishers document for
// this shape:
//   - OpenAI, https://developers.openai.com/api/docs/guides/error-codes (codes credit_balance_exhausted,
//     organization_spend_limit_exceeded, project_spend_limit_exceeded, organization_usage_limit_exceeded),
//     https://developers.openai.com/api/docs/guides/image-generation (moderation_blocked with
//     moderation_details.categories), the Responses API reference's ResponseError codes
//     (https://developers.openai.com/api/reference/resources/responses/methods/create:
//     image_content_policy_violation, bio_policy, misalignment_policy_violation, invalid_image_url,
//     failed_to_download_image, unsupported_image_media_type) and
//     https://developers.openai.com/api/docs/guides/rate-limits (Retry-After, x-ratelimit-reset-requests,
//     -tokens, -project-tokens as durations such as 1s and 6m0s);
//   - OpenRouter, https://openrouter.ai/docs/api_reference/errors-and-debugging (error.code is the HTTP
//     status; error.metadata.error_type, among them unsupported_image_format; moderation metadata reasons
//     and flagged_input; budget metadata limit_source and resets_at; Retry-After on 429, 503 and the
//     in-flight-budget 402) and https://openrouter.ai/docs/api_reference/limits (limit_source
//     openrouter_credits: the balance cannot cover the request; a 429 from the upstream provider carries
//     error.metadata.provider_code, so such a 429 is RateLimitUpstream);
//   - OpenAI again: https://developers.openai.com/api/docs/guides/error-codes ("The broader error.type
//     can still be insufficient_quota" for billing errors, whose error.code names the cause: so that type
//     is a payment error) and https://developers.openai.com/api/docs/guides/safety-checks/cybersecurity
//     (the error code cyber_policy); OpenAI's Codex client, github.com/openai/codex
//     codex-rs/codex-api/src/api_bridge.rs (a 429 whose error.type is usage_limit_reached, with
//     error.resets_at in Unix seconds: a used-up usage limit and when it resets);
//   - Azure OpenAI, https://learn.microsoft.com/en-us/azure/foundry-classic/foundry-models/concepts/content-filter
//     (a prompt the content filters refuse: 400 with error.code content_filter);
//   - Volcano Engine Ark (ark.go), whose inference APIs share the shape, its chat and responses too;
//   - the relays new-api (github.com/QuantumNous/new-api: relaykit/types/error.go, service/error.go,
//     service/billing_session.go, service/channel_select.go, relay/channel/gemini/relay-gemini.go) and
//     one-api (github.com/songquanpeng/one-api: relay/controller/error.go, relay/controller/helper.go),
//     whose own errors share the shape: relayCodes, and Relayed for the upstream failures they mark.
//
// All checked 2026-11-19, the unsupported-input codes, openrouter_credits and provider_code 2026-11-20,
// insufficient_quota, cyber_policy, usage_limit_reached, content_filter and the relays' 2026-11-27.
// Everything else the body carries (OpenRouter's metadata with provider_name, raw, ...) is kept in the
// error's Extra and written back for the same origin.
package apierror

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/neutral"
)

// DecodeResponse reads an error response: the body (Decode), then the retry delay its headers give
// (Retry-After; for a rate limit, the x-ratelimit-reset-* header of the limit that ran out).
func DecodeResponse(origin string, w *wire.Response) *neutral.Error {
	e := new(neutral.Error)
	DecodeResponseTo(e, origin, w)
	return e
}

// DecodeResponseTo is DecodeResponse into e (wire.ErrorDecoderTo), all e held before given up.
func DecodeResponseTo(e *neutral.Error, origin string, w *wire.Response) {
	decodeTo(e, origin, w.Status, w.Body)
	if d := wire.RetryAfter(w.Headers); d > 0 {
		e.RetryAfter = d
	} else if e.Kind == neutral.ErrRateLimit && e.RetryAfter == 0 {
		e.RetryAfter = resetHeaders(w.Headers)
	}
}

// resetHeaders reads OpenAI's x-ratelimit-reset-* headers: the reset of a limit whose remaining count is
// 0, the longest when several ran out; zero when none did.
func resetHeaders(h http.Header) time.Duration {
	var out time.Duration
	for _, l := range resetLimits {
		if strings.TrimSpace(h.Get(l[0])) != "0" {
			continue
		}
		if d, err := time.ParseDuration(strings.TrimSpace(h.Get(l[1]))); err == nil && d > out {
			out = d
		}
	}
	return out
}

// resetLimits pairs, per limit, its remaining and reset headers, in canonical form.
var resetLimits = [][2]string{
	{"X-Ratelimit-Remaining-Requests", "X-Ratelimit-Reset-Requests"},
	{"X-Ratelimit-Remaining-Tokens", "X-Ratelimit-Reset-Tokens"},
	{"X-Ratelimit-Remaining-Project-Tokens", "X-Ratelimit-Reset-Project-Tokens"},
}

// Event reads an error that came without an HTTP response of its own: an error event in a stream, an
// error object in a body that succeeded. It reads as DecodeResponse reads a body.
func Event(origin string, data []byte) *neutral.Error { return decode(origin, 0, data) }

// decode reads an error body. The status classifies first; the error type only where the status does
// not tell. A body that is not such an object becomes the message. A failed job's error object
// ({"code", "message"} without the wrapper) and a FastAPI body ({"detail": "..."} or a list of
// validation errors) read the same way.
func decode(origin string, status int, body []byte) *neutral.Error {
	e := new(neutral.Error)
	decodeTo(e, origin, status, body)
	return e
}

// decodeTo is decode into e.
func decodeTo(e *neutral.Error, origin string, status int, body []byte) {
	*e = neutral.Error{Status: status, Origin: origin}
	if !wire.IsObject(body) {
		e.Message = string(body)
		Classify(e)
		return
	}
	// the members it reads, the last of a name as a decoder into a map takes it
	var errV, detail []byte
	var message bool
	it := jsonscan.Open(body)
	for m, ok := it.Next(); ok; m, ok = it.Next() {
		switch v := body[m.Start:m.End]; {
		case m.Is("error"):
			errV = v
		case m.Is("detail"):
			detail = v
		case m.Is("message"):
			message = true
		}
	}
	switch {
	case len(errV) > 0 && errV[0] == '{':
		wire.KeepMembers(e, body, wire.BodyMember, "error")
		object(e, errV)
	case len(errV) > 0 && errV[0] == '"':
		wire.KeepMembers(e, body, wire.BodyMember, "error")
		e.Message, _ = str(errV)
	case detail != nil:
		wire.KeepMembers(e, body, wire.BodyMember)
		if s, ok := str(detail); ok || jsonscan.IsNull(detail) {
			e.Message = s
		} else {
			e.Message = string(detail)
		}
	case message:
		object(e, body)
	default:
		e.Message = string(body)
	}
	Classify(e)
}

// str is a JSON string's value as encoding/json reads it (invalid UTF-8 as U+FFFD); ok is false for any
// other value (null too).
func str(v []byte) (string, bool) {
	s, ok := jsonscan.String(v)
	if ok && !utf8.ValidString(s) {
		var t string
		if json.Unmarshal(v, &t) == nil {
			return t, true
		}
	}
	return s, ok
}

// Object reads one error object ({"message", "type", "param", "code", ...}): an error inside a stream
// or a response (a chat chunk's error, a failed response's error). Members it does not model are kept.
func Object(origin string, status int, raw json.RawMessage) *neutral.Error {
	e := &neutral.Error{Status: status, Origin: origin}
	object(e, raw)
	return Classify(e)
}

func object(e *neutral.Error, raw json.RawMessage) {
	if string(bytes.TrimSpace(raw)) == "null" {
		return // no object: nothing to read, nor its text as the message
	}
	if !wire.IsObject(raw) {
		e.Message = string(raw)
		return
	}
	// the members it reads, the last of a name as a decoder into a map takes it
	var message, typ, code, param []byte
	it := jsonscan.Open(raw)
	for m, ok := it.Next(); ok; m, ok = it.Next() {
		switch v := raw[m.Start:m.End]; {
		case m.Is("message"):
			message = v
		case m.Is("type"):
			typ = v
		case m.Is("code"):
			code = v
		case m.Is("param"):
			param = v
		}
	}
	if s, ok := str(message); ok {
		e.Message = s
	}
	if s, ok := str(typ); ok {
		e.Type = s
	}
	// code and param are modeled when they are strings (or null); another form (OpenRouter's numeric
	// code) is kept as it came besides
	known := [4]string{"message", "type"}
	n := 2
	for _, f := range [...]struct {
		name string
		v    []byte
		to   *string
	}{{"code", code, &e.Code}, {"param", param, &e.Param}} {
		if f.v == nil {
			continue
		}
		*f.to = codeString(f.v)
		if string(f.v) == "null" || f.v[0] == '"' {
			known[n] = f.name
			n++
		}
	}
	wire.KeepMembers(e, raw, "", known[:n]...)
}

// codeString is a code as a string: a string's value, a number's text; "" for any other value.
func codeString(raw json.RawMessage) string {
	if s, ok := str(raw); ok {
		return s
	}
	if len(raw) > 0 && (raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') {
		return string(raw) // a number, valid where the object is
	}
	return ""
}

// kinds maps error types and job error codes to kinds.
var kinds = map[string]neutral.ErrorKind{
	"invalid_request_error": neutral.ErrInvalidRequest, "invalid_argument": neutral.ErrInvalidRequest,
	"failed_precondition": neutral.ErrInvalidRequest, "authentication_error": neutral.ErrAuthentication,
	"permission_denied": neutral.ErrPermission, "permission_error": neutral.ErrPermission,
	"not_found_error": neutral.ErrNotFound, "rate_limit_error": neutral.ErrRateLimit,
	"service_unavailable": neutral.ErrOverloaded, "service_unavailable_error": neutral.ErrOverloaded,
	"server_error": neutral.ErrServer, "internal_error": neutral.ErrServer,
}

// reasons are the codes OpenAI documents for causes finer than a kind: the error-codes guide's billing
// and limit codes, the image moderation code, the Responses API's ResponseError codes (which
// OpenRouter's Responses skin uses too) and the cybersecurity checks' code; and Azure OpenAI's content
// filter code.
var reasons = map[string]neutral.ErrorReason{
	"credit_balance_exhausted":          neutral.ReasonInsufficientBalance,
	"organization_spend_limit_exceeded": neutral.ReasonQuotaExhausted,
	"project_spend_limit_exceeded":      neutral.ReasonQuotaExhausted,
	"organization_usage_limit_exceeded": neutral.ReasonQuotaExhausted,
	"moderation_blocked":                neutral.ReasonModeration,
	"image_content_policy_violation":    neutral.ReasonModeration,
	"bio_policy":                        neutral.ReasonModeration,
	"misalignment_policy_violation":     neutral.ReasonModeration,
	"invalid_image_url":                 neutral.ReasonMediaFetch,
	"failed_to_download_image":          neutral.ReasonMediaFetch,
	"unsupported_image_media_type":      neutral.ReasonUnsupportedInput,
	"cyber_policy":                      neutral.ReasonModeration,
	"content_filter":                    neutral.ReasonModeration,
}

// relayCodes are the error codes of new-api and one-api that name a reason: a user's or a key's
// prepaid quota that cannot cover the request (403 insufficient_user_quota, pre_consume_token_quota_failed),
// a prompt their sensitive-word check refused (sensitive_words_detected, a check new-api has since
// retired) or Gemini blocked (new-api's 400 prompt_blocked), and a model no channel of the caller's group
// serves (new-api's 503 model_not_found).
var relayCodes = map[string]neutral.ErrorReason{
	"insufficient_user_quota":        neutral.ReasonInsufficientBalance,
	"pre_consume_token_quota_failed": neutral.ReasonInsufficientBalance,
	"sensitive_words_detected":       neutral.ReasonModeration,
	"prompt_blocked":                 neutral.ReasonModeration,
	"model_not_found":                neutral.ReasonModelUnavailable,
}

// relayed reports whether a relay marks the error as its upstream's failure: new-api's and one-api's
// code bad_response_status_code (an upstream answered with an error status and no error object of this
// shape; new-api writes it as the type too), and their type upstream_error (one-api's for such a
// failure, new-api's for an upstream error object that had no type).
func relayed(e *neutral.Error) bool {
	return e.Code == "bad_response_status_code" || e.Type == "bad_response_status_code" || e.Type == "upstream_error"
}

// routerReasons are OpenRouter's typed error codes (error.metadata.error_type) that name a reason.
var routerReasons = map[string]neutral.ErrorReason{
	"context_length_exceeded":  neutral.ReasonContextLength,
	"payment_required":         neutral.ReasonInsufficientBalance,
	"content_policy_violation": neutral.ReasonModeration,
	"refusal":                  neutral.ReasonModeration,
	"invalid_prompt":           neutral.ReasonInvalidMessages,
	"image_download_failed":    neutral.ReasonMediaFetch,
	"image_not_found":          neutral.ReasonMediaFetch,
	"unsupported_image_format": neutral.ReasonUnsupportedInput,
}

// RouterReason is the reason an OpenRouter typed error code (error_type) names, on any of its API skins.
func RouterReason(errorType string) (neutral.ErrorReason, bool) {
	r, ok := routerReasons[errorType]
	return r, ok
}

// routerBudgets are OpenRouter's budget limit sources (error.metadata.limit_source).
var routerBudgets = map[string]bool{"openrouter_guardrail_budget": true, "openrouter_workspace_budget": true,
	"openrouter_key_limit": true}

// routerCredits is the limit source of a request the account's balance cannot cover.
const routerCredits = "openrouter_credits"

// Classify sets the kind of an error from its status, else its type or code, and its reason, category,
// rate-limit source, retry delay and Relayed from the codes and metadata the publishers document.
func Classify(e *neutral.Error) *neutral.Error {
	if e.Status != 0 {
		e.Kind = wire.KindOfStatus(e.Status)
	}
	if e.Kind == "" || e.Kind == neutral.ErrOther {
		if k, ok := kinds[e.Type]; ok {
			e.Kind = k
		} else if k, ok := kinds[e.Code]; ok {
			e.Kind = k
		}
	}
	if e.Kind == "" {
		e.Kind = neutral.ErrOther
	}
	if e.Type == "insufficient_quota" {
		e.Kind = neutral.ErrPayment
	}
	r, ok := reasons[e.Code]
	if !ok {
		r, ok = relayCodes[e.Code]
	}
	if ok {
		e.Reason = r
		if r == neutral.ReasonInsufficientBalance {
			e.Kind = neutral.ErrPayment
		}
	}
	ark(e)
	kept := e.Extra.Of(e.Origin)
	if e.Type == "usage_limit_reached" {
		e.Reason = neutral.ReasonQuotaExhausted
		var at int64
		if v := kept["resets_at"]; v != nil && json.Unmarshal(v, &at) == nil && at > 0 {
			if d := time.Until(time.Unix(at, 0)); d > 0 {
				e.RetryAfter = d
			}
		}
	}
	if e.Code == "moderation_blocked" {
		var md struct {
			Categories []string `json:"categories"`
		}
		if v := kept["moderation_details"]; v != nil && json.Unmarshal(v, &md) == nil {
			e.Category = strings.Join(md.Categories, ",")
		}
	} else if e.Reason == neutral.ReasonModeration {
		e.Category = e.Code
	}
	if v := kept["metadata"]; v != nil {
		routerMetadata(e, v)
	}
	if relayed(e) {
		e.Relayed = true
		if e.Kind == neutral.ErrRateLimit && e.RateLimitSource == "" {
			e.RateLimitSource = neutral.RateLimitUpstream
		}
	}
	return e
}

// routerMetadata classifies an error by OpenRouter's error.metadata v. Apart from Classify, so that an
// error without metadata does not pay for decoding it.
func routerMetadata(e *neutral.Error, v json.RawMessage) {
	var meta struct {
		ErrorType    string   `json:"error_type"`
		Reasons      []string `json:"reasons"`
		FlaggedInput *string  `json:"flagged_input"`
		LimitSource  string   `json:"limit_source"`
		ResetsAt     string   `json:"resets_at"`
		ProviderCode any      `json:"provider_code"`
	}
	if json.Unmarshal(v, &meta) == nil {
		if r, ok := routerReasons[meta.ErrorType]; ok {
			e.Reason = r
			if meta.ErrorType == "content_policy_violation" || meta.ErrorType == "refusal" {
				e.Category = meta.ErrorType
			}
		}
		if len(meta.Reasons) > 0 || meta.FlaggedInput != nil {
			e.Reason = neutral.ReasonModeration
			e.Category = strings.Join(meta.Reasons, ",")
		}
		if routerBudgets[meta.LimitSource] {
			e.Reason = neutral.ReasonQuotaExhausted
			if t, err := time.Parse(time.RFC3339, meta.ResetsAt); err == nil {
				if d := time.Until(t); d > 0 {
					e.RetryAfter = d
				}
			}
		}
		if meta.LimitSource == routerCredits {
			e.Kind, e.Reason = neutral.ErrPayment, neutral.ReasonInsufficientBalance
		}
		if e.Kind == neutral.ErrRateLimit && meta.ProviderCode != nil {
			e.RateLimitSource = neutral.RateLimitUpstream
		}
	}
}

var types = map[neutral.ErrorKind]string{
	neutral.ErrInvalidRequest: "invalid_request_error", neutral.ErrAuthentication: "invalid_request_error",
	neutral.ErrPermission: "invalid_request_error", neutral.ErrNotFound: "invalid_request_error",
	neutral.ErrTooLarge: "invalid_request_error", neutral.ErrRateLimit: "rate_limit_error",
	neutral.ErrPayment: "insufficient_quota", neutral.ErrOverloaded: "service_unavailable_error",
	neutral.ErrServer: "server_error", neutral.ErrTimeout: "server_error", neutral.ErrOther: "server_error",
}

var statuses = map[neutral.ErrorKind]int{
	neutral.ErrInvalidRequest: 400, neutral.ErrAuthentication: 401, neutral.ErrPayment: 402,
	neutral.ErrPermission: 403, neutral.ErrNotFound: 404, neutral.ErrTooLarge: 413, neutral.ErrRateLimit: 429,
	neutral.ErrServer: 500, neutral.ErrOverloaded: 503, neutral.ErrTimeout: 504, neutral.ErrOther: 500,
}

// Status is the HTTP status for an error: its own when it came from origin, else its kind's.
func Status(origin string, e *neutral.Error) int {
	if e.Status != 0 && e.Origin == origin {
		return e.Status
	}
	if s := statuses[e.Kind]; s != 0 {
		return s
	}
	return 500
}

// ObjectOf is the error object Encode writes, {"message", "type", "param", "code"}, with the members kept
// from a body of origin.
func ObjectOf(origin string, e *neutral.Error) map[string]any {
	typ, code, param := e.Type, any(nil), any(nil)
	if e.Origin != origin || typ == "" {
		typ = types[e.Kind]
		if typ == "" {
			typ = "server_error"
		}
	}
	if e.Origin == origin && e.Code != "" {
		code = e.Code
	}
	if e.Origin == origin && e.Param != "" {
		param = e.Param
	}
	obj := map[string]any{"message": e.Message, "type": typ, "param": param, "code": code}
	for k, v := range wire.KeptMembers(e, origin, "") {
		obj[k] = v // kept members win: code and param are kept only in a form the strings do not render
	}
	return obj
}

// Encode writes {"error": {"message", "type", "param", "code"}}; type, param and code are the error's own
// when it came from origin, with the members it kept.
func Encode(origin string, e *neutral.Error) (int, []byte) {
	body := wire.Merge(map[string]any{"error": ObjectOf(origin, e)}, wire.KeptMembers(e, origin, wire.BodyMember))
	b, _ := json.Marshal(body)
	return Status(origin, e), b
}

// EncodeNumeric writes {"error": {"code": <HTTP status>, "message"}}, the shape whose code is the status
// (OpenRouter), with the members kept from a body of origin.
func EncodeNumeric(origin string, e *neutral.Error) (int, []byte) {
	status := Status(origin, e)
	obj := wire.Merge(map[string]any{"code": status, "message": e.Message}, wire.KeptMembers(e, origin, ""))
	body := wire.Merge(map[string]any{"error": obj}, wire.KeptMembers(e, origin, wire.BodyMember))
	b, _ := json.Marshal(body)
	return status, b
}

// Job reads a failed job's error object ({"code", "message"}); nil for none.
func Job(origin string, raw json.RawMessage) *neutral.Error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return Classify(&neutral.Error{Message: s, Origin: origin})
	}
	var o struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(raw, &o) != nil {
		return Classify(&neutral.Error{Message: string(raw), Origin: origin})
	}
	return Classify(&neutral.Error{Message: o.Message, Code: codeString(o.Code), Origin: origin})
}
