package apierror

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/neutral"
)

// Codes of other publishers that write this shape, read by any dialect that reads it (checked 2026-11-27):
//   - OpenAI: the error-codes guide's billing type insufficient_quota, the cybersecurity checks' cyber_policy;
//   - Azure OpenAI: the content-filter page's "Inappropriate input prompt" response, copied as shown;
//   - Codex (github.com/openai/codex codex-rs/codex-api/src/api_bridge.rs): a 429 with error.type
//     usage_limit_reached and error.resets_at in Unix seconds, assembled from its UsageErrorBody;
//   - new-api and one-api: bodies their ToOpenAIError and ErrorWrapper write, with the codes and statuses
//     their sources raise them with;
//   - Ark: its error-code table's codes, sent on the chat API (served under the OpenAI dialects).
func TestPublisherCodes(t *testing.T) {
	resets := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	for _, c := range []struct {
		name     string
		status   int
		body     string
		kind     neutral.ErrorKind
		reason   neutral.ErrorReason
		category string
		source   neutral.RateLimitSource
		relayed  bool
	}{
		{"openai billing", 429, `{"error":{"message":"m","type":"insufficient_quota","param":null,"code":null}}`, neutral.ErrPayment, "", "", "", false},
		{"openai spend limit", 429, `{"error":{"message":"m","type":"insufficient_quota","param":null,"code":"project_spend_limit_exceeded"}}`, neutral.ErrPayment, neutral.ReasonQuotaExhausted, "", "", false},
		{"openai cyber", 400, `{"error":{"message":"m","type":"invalid_request_error","param":null,"code":"cyber_policy"}}`, neutral.ErrInvalidRequest, neutral.ReasonModeration, "cyber_policy", "", false},
		{"azure prompt", 400, `{"error":{"message":"The response was filtered","type":null,"param":"prompt","code":"content_filter","status":400}}`, neutral.ErrInvalidRequest, neutral.ReasonModeration, "content_filter", "", false},
		{"codex usage limit", 429, `{"error":{"type":"usage_limit_reached","message":"m","plan_type":"plus","resets_at":` + resets + `}}`, neutral.ErrRateLimit, neutral.ReasonQuotaExhausted, "", "", false},
		{"new-api user quota", 403, `{"error":{"message":"m (request id: r1)","type":"new_api_error","param":"","code":"insufficient_user_quota"}}`, neutral.ErrPayment, neutral.ReasonInsufficientBalance, "", "", false},
		{"new-api key quota", 403, `{"error":{"message":"m","type":"new_api_error","param":"","code":"pre_consume_token_quota_failed"}}`, neutral.ErrPayment, neutral.ReasonInsufficientBalance, "", "", false},
		{"model not found", 404, `{"error":{"message":"m","type":"invalid_request_error","param":null,"code":"model_not_found"}}`, neutral.ErrNotFound, neutral.ReasonModelUnavailable, "", "", false},
		{"new-api no channel", 503, `{"error":{"message":"m","type":"new_api_error","param":"","code":"model_not_found"}}`, neutral.ErrOverloaded, neutral.ReasonModelUnavailable, "", "", false},
		{"new-api gemini block", 400, `{"error":{"message":"request blocked by Gemini API: SAFETY","type":"new_api_error","param":"","code":"prompt_blocked"}}`, neutral.ErrInvalidRequest, neutral.ReasonModeration, "prompt_blocked", "", false},
		{"new-api sensitive words", 400, `{"error":{"message":"m","type":"new_api_error","param":"","code":"sensitive_words_detected"}}`, neutral.ErrInvalidRequest, neutral.ReasonModeration, "sensitive_words_detected", "", false},
		{"new-api upstream status", 401, `{"error":{"message":"","type":"bad_response_status_code","param":"","code":"bad_response_status_code"}}`, neutral.ErrAuthentication, "", "", "", true},
		{"new-api upstream with its source", 429, `{"error":{"code":"ModelAccountTpmRateLimitExceeded","message":"m","param":"","type":"upstream_error"}}`, neutral.ErrRateLimit, "", "", neutral.RateLimitAccount, true},
		{"new-api upstream untyped", 429, `{"error":{"message":"slow down","type":"upstream_error","param":"","code":"unknown_error"}}`, neutral.ErrRateLimit, "", "", neutral.RateLimitUpstream, true},
		{"one-api upstream status", 502, `{"error":{"message":"bad response status code 502","type":"upstream_error","param":"502","code":"bad_response_status_code"}}`, neutral.ErrServer, "", "", "", true},
		{"ark chat moderation", 400, `{"error":{"code":"InputTextSensitiveContentDetected","message":"m","param":"","type":"BadRequest"}}`, neutral.ErrInvalidRequest, neutral.ReasonModeration, "InputTextSensitiveContentDetected", "", false},
		{"ark chat rate", 429, `{"error":{"code":"ModelAccountTpmRateLimitExceeded","message":"m","param":"","type":"TooManyRequests"}}`, neutral.ErrRateLimit, "", "", neutral.RateLimitAccount, false},
		{"ark event invalid", 0, `{"error":{"code":"InvalidParameter.UnsupportedParameter","message":"m","param":"x","type":"BadRequest"}}`, neutral.ErrInvalidRequest, "", "", "", false},
	} {
		e := DecodeResponse("openai.chat_completions", &wire.Response{Status: c.status, Headers: http.Header{}, Body: []byte(c.body)})
		if e.Kind != c.kind || e.Reason != c.reason || e.Category != c.category || e.RateLimitSource != c.source || e.Relayed != c.relayed {
			t.Errorf("%s: %+v", c.name, e)
		}
		if c.name == "codex usage limit" && (e.RetryAfter < 59*time.Minute || e.RetryAfter > time.Hour) {
			t.Errorf("%s: retry after %v", c.name, e.RetryAfter)
		}
	}
	// a Retry-After header wins over the body's reset
	h := http.Header{"Retry-After": {"5"}}
	body := `{"error":{"type":"usage_limit_reached","message":"m","resets_at":` + resets + `}}`
	if e := DecodeResponse("x", &wire.Response{Status: 429, Headers: h, Body: []byte(body)}); e.RetryAfter != 5*time.Second {
		t.Errorf("retry-after: %v", e.RetryAfter)
	}
	// a billing error with no status (an error event) is payment too
	if e := Event("x", []byte(`{"error":{"message":"m","type":"insufficient_quota","code":null}}`)); e.Kind != neutral.ErrPayment {
		t.Errorf("event: %+v", e)
	}
	// a reset already past asks for no wait
	past := `{"error":{"type":"usage_limit_reached","message":"m","resets_at":1}}`
	if e := Event("x", []byte(past)); e.Reason != neutral.ReasonQuotaExhausted || e.RetryAfter != 0 {
		t.Errorf("past reset: %+v", e)
	}
}
