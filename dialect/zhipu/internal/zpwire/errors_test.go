package zpwire

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Business codes of https://docs.bigmodel.cn/cn/api/api-code (checked 2026-11-19; the rate-limit sources
// 2026-11-20), with their statuses.
func TestErrorReasons(t *testing.T) {
	for _, c := range []struct {
		code   string
		status int
		kind   neutral.ErrorKind
		reason neutral.ErrorReason
		source neutral.RateLimitSource
	}{
		{"1113", 429, neutral.ErrPayment, neutral.ReasonInsufficientBalance, ""},
		{"1261", 400, neutral.ErrTooLarge, neutral.ReasonContextLength, ""},
		{"1301", 400, neutral.ErrInvalidRequest, neutral.ReasonModeration, ""},
		{"1310", 429, neutral.ErrRateLimit, neutral.ReasonQuotaExhausted, ""},
		{"1302", 429, neutral.ErrRateLimit, "", neutral.RateLimitAccount},
		{"1313", 429, neutral.ErrRateLimit, "", neutral.RateLimitAccount},
		{"1305", 429, neutral.ErrOverloaded, "", ""},
	} {
		body := []byte(`{"error":{"code":"` + c.code + `","message":"m"}}`)
		e := Decode("x", c.status, body)
		if e.Kind != c.kind || e.Reason != c.reason || e.RateLimitSource != c.source {
			t.Errorf("%s: %+v", c.code, e)
		}
		w := Encode("x", e)
		if w.Status != c.status {
			t.Errorf("%s: %d", c.code, w.Status)
		}
		jsontest.Same(t, c.code, body, w.Body)
	}
}
