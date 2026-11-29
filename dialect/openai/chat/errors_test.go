package chat

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// stream_error_openrouter.sse is the mid-stream error chunk of
// https://openrouter.ai/docs/api_reference/errors-and-debugging (checked 2026-11-19): its code is the HTTP
// status the error stands for.
func TestStreamErrorChunk(t *testing.T) {
	b, err := os.ReadFile("testdata/stream_error_openrouter.sse")
	if err != nil {
		t.Fatal(err)
	}
	d := codec{}.NewEventDecoder(strings.NewReader(string(b)), wire.StreamContext{})
	var got *neutral.Error
	for {
		e, err := d.Next()
		if err != nil {
			if err != io.EOF && !strings.Contains(err.Error(), "truncated") {
				t.Fatal(err)
			}
			break
		}
		if e.Type == neutral.EventError {
			got = e.Error
		}
	}
	if got == nil || got.Kind != neutral.ErrRateLimit || got.Status != 429 {
		t.Fatalf("%+v", got)
	}
	jsontest.Same(t, "error", []byte(`{"error":{"code":429,"message":"Rate limit exceeded","type":"rate_limit_error","param":null,`+
		`"metadata":{"error_type":"rate_limit_exceeded"}}}`), errorBody(got))
}

// A 402 in the OpenAI-compatible shape (an assembled body; DeepSeek documents 402 Insufficient Balance,
// https://api-docs.deepseek.com/quick_start/error_codes) is a payment error.
func TestPaymentStatus(t *testing.T) {
	e := codec{}.DecodeError(wire.JSONError(402, []byte(`{"error":{"message":"Insufficient Balance","type":"unknown_error","param":null,"code":"invalid_request_error"}}`)))
	if e.Kind != neutral.ErrPayment {
		t.Errorf("%+v", e)
	}
}
