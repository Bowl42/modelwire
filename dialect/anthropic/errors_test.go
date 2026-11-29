package anthropic

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples (checked 2026-11-19): error_not_found.json from https://platform.claude.com/docs/en/api/errors
// ("Error shapes"); error_spend_cap.json from https://platform.claude.com/docs/en/api/rate-limits
// ("Reaching your spend cap"); stream_error.sse from
// https://platform.claude.com/docs/en/build-with-claude/streaming ("Error events"). The messages of the
// unsupported-tool and context-window errors are the ones the errors and context-windows pages quote.
func errorSample(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestErrorRoundTrip(t *testing.T) {
	c := codec{}
	for _, f := range []string{"error_not_found.json", "error_spend_cap.json"} {
		body := errorSample(t, f)
		status := 404
		if strings.Contains(f, "spend") {
			status = 429
		}
		e := c.DecodeError(wire.JSONError(status, body))
		w := c.EncodeError(e)
		if w.Status != status {
			t.Errorf("%s: %d", f, w.Status)
		}
		jsontest.Same(t, f, body, w.Body)
	}
}

func TestErrorClassification(t *testing.T) {
	c := codec{}
	e := c.DecodeError(wire.JSONError(429, errorSample(t, "error_spend_cap.json")))
	if e.Kind != neutral.ErrRateLimit || e.Reason != neutral.ReasonQuotaExhausted {
		t.Errorf("spend cap: %+v", e)
	}
	body := `{"type":"error","error":{"type":"invalid_request_error","message":"'claude-opus-5-5' does not support tool types: computer_20251124. Did you mean one of: computer_toolset_20260801?"}}`
	e = c.DecodeError(wire.JSONError(400, []byte(body)))
	if e.Reason != neutral.ReasonUnsupportedTool || e.Tool != "computer_20251124" {
		t.Errorf("tool: %+v", e)
	}
	body = `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`
	if e := c.DecodeError(wire.JSONError(400, []byte(body))); e.Reason != neutral.ReasonContextLength {
		t.Errorf("context: %+v", e)
	}
	body = `{"type":"error","error":{"type":"billing_error","message":"m"}}`
	if e := c.DecodeError(wire.JSONError(402, []byte(body))); e.Kind != neutral.ErrPayment {
		t.Errorf("billing: %+v", e)
	}
}

// The rate-limit headers of https://platform.claude.com/docs/en/api/rate-limits ("Response headers").
func TestErrorRetry(t *testing.T) {
	body := []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"m"}}`)
	h := http.Header{"Content-Type": {"application/json"}, "Date": {"Wed, 18 Nov 2026 10:00:00 GMT"}, "Anthropic-Ratelimit-Requests-Remaining": {"10"}, "Anthropic-Ratelimit-Requests-Reset": {"2026-11-18T10:00:30Z"}, "Anthropic-Ratelimit-Tokens-Remaining": {"0"}, "Anthropic-Ratelimit-Tokens-Reset": {"2026-11-18T10:00:20Z"}}
	e := codec{}.DecodeError(&wire.Response{Status: 429, Headers: h, Body: body})
	if e.RetryAfter != 20*time.Second {
		t.Errorf("reset: %v", e.RetryAfter)
	}
	h.Set("Retry-After", "7")
	if e := (codec{}).DecodeError(&wire.Response{Status: 429, Headers: h, Body: body}); e.RetryAfter != 7*time.Second {
		t.Errorf("retry-after: %v", e.RetryAfter)
	}
}

func TestStreamErrorEvent(t *testing.T) {
	d := codec{}.NewEventDecoder(strings.NewReader(string(errorSample(t, "stream_error.sse"))), wire.StreamContext{})
	var got *neutral.Error
	for {
		e, err := d.Next()
		if err != nil {
			if err != io.EOF {
				t.Fatal(err)
			}
			break
		}
		if e.Type == neutral.EventError {
			got = e.Error
		}
	}
	if got == nil || got.Kind != neutral.ErrOverloaded || got.Type != "overloaded_error" {
		t.Errorf("%+v", got)
	}
}
