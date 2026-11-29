package apierror

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wirejson"
)

// serviceTierError is assembled from OpenAI's error-codes guide
// (https://developers.openai.com/api/docs/guides/error-codes, checked 2026-11-18): a 400
// invalid_request_error with error.param set to service_tier and the message the guide quotes.
const serviceTierError = `{"error": {"message": "Invalid ` + "`service_tier`" + ` argument: The requested service tier is not allowed for this project.", "type": "invalid_request_error", "param": "service_tier", "code": null}}`

// The param an error names comes through decode and back out of encode in the same dialect, and is not
// written for another dialect's error.
func TestParamRoundTrip(t *testing.T) {
	e := decode("x", 400, []byte(serviceTierError))
	if e.Param != "service_tier" || e.Type != "invalid_request_error" {
		t.Fatalf("decoded %+v", e)
	}
	status, body := Encode("x", e)
	if status != 400 || !wirejson.Equal(body, []byte(serviceTierError)) {
		t.Errorf("encoded %d %s", status, body)
	}
	_, body = Encode("y", e)
	if decode("y", 400, body).Param != "" {
		t.Errorf("another dialect's param written: %s", body)
	}
}
