package responses

import (
	"io"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The error event and a failed response's error, with codes of the Responses API reference's
// ResponseError (https://developers.openai.com/api/reference/resources/responses/methods/create, checked
// 2026-11-19).
func TestStreamErrors(t *testing.T) {
	for _, c := range []struct {
		data   string
		kind   neutral.ErrorKind
		reason neutral.ErrorReason
	}{
		{`event: error` + "\n" + `data: {"type":"error","code":"rate_limit_exceeded","message":"m","param":null,"sequence_number":1}`,
			neutral.ErrRateLimit, ""},
		{`event: response.failed` + "\n" + `data: {"type":"response.failed","sequence_number":2,"response":{"id":"resp_1","object":"response","status":"failed","model":"m","output":[],"error":{"code":"failed_to_download_image","message":"m"}}}`,
			neutral.ErrOther, neutral.ReasonMediaFetch},
		// OpenRouter's Responses skin: the native code collapses, the top-level error_type keeps the cause
		// (https://openrouter.ai/docs/api_reference/errors-and-debugging, checked 2026-11-20)
		{`event: response.failed` + "\n" + `data: {"type":"response.failed","sequence_number":2,"response":{"id":"resp_1","object":"response","status":"failed","model":"m","output":[],"error":{"code":"server_error","message":"m"},"error_type":"unsupported_image_format"}}`,
			neutral.ErrServer, neutral.ReasonUnsupportedInput},
	} {
		d := codec{}.NewEventDecoder(strings.NewReader(c.data+"\n\n"), wire.StreamContext{})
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
		if got == nil || got.Kind != c.kind || got.Reason != c.reason {
			t.Errorf("%s: %+v", c.data, got)
		}
	}
}
