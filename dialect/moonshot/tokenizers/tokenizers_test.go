package tokenizers

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Test data from https://platform.kimi.ai/docs/api/estimate (checked 2026-11-18): request.json is the
// curl example, request_image.json the Python example with a small data URL in place of the file it reads
// (assembled), response.json the OpenAPI document's EstimateTokenResponse with its example value.

func TestRequests(t *testing.T) {
	for _, f := range []string{"request.json", "request_image.json"} {
		body := dialecttest.Read(t, "testdata/"+f)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if r.Model != "kimi-k3.1-pro" || r.Request == nil || len(r.Request.System) != 1 || len(r.Request.Messages) != 1 {
			t.Fatalf("%s: %+v", f, r)
		}
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(err, d.Issues)
		}
		jsontest.Same(t, f, body, w.Body.Flat())
		if p, _ := (codec{}).Peek(w.Inbound()); p.Model != "kimi-k3.1-pro" {
			t.Errorf("%+v", p)
		}
	}
}

func TestFromNeutral(t *testing.T) {
	n := 100
	cr := &neutral.Request{Model: "kimi-k3", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}},
		MaxOutputTokens: &n, Tools: []neutral.Tool{{Name: "f", Parameters: []byte(`{"type":"object"}`)}}}
	w, diag := dialecttest.Encode(t, codec{}, &neutral.CountTokensRequest{Request: cr}, wire.EncodeOptions{})
	if len(diag.Issues) != 2 || !dialecttest.Has(diag, "request.max_output_tokens", "field_unrepresentable") ||
		!dialecttest.Has(diag, "request.tools", "field_unrepresentable") {
		t.Errorf("%v", diag.Issues)
	}
	jsontest.Same(t, "neutral", []byte(`{"model":"kimi-k3","messages":[{"role":"user","content":"hi"}]}`), w.Body.Flat())
	if _, err := (codec{}).EncodeRequest(&neutral.CountTokensRequest{Model: "kimi-k3"}, wire.EncodeOptions{}); err == nil {
		t.Error("encoded without a chat request")
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.CountTokensRequest{Model: "kimi-k3"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "request", "request_missing") {
		t.Errorf("%v", d.Issues)
	}
}

func TestResponse(t *testing.T) {
	body := dialecttest.Read(t, "testdata/response.json")
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil || r.Count == nil || r.Count.Tokens != 80 {
		t.Fatalf("%+v %v", r, err)
	}
	out, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "response", body, out.Body)
	e := codec{}.DecodeError(wire.JSONError(401, []byte(`{"error":{"message":"Invalid Authentication","type":"invalid_authentication_error"}}`)))
	if e.Kind != neutral.ErrAuthentication {
		t.Errorf("%+v", e)
	}
}
