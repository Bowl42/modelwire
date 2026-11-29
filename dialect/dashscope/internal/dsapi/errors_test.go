package dsapi

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Messages and codes of https://help.aliyun.com/zh/model-studio/error-code (checked 2026-11-19): Arrearage
// as the compatible endpoint sends it (the page's example, its Python repr written as JSON), and
// DataInspectionFailed in the native body.
func TestErrorReasons(t *testing.T) {
	compat := []byte(`{"error":{"code":"Arrearage","param":null,"message":"Access denied, please make sure your account is in good standing.","type":"Arrearage"}}`)
	e := DecodeError("x", wire.JSONError(400, compat))
	if e.Kind != neutral.ErrPayment || e.Reason != neutral.ReasonInsufficientBalance {
		t.Errorf("compatible: %+v", e)
	}
	native := []byte(`{"request_id":"5a8e2b4e-0000-0000-0000-000000000000","code":"DataInspectionFailed","message":"Input data may contain inappropriate content."}`)
	e = DecodeError("x", wire.JSONError(400, native))
	if e.Kind != neutral.ErrInvalidRequest || e.Reason != neutral.ReasonModeration {
		t.Errorf("native: %+v", e)
	}
	jsontest.Same(t, "native", native, EncodeError("x", e).Body)
	e = DecodeError("x", wire.JSONError(400, []byte(`{"request_id":"r","code":"InvalidURL.Timeout","message":"m","extra_info":{"a":1}}`)))
	if e.Reason != neutral.ReasonMediaFetch {
		t.Errorf("media: %+v", e)
	}
	jsontest.Same(t, "kept", []byte(`{"request_id":"r","code":"InvalidURL.Timeout","message":"m","extra_info":{"a":1}}`), EncodeError("x", e).Body)
}

// Codes of https://help.aliyun.com/zh/model-studio/error-code and the rate-limit page
// https://help.aliyun.com/zh/model-studio/rate-limit (checked 2026-11-20), as a task's output code and in
// the native error body.
func TestCodeReasons(t *testing.T) {
	for _, c := range []struct {
		code   string
		reason neutral.ErrorReason
		source neutral.RateLimitSource
	}{
		{"InvalidParameter.DataInspection", neutral.ReasonMediaFetch, ""},
		{"CustomRoleBlocked", neutral.ReasonModeration, ""},
		{"InvalidFile.Format", neutral.ReasonUnsupportedInput, ""},
		{"InvalidImageFormat", neutral.ReasonUnsupportedInput, ""},
		{"InvalidImage.FileFormat", neutral.ReasonUnsupportedInput, ""},
		{"BadRequest.UnsupportedFileFormat", neutral.ReasonUnsupportedInput, ""},
		{"AllocationQuota.FreeTierOnly", neutral.ReasonQuotaExhausted, ""},
		{"Throttling.AllocationQuota", "", ""},
		{"insufficient_quota", "", ""},
		{"Throttling.RateQuota", "", neutral.RateLimitAccount},
		{"limit_requests", "", neutral.RateLimitAccount},
		{"Throttling.BurstRate", "", ""},
	} {
		if e := JobError("x", c.code, "m"); e.Reason != c.reason || e.RateLimitSource != c.source {
			t.Errorf("task %s: %+v", c.code, e)
		}
		e := DecodeError("x", wire.JSONError(400, []byte(`{"request_id":"r","code":"`+c.code+`","message":"m"}`)))
		if e.Reason != c.reason || e.RateLimitSource != c.source {
			t.Errorf("%s: %+v", c.code, e)
		}
	}
	// the compatible endpoints' OpenAI shape
	e := DecodeError("x", wire.JSONError(429, []byte(`{"error":{"code":"limit_requests","param":null,"message":"m","type":"limit_requests"}}`)))
	if e.Kind != neutral.ErrRateLimit || e.RateLimitSource != neutral.RateLimitAccount {
		t.Errorf("compatible: %+v", e)
	}
}
