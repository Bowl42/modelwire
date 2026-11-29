package mmwire

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// Codes of https://platform.minimax.io/docs/api-reference/errorcode.md (checked 2026-11-19; the
// rate-limit sources with https://platform.minimax.io/docs/guides/rate-limits.md, checked 2026-11-20), in
// the base_resp of a 200 response and in the newer endpoints' typed body.
func TestErrorReasons(t *testing.T) {
	for code, want := range map[string]struct {
		kind   neutral.ErrorKind
		reason neutral.ErrorReason
		source neutral.RateLimitSource
	}{
		"1008": {neutral.ErrPayment, neutral.ReasonInsufficientBalance, ""},
		"1026": {neutral.ErrInvalidRequest, neutral.ReasonModeration, ""},
		"2056": {neutral.ErrRateLimit, neutral.ReasonQuotaExhausted, ""},
		"1002": {neutral.ErrRateLimit, "", neutral.RateLimitAccount},
		"1045": {neutral.ErrRateLimit, "", neutral.RateLimitAccount},
		"2062": {neutral.ErrRateLimit, "", neutral.RateLimitAccount},
		"2045": {neutral.ErrRateLimit, "", ""},
	} {
		e := Decode("x", 200, []byte(`{"base_resp":{"status_code":`+code+`,"status_msg":"m"}}`))
		if e.Kind != want.kind || e.Reason != want.reason || e.RateLimitSource != want.source {
			t.Errorf("%s: %+v", code, e)
		}
	}
	e := Decode("x", 402, []byte(`{"type":"error","error":{"type":"insufficient_balance_error","message":"insufficient balance (1008)","http_code":"402"}}`))
	if e.Kind != neutral.ErrPayment || e.Reason != neutral.ReasonInsufficientBalance || e.Code != "1008" {
		t.Errorf("typed: %+v", e)
	}
}
