package generatecontent

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// error_retry.json is a 429 in the google.rpc error model (https://cloud.google.com/apis/design/errors,
// checked 2026-11-19), with the QuotaFailure and RetryInfo details google/rpc/error_details.proto defines.
func TestErrorRetryInfo(t *testing.T) {
	body, err := os.ReadFile("testdata/error_retry.json")
	if err != nil {
		t.Fatal(err)
	}
	e := codec{}.DecodeError(wire.JSONError(429, body))
	if e.Kind != neutral.ErrRateLimit || e.RetryAfter != 35*time.Second || e.Type != "RESOURCE_EXHAUSTED" {
		t.Errorf("%+v", e)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 429 {
		t.Error(w.Status)
	}
	jsontest.Same(t, "error", body, w.Body) // the details come back as they came
}

// A 402 is a depleted Prepay balance (https://ai.google.dev/gemini-api/docs/billing, checked 2026-11-19).
func TestErrorPayment(t *testing.T) {
	body := []byte(`{"error":{"code":402,"message":"m","status":"RESOURCE_EXHAUSTED"}}`)
	e := codec{}.DecodeError(wire.JSONError(402, body))
	if e.Kind != neutral.ErrPayment || e.Reason != neutral.ReasonInsufficientBalance {
		t.Errorf("%+v", e)
	}
	if w := (codec{}).EncodeError(&neutral.Error{Kind: neutral.ErrPayment, Message: "m"}); w.Status != 402 {
		t.Error(w.Status)
	}
}

// A 429 is read finer from its details only (google/rpc/error_details.proto and the googleapis.com
// reasons of google/api/error_reason.proto, checked 2026-11-22): a QuotaFailure, or an ErrorInfo
// RATE_LIMIT_EXCEEDED, is the caller's own project's limit; RESOURCE_QUOTA_EXCEEDED a quota used up. A 429
// with neither has no source; a reason of another domain is not the standard one.
func TestErrorRateLimitDetails(t *testing.T) {
	info := func(reason, domain string) string {
		return `{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"` + reason + `","domain":"` + domain +
			`","metadata":{"service":"generativelanguage.googleapis.com","consumer":"projects/123"}}`
	}
	quota := `{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaMetric":` +
		`"generativelanguage.googleapis.com/generate_content_paid_tier_input_token_count","quotaId":"q"}]}`
	for _, c := range []struct {
		name, details string
		reason        neutral.ErrorReason
		source        neutral.RateLimitSource
	}{
		{"quota failure", quota, "", neutral.RateLimitAccount},
		{"rate limit exceeded", info("RATE_LIMIT_EXCEEDED", "googleapis.com"), "", neutral.RateLimitAccount},
		{"resource quota exceeded", info("RESOURCE_QUOTA_EXCEEDED", "googleapis.com"), neutral.ReasonQuotaExhausted, neutral.RateLimitAccount},
		{"another domain", info("RATE_LIMIT_EXCEEDED", "example.com"), "", ""},
		{"no details", "", "", ""},
	} {
		body := []byte(`{"error":{"code":429,"message":"m","status":"RESOURCE_EXHAUSTED","details":[` + c.details + `]}}`)
		e := codec{}.DecodeError(wire.JSONError(429, body))
		if e.Kind != neutral.ErrRateLimit || e.Reason != c.reason || e.RateLimitSource != c.source {
			t.Errorf("%s: kind %s reason %q source %q", c.name, e.Kind, e.Reason, e.RateLimitSource)
		}
		// the same error as a stream's chunk reads alike
		ev := dialecttest.Events(t, codec_(t), bytes.NewReader([]byte("data: "+string(body)+"\n\n")))
		if n := len(ev); n == 0 || ev[n-1].Error == nil || ev[n-1].Error.RateLimitSource != c.source || ev[n-1].Error.Reason != c.reason {
			t.Errorf("%s: stream %+v", c.name, ev)
		}
	}
	// error_retry.json carries a QuotaFailure
	body, _ := os.ReadFile("testdata/error_retry.json")
	if e := (codec{}).DecodeError(wire.JSONError(429, body)); e.RateLimitSource != neutral.RateLimitAccount {
		t.Errorf("error_retry.json: %+v", e)
	}
}

// The error reference (https://aistudio.google.com/docs/api-errors?generate-content=true, checked
// 2026-11-22) gives no structured signal for an input over the context window or an unsupported input:
// both are a plain 400 INVALID_ARGUMENT, and no message text is read.
func TestErrorInvalidArgumentUnclassified(t *testing.T) {
	body := []byte(`{"error":{"code":400,"message":"The input token count exceeds the maximum number of tokens allowed.","status":"INVALID_ARGUMENT"}}`)
	e := codec{}.DecodeError(wire.JSONError(400, body))
	if e.Kind != neutral.ErrInvalidRequest || e.Reason != "" {
		t.Errorf("%+v", e)
	}
}
