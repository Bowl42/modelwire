package responses

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
)

// serviceTierError is assembled from OpenAI's error-codes guide
// (https://developers.openai.com/api/docs/guides/error-codes, checked 2026-11-18): a 400
// invalid_request_error with error.param set to service_tier and the message the guide quotes.
const serviceTierError = `{"error": {"message": "Invalid ` + "`service_tier`" + ` argument: The requested service tier is not allowed for this project.", "type": "invalid_request_error", "param": "service_tier", "code": null}}`

func TestErrorParam(t *testing.T) {
	e := codec{}.DecodeError(wire.JSONError(400, []byte(serviceTierError)))
	if e.Param != "service_tier" {
		t.Fatalf("decoded %+v", e)
	}
	if w := (codec{}).EncodeError(e); w.Status != 400 || !wirejson.Equal(w.Body, []byte(serviceTierError)) {
		t.Errorf("encoded %d %s", w.Status, w.Body)
	}
}
