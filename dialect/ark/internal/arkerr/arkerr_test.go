package arkerr

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// instructionsError is assembled from Ark's error-code table (https://docs.volcengine.com/docs/zh/ark/error-codes.md,
// checked 2026-11-18): the 400 BadRequest InvalidParameter row on instructions with caching, whose error.param
// names the parameter, in the error body every Ark inference API returns.
const instructionsError = `{"error": {"code": "InvalidParameter", "message": "The parameter ` + "`instructions`" + ` specified in the request are not valid: caching is not supported for instructions. Request id: {id}.", "param": "instructions", "type": "BadRequest"}}`

func TestParamRoundTrip(t *testing.T) {
	e := Decode("ark.x", wire.JSONError(400, []byte(instructionsError)))
	if e.Param != "instructions" || e.Code != "InvalidParameter" || e.Type != "BadRequest" {
		t.Fatalf("decoded %+v", e)
	}
	if w := Encode("ark.x", e); w.Status != 400 || !wirejson.Equal(w.Body, []byte(instructionsError)) {
		t.Errorf("encoded %d %s", w.Status, w.Body)
	}
	if w := Encode("ark.y", e); Decode("ark.y", w).Param != "" {
		t.Errorf("another dialect's param written: %s", w.Body)
	}
}

// Codes of https://docs.volcengine.com/docs/zh/ark/error-codes.md (checked 2026-11-20), each with the HTTP
// status and type of its row, read as an error response and as a task's error object.
func TestReasons(t *testing.T) {
	for _, c := range []struct {
		status    int
		typ, code string
		kind      neutral.ErrorKind
		reason    neutral.ErrorReason
		category  string
		source    neutral.RateLimitSource
	}{
		{400, "BadRequest", "SensitiveContentDetected.Violence", neutral.ErrInvalidRequest, neutral.ReasonModeration, "SensitiveContentDetected.Violence", ""},
		{400, "BadRequest", "InputImageSensitiveContentDetected", neutral.ErrInvalidRequest, neutral.ReasonModeration, "InputImageSensitiveContentDetected", ""},
		{400, "BadRequest", "OutputVideoSensitiveContentDetected.PolicyViolation", neutral.ErrInvalidRequest, neutral.ReasonModeration, "OutputVideoSensitiveContentDetected.PolicyViolation", ""},
		{400, "BadRequest", "OutputImageSensitiveContentDetected.DeepFake", neutral.ErrInvalidRequest, neutral.ReasonModeration, "OutputImageSensitiveContentDetected.DeepFake", ""},
		{400, "BadRequest", "InputTextRiskDetection", neutral.ErrInvalidRequest, neutral.ReasonModeration, "InputTextRiskDetection", ""},
		{400, "BadRequest", "OutofContextError", neutral.ErrInvalidRequest, neutral.ReasonContextLength, "", ""},
		{400, "BadRequest", "InvalidArgumentError", neutral.ErrInvalidRequest, neutral.ReasonInvalidMessages, "", ""},
		{400, "BadRequest", "InvalidArgumentError.UnknownRole", neutral.ErrInvalidRequest, "", "", ""},
		{403, "Forbidden", "AccountOverdueError", neutral.ErrPayment, neutral.ReasonInsufficientBalance, "", ""},
		{403, "Forbidden", "OperationDenied.ServiceOverdue", neutral.ErrPayment, neutral.ReasonInsufficientBalance, "", ""},
		{429, "TooManyRequests", "AccountQuotaExceeded", neutral.ErrRateLimit, neutral.ReasonQuotaExhausted, "", ""},
		{429, "TooManyRequests", "ModelAccountTpdRateLimitExceeded", neutral.ErrRateLimit, neutral.ReasonQuotaExhausted, "", ""},
		{429, "TooManyRequests", "SetLimitExceeded", neutral.ErrRateLimit, neutral.ReasonQuotaExhausted, "", ""},
		{429, "TooManyRequests", "QuotaExceeded.AgentPlanQuotaExceeded", neutral.ErrRateLimit, neutral.ReasonQuotaExhausted, "", ""},
		{429, "TooManyRequests", "QuotaExceeded", neutral.ErrRateLimit, "", "", ""},
		{429, "TooManyRequests", "RateLimitExceeded.EndpointRPMExceeded", neutral.ErrRateLimit, "", "", neutral.RateLimitAccount},
		{429, "TooManyRequests", "ModelAccountIpmRateLimitExceeded", neutral.ErrRateLimit, "", "", neutral.RateLimitAccount},
		{429, "TooManyRequests", "ModelAccountConcurrentRequestsLimitExceeded", neutral.ErrRateLimit, "", "", neutral.RateLimitAccount},
		{429, "TooManyRequests", "APIAccountRpmRateLimitExceeded", neutral.ErrRateLimit, "", "", neutral.RateLimitAccount},
		{429, "TooManyRequests", "ServerOverloaded", neutral.ErrRateLimit, "", "", neutral.RateLimitUpstream},
		{429, "TooManyRequests", "RequestBurstTooFast", neutral.ErrRateLimit, "", "", ""},
	} {
		body := `{"error":{"code":"` + c.code + `","message":"m","param":"","type":"` + c.typ + `"}}`
		e := Decode("ark.x", wire.JSONError(c.status, []byte(body)))
		if e.Kind != c.kind || e.Reason != c.reason || e.Category != c.category || e.RateLimitSource != c.source {
			t.Errorf("%s: %+v", c.code, e)
		}
		// a task's error object has no status; its reason is the same
		if j := Job("ark.x", []byte(`{"code":"`+c.code+`","message":"m"}`)); j.Reason != c.reason || j.RateLimitSource != c.source {
			t.Errorf("job %s: %+v", c.code, j)
		}
	}
	if Job("ark.x", nil) != nil || Job("ark.x", []byte("null")) != nil {
		t.Error("no error object")
	}
}
