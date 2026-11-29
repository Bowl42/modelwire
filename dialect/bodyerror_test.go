package dialect_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
)

// A 2xx body that is not the dialect's answer comes back with the error, for the caller to read as
// something else (an error object sent with a 2xx status).
func TestBodyErrorKeepsTheBody(t *testing.T) {
	const body = `{"error":{"message":"bad model","type":"invalid_request_error"}}`
	_, err := chat.Completions.ScanResponse([]byte(body))
	var be *dialect.BodyError
	if !errors.As(err, &be) || !errors.Is(err, dialect.ErrNotDialectBody) || string(be.Body) != body || be.Status != 200 {
		t.Fatalf("%v %+v", err, be)
	}
	resp := &http.Response{StatusCode: 201, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}
	_, err = chat.Completions.ReadRawResponse(resp)
	if !errors.As(err, &be) || be.Status != 201 || string(be.Body) != body {
		t.Fatalf("%v %+v", err, be)
	}
	if e := chat.Completions.DecodeError(be.Status, resp.Header, be.Body); e.Message != "bad model" || e.Status != 201 {
		t.Fatalf("%+v", e)
	}
}
