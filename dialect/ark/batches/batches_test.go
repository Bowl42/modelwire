package batches

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// create_request.json and create_response.json are the reference's example; error.json follows the
// OpenAPI's documented error structure.
func TestCreate(t *testing.T) {
	body := read(t, "create_request.json")
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "doubao-seed-2-1-pro-260915" || r.Input.URL != "tos://my-bucket-name/batch-inference-job/dataset/my-job.jsonl" ||
		r.Output.URL != "tos://my-bucket-name/batch-inference-job/output/" || r.Window != "1d" || r.Metadata["test_key"] != "test_value" {
		t.Errorf("%+v", r)
	}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 || len(d.Notes) > 0 {
		t.Fatal(err, d.Issues, d.Notes)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	if p, _ := (codec{}).Peek(w.Inbound()); p.Model != r.Model {
		t.Errorf("peek %+v", p)
	}

	// a request from another dialect: a file id input cannot be a TOS location
	foreign := &neutral.BatchRequest{Operation: neutral.OpCreate, Model: "m", Name: "n",
		Input: &neutral.Media{FileID: "file-abc"}, Output: &neutral.Media{URL: "tos://b/out/"}}
	if _, err = (codec{}).EncodeRequest(foreign, wire.EncodeOptions{}); err == nil {
		t.Error("a file id input should be refused")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(foreign, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "input", "location_invalid") || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("%v", d.Issues)
	}
	if len(d.Notes) != 1 || d.Notes[0].Code != "model_version_missing" {
		t.Errorf("notes %v", d.Notes)
	}
	for _, op := range []neutral.ResourceOperation{neutral.OpGet, neutral.OpList, neutral.OpCancel, neutral.OpDelete} {
		if _, err := (codec{}).EncodeRequest(&neutral.BatchRequest{Operation: op, ID: "bi-1"}, wire.EncodeOptions{}); err == nil {
			t.Errorf("%s should be refused", op)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(&neutral.BatchRequest{Operation: op, ID: "bi-1"}, wire.EncodeOptions{}, d)
		if !dialecttest.Has(d, "operation", "operation_unsupported") {
			t.Errorf("%s: %v", op, d.Issues)
		}
	}
	// a create needs a name; what it has no place for is removed
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.BatchRequest{Operation: neutral.OpCreate, Model: "m-250101", Endpoint: "/v1/chat/completions",
		Input: &neutral.Media{URL: "tos://b/in.jsonl"}, Output: &neutral.Media{URL: "tos://b/out/"}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "name", "field_required") || d.Issues[0].Kind != wire.Required || !dialecttest.Has(d, "endpoint", "field_unrepresentable") {
		t.Errorf("%v", d.Issues)
	}

	resp := read(t, "create_response.json")
	br, err := codec{}.DecodeResponse(wire.JSONResponse(resp))
	if err != nil || br.Batches[0].ID != "bi-20261105163931-rcdbx" {
		t.Fatal(br, err)
	}
	out, _ := codec{}.EncodeResponse(br, wire.ResponseOptions{})
	jsontest.Same(t, "response", resp, out.Body)
}

func TestError(t *testing.T) {
	body := read(t, "error.json")
	e := codec{}.DecodeError(wire.JSONError(401, body))
	if e.Kind != neutral.ErrAuthentication || e.Code != "SignatureDoesNotMatch" || e.Type != "100010" {
		t.Errorf("%+v", e)
	}
	back := codec{}.EncodeError(e)
	again := codec{}.DecodeError(back)
	if back.Status != 401 || again.Code != e.Code || again.Message != e.Message || again.Type != "100010" {
		t.Errorf("%d %s", back.Status, back.Body)
	}
	// an error in a 200 answer's metadata still fails the call
	if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body)); err == nil {
		t.Error("metadata error should fail")
	}
	if e := (codec{}).DecodeError(wire.JSONError(429, []byte(`{"error":{"code":"RateLimitExceeded.EndpointRPMExceeded","message":"m","type":"TooManyRequests"}}`))); e.Kind != neutral.ErrRateLimit || e.Code == "" {
		t.Errorf("%+v", e)
	}
}
