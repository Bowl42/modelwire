package interactions

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples from https://ai.google.dev/gemini-api/docs/api-errors (checked 2026-11-19): the error response
// format's example and the streaming error event.
func TestErrorCodes(t *testing.T) {
	body, err := os.ReadFile("testdata/error_invalid_tool.json")
	if err != nil {
		t.Fatal(err)
	}
	e := codec{}.DecodeError(wire.JSONError(400, body))
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "invalid_request" {
		t.Errorf("%+v", e)
	}
	jsontest.Same(t, "error", body, codec{}.EncodeError(e).Body)
	for code, want := range map[string]struct {
		kind     neutral.ErrorKind
		reason   neutral.ErrorReason
		category string
	}{
		"payment_required": {neutral.ErrPayment, neutral.ReasonInsufficientBalance, ""},
		"quota_exceeded":   {neutral.ErrRateLimit, neutral.ReasonQuotaExhausted, ""},
		"safety":           {neutral.ErrInvalidRequest, neutral.ReasonModeration, "safety"},
	} {
		status := map[string]int{"payment_required": 402, "quota_exceeded": 429, "safety": 400}[code]
		e := codec{}.DecodeError(wire.JSONError(status, []byte(`{"error":{"code":"`+code+`","message":"m"}}`)))
		if e.Kind != want.kind || e.Reason != want.reason || e.Category != want.category {
			t.Errorf("%s: %+v", code, e)
		}
	}
}

func TestStreamError(t *testing.T) {
	b, err := os.ReadFile("testdata/stream_error.sse")
	if err != nil {
		t.Fatal(err)
	}
	d := codec{}.NewEventDecoder(strings.NewReader(string(b)), wire.StreamContext{})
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
	if got == nil || got.Kind != neutral.ErrNotFound || got.Code != "not_found" {
		t.Errorf("%+v", got)
	}
}
