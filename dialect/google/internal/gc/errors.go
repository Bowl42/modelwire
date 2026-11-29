package gc

import (
	"encoding/json"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// statusKinds classify the gRPC status names the API puts in error bodies.
var statusKinds = map[string]neutral.ErrorKind{
	"INVALID_ARGUMENT": neutral.ErrInvalidRequest, "FAILED_PRECONDITION": neutral.ErrInvalidRequest,
	"OUT_OF_RANGE": neutral.ErrInvalidRequest, "UNAUTHENTICATED": neutral.ErrAuthentication,
	"PERMISSION_DENIED": neutral.ErrPermission, "NOT_FOUND": neutral.ErrNotFound,
	"RESOURCE_EXHAUSTED": neutral.ErrRateLimit, "INTERNAL": neutral.ErrServer,
	"UNAVAILABLE": neutral.ErrOverloaded, "DEADLINE_EXCEEDED": neutral.ErrTimeout, "CANCELLED": neutral.ErrOther,
}

// kindStatus is the status name and HTTP code written for an error of another API.
var kindStatus = map[neutral.ErrorKind]struct {
	name string
	code int
}{
	neutral.ErrInvalidRequest: {"INVALID_ARGUMENT", 400}, neutral.ErrAuthentication: {"UNAUTHENTICATED", 401},
	neutral.ErrPermission: {"PERMISSION_DENIED", 403}, neutral.ErrNotFound: {"NOT_FOUND", 404},
	neutral.ErrTooLarge: {"INVALID_ARGUMENT", 400}, neutral.ErrRateLimit: {"RESOURCE_EXHAUSTED", 429},
	neutral.ErrOverloaded: {"UNAVAILABLE", 503}, neutral.ErrServer: {"INTERNAL", 500},
	neutral.ErrTimeout: {"DEADLINE_EXCEEDED", 504}, neutral.ErrOther: {"UNKNOWN", 500},
	neutral.ErrPayment: {"RESOURCE_EXHAUSTED", 402},
}

type wireError struct {
	Code    int               `json:"code"`
	Message string            `json:"message"`
	Status  string            `json:"status"`
	Details []json.RawMessage `json:"details,omitempty"`
}

// Error details, as the google.rpc error model defines them (https://cloud.google.com/apis/design/errors,
// google/rpc/error_details.proto; checked 2026-11-22): ErrorInfo carries a machine-readable reason in a
// domain, RetryInfo the delay before a retry (retryDelay, a protobuf Duration in JSON: "35s"), QuotaFailure
// "how a quota check failed" (its violations name the subject the quota is enforced on, the quota's metric
// and id). The standard reasons of the googleapis.com domain (google/api/error_reason.proto, checked
// 2026-11-22) include RATE_LIMIT_EXCEEDED ("not enough rate quota for the consumer") and
// RESOURCE_QUOTA_EXCEEDED ("not enough resource quota for the consumer").
//
// The Gemini API's error reference (https://aistudio.google.com/docs/api-errors?generate-content=true,
// checked 2026-11-22) lists 402 RESOURCE_EXHAUSTED for a depleted Prepay credit balance and 429
// RESOURCE_EXHAUSTED for a rate limit exceeded (RPM, TPM, RPD or spend-based), applied per project
// (https://aistudio.google.com/docs/rate-limits). A 429 is read finer only from its details: a
// QuotaFailure, or an ErrorInfo of either reason above, is a limit of the caller's own project
// (RateLimitAccount); RESOURCE_QUOTA_EXCEEDED is a quota used up (ReasonQuotaExhausted). A 429 without
// them has no source: the reference names no detail for shared capacity (503 UNAVAILABLE is overload).
//
// The reference gives no structured signal for an input over the context window or an input the model
// does not take (both are a 400 INVALID_ARGUMENT, its message the only difference, which the reference
// does not document), so neither is classified; no message text is read.
const (
	errorInfo    = "type.googleapis.com/google.rpc.ErrorInfo"
	retryInfo    = "type.googleapis.com/google.rpc.RetryInfo"
	quotaFailure = "type.googleapis.com/google.rpc.QuotaFailure"
	// googleapis is the domain of the standard reasons (google/api/error_reason.proto).
	googleapis = "googleapis.com"
)

// errorDetails is what an error's details say, read in one pass over them.
type errorDetails struct {
	reason, domain string        // the first ErrorInfo's
	retry          time.Duration // RetryInfo's delay; zero when none
	quota          bool          // a QuotaFailure is among them
}

func readDetails(details []json.RawMessage) errorDetails {
	var out errorDetails
	for _, d := range details {
		var i struct {
			Type       string `json:"@type"`
			Reason     string `json:"reason"`
			Domain     string `json:"domain"`
			RetryDelay string `json:"retryDelay"`
		}
		if json.Unmarshal(d, &i) != nil {
			continue
		}
		switch i.Type {
		case errorInfo:
			if out.reason == "" && i.Reason != "" {
				out.reason, out.domain = i.Reason, i.Domain
			}
		case retryInfo:
			if v, err := time.ParseDuration(i.RetryDelay); err == nil && v > 0 && out.retry == 0 {
				out.retry = v
			}
		case quotaFailure:
			out.quota = true
		}
	}
	return out
}

// classifyRateLimit reads a 429's details (see above).
func classifyRateLimit(e *neutral.Error, d errorDetails) {
	standard := d.domain == googleapis
	switch {
	case standard && d.reason == "RESOURCE_QUOTA_EXCEEDED":
		e.Reason, e.RateLimitSource = neutral.ReasonQuotaExhausted, neutral.RateLimitAccount
	case standard && d.reason == "RATE_LIMIT_EXCEEDED", d.quota:
		e.RateLimitSource = neutral.RateLimitAccount
	}
}

// DecodeError reads a Gemini API error body ({"error": {code, message, status, details}}, or a list of
// them as a stream's JSON array may carry) as the error of the dialect named origin: Type is the gRPC
// status name, Code the ErrorInfo reason where the details give one, the other members kept.
func DecodeError(origin string, status int, body []byte) *neutral.Error {
	var w struct {
		Error json.RawMessage `json:"error"`
	}
	e := &neutral.Error{Status: status, Origin: origin}
	var we wireError
	ok := json.Unmarshal(body, &w) == nil && json.Unmarshal(w.Error, &we) == nil && (we.Status != "" || we.Message != "")
	if !ok {
		var list []struct {
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(body, &list) == nil && len(list) > 0 && json.Unmarshal(list[0].Error, &we) == nil {
			w.Error, ok = list[0].Error, true
		}
	}
	if ok {
		// Type is the gRPC status name, Code the ErrorInfo reason when the details give one
		d := readDetails(we.Details)
		e.Type, e.Message, e.Code = we.Status, we.Message, d.reason
		wire.KeepMembers(e, w.Error, "", "code", "message", "status")
		if e.Status == 0 {
			e.Status = we.Code
		}
		if k, found := statusKinds[we.Status]; found {
			e.Kind = k
		}
		if we.Status == "RESOURCE_EXHAUSTED" && e.Status != 0 && e.Status != 429 {
			e.Kind = "" // a depleted balance (402), not a rate limit
		}
		e.RetryAfter = d.retry
		if e.Kind == neutral.ErrRateLimit {
			classifyRateLimit(e, d)
		}
	} else {
		e.Message = string(body)
	}
	if e.Kind == "" {
		e.Kind = wire.KindOfStatus(e.Status)
	}
	if e.Status == 402 {
		e.Reason = neutral.ReasonInsufficientBalance
	}
	return e
}

// EncodeError writes an error as the dialect named origin writes it: the status and the body. An error
// read on that dialect keeps its own status name, code and members.
func EncodeError(origin string, e *neutral.Error) (int, []byte) {
	ks, ok := kindStatus[e.Kind]
	if !ok {
		ks = kindStatus[neutral.ErrOther]
	}
	name, status := ks.name, ks.code
	if e.Origin == origin {
		if e.Type != "" {
			name = e.Type
		}
		if e.Status != 0 {
			status = e.Status
		}
	}
	obj := map[string]any{"code": status, "message": e.Message, "status": name}
	kept := wire.KeptMembers(e, origin, "")
	if _, has := kept["details"]; !has && e.Origin == origin && e.Code != "" {
		obj["details"] = []any{map[string]string{"@type": errorInfo, "reason": e.Code, "domain": "googleapis.com"}}
	}
	b, _ := json.Marshal(map[string]any{"error": wire.Merge(obj, kept)})
	return status, b
}
