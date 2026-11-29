package apierror

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples (checked 2026-11-19, the last four 2026-11-20):
//   - openai_moderation_blocked.json: https://developers.openai.com/api/docs/guides/image-generation
//     ("Handling blocked requests and other errors").
//   - openrouter_budget.json, openrouter_guardrail.json, openrouter_provider_error.json:
//     https://openrouter.ai/docs/api_reference/errors-and-debugging, copied as shown.
//   - openrouter_moderation.json: assembled from the ModerationErrorMetadata type of the same page (403,
//     metadata reasons, flagged_input, provider_name, model_slug); openrouter_context_length.json from its
//     typed-error table (error_type context_length_exceeded, 400).
//   - openrouter_in_flight_budget.json, openrouter_rate_limit.json: https://openrouter.ai/docs/api_reference/limits,
//     copied as shown (the in-flight-budget 402; the 429 OpenRouter itself returns, without provider_code);
//     openrouter_credits.json assembled from the same page (metadata reason weight_exceeds_budget with
//     limit_source openrouter_credits).
//   - openrouter_unsupported_image.json: assembled from the errors page's typed-error table (error_type
//     unsupported_image_format, 400) and its provider metadata (provider_name, provider_code).
//   - fastapi_detail.json, fastapi_validation.json: https://fastapi.tiangolo.com/tutorial/handling-errors/.
func sample(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestClassifyDocumented(t *testing.T) {
	for _, c := range []struct {
		file     string
		status   int
		kind     neutral.ErrorKind
		reason   neutral.ErrorReason
		category string
		source   neutral.RateLimitSource
	}{
		{"openai_moderation_blocked.json", 400, neutral.ErrInvalidRequest, neutral.ReasonModeration, "harassment", ""},
		{"openrouter_budget.json", 403, neutral.ErrPermission, neutral.ReasonQuotaExhausted, "", ""},
		{"openrouter_guardrail.json", 403, neutral.ErrPermission, "", "", ""},
		{"openrouter_provider_error.json", 429, neutral.ErrRateLimit, "", "", neutral.RateLimitUpstream},
		{"openrouter_rate_limit.json", 429, neutral.ErrRateLimit, "", "", ""},
		{"openrouter_context_length.json", 400, neutral.ErrInvalidRequest, neutral.ReasonContextLength, "", ""},
		{"openrouter_moderation.json", 403, neutral.ErrPermission, neutral.ReasonModeration, "violence", ""},
		{"openrouter_in_flight_budget.json", 402, neutral.ErrPayment, "", "", ""},
		{"openrouter_credits.json", 402, neutral.ErrPayment, neutral.ReasonInsufficientBalance, "", ""},
		{"openrouter_unsupported_image.json", 400, neutral.ErrInvalidRequest, neutral.ReasonUnsupportedInput, "", ""},
		{"fastapi_detail.json", 404, neutral.ErrNotFound, "", "", ""},
		{"fastapi_validation.json", 422, neutral.ErrInvalidRequest, "", "", ""},
	} {
		body := sample(t, c.file)
		e := decode("x", c.status, body)
		if e.Kind != c.kind || e.Reason != c.reason || e.Category != c.category || e.RateLimitSource != c.source {
			t.Errorf("%s: %+v", c.file, e)
		}
		// everything comes back for the same origin
		status, out := EncodeNumeric("x", e)
		if c.file[:6] == "openai" || c.file[:7] == "fastapi" {
			status, out = Encode("x", e)
		}
		if c.file[:10] == "openrouter" && (status != c.status || !wirejson.Equal(out, body)) {
			t.Errorf("%s: round trip %d %s", c.file, status, out)
		}
	}
}

func TestOpenAIRoundTripKeepsMembers(t *testing.T) {
	body := sample(t, "openai_moderation_blocked.json")
	e := decode("x", 400, body)
	_, out := Encode("x", e)
	want := `{"error":{"type":"image_generation_user_error","code":"moderation_blocked","message":"","param":null,` +
		`"moderation_details":{"moderation_stage":"input","categories":["harassment"]}}}`
	if !wirejson.Equal(out, []byte(want)) {
		t.Errorf("%s", out)
	}
	// another dialect's members are not written
	if _, out := Encode("y", e); wirejson.Equal(out, []byte(want)) {
		t.Errorf("foreign members written: %s", out)
	}
}

func TestFastAPIDetail(t *testing.T) {
	if e := decode("x", 404, sample(t, "fastapi_detail.json")); e.Message != "Item not found" {
		t.Errorf("%+v", e)
	}
	e := decode("x", 422, sample(t, "fastapi_validation.json"))
	if e.Message == "" || e.Extra.Of("x")[wire.BodyMember+"detail"] == nil {
		t.Errorf("%+v", e)
	}
}

// The headers of a rate-limited response, with the example values of
// https://developers.openai.com/api/docs/guides/rate-limits (checked 2026-11-19).
func TestRetryHeaders(t *testing.T) {
	body := []byte(`{"error":{"message":"Rate limit reached for requests","type":"requests","param":null,"code":"rate_limit_exceeded"}}`)
	h := http.Header{"X-Ratelimit-Remaining-Requests": {"0"}, "X-Ratelimit-Reset-Requests": {"1s"}, "X-Ratelimit-Remaining-Tokens": {"149984"}, "X-Ratelimit-Reset-Tokens": {"6m0s"}}
	e := DecodeResponse("x", &wire.Response{Status: 429, Headers: h, Body: body})
	if e.RetryAfter != time.Second {
		t.Errorf("reset: %v", e.RetryAfter)
	}
	h.Set("Retry-After", "56")
	if e := DecodeResponse("x", &wire.Response{Status: 429, Headers: h, Body: body}); e.RetryAfter != 56*time.Second {
		t.Errorf("retry-after: %v", e.RetryAfter)
	}
}

// Codes of the error-codes guide and the Responses API's ResponseError.
func TestOpenAICodes(t *testing.T) {
	for code, want := range map[string]neutral.ErrorReason{
		"credit_balance_exhausted": neutral.ReasonInsufficientBalance, "project_spend_limit_exceeded": neutral.ReasonQuotaExhausted,
		"failed_to_download_image": neutral.ReasonMediaFetch, "image_content_policy_violation": neutral.ReasonModeration,
		"unsupported_image_media_type": neutral.ReasonUnsupportedInput, "server_error": "",
	} {
		e := Job("x", []byte(`{"code":"`+code+`","message":"m"}`))
		if e.Reason != want {
			t.Errorf("%s: %+v", code, e)
		}
		if code == "credit_balance_exhausted" && e.Kind != neutral.ErrPayment {
			t.Errorf("%s: %s", code, e.Kind)
		}
	}
}

// The upstream's identity in OpenRouter's error metadata (provider_name, provider_code, model_slug) stays
// reachable in Extra, and the same body comes back for the same origin
// (https://openrouter.ai/docs/api_reference/errors-and-debugging, checked 2026-11-20).
func TestOpenRouterMetadataKept(t *testing.T) {
	for _, file := range []string{"openrouter_moderation.json", "openrouter_unsupported_image.json"} {
		e := decode("x", 400, sample(t, file))
		var meta struct {
			ProviderName string `json:"provider_name"`
		}
		if err := json.Unmarshal(e.Extra.Of("x")["metadata"], &meta); err != nil || meta.ProviderName == "" {
			t.Errorf("%s: metadata %s", file, e.Extra.Of("x")["metadata"])
		}
	}
	// a mid-stream error object keeps it as well
	e := Object("x", 429, []byte(`{"code":429,"message":"m","metadata":{"error_type":"rate_limit_exceeded","provider_code":"rate_limited","provider_name":"OpenAI"}}`))
	if e.RateLimitSource != neutral.RateLimitUpstream || !strings.Contains(string(e.Extra.Of("x")["metadata"]), `"provider_name":"OpenAI"`) {
		t.Errorf("%+v", e)
	}
}
