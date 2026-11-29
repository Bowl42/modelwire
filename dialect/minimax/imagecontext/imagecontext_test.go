package imagecontext

// Fixtures are copied from https://platform.minimax.io/docs/api-reference/image-generation-h3-context-ir.md
// (the t2i and edit request examples, area added to the edit; the response example) and the 400 example
// of https://platform.minimax.io/docs/api-reference/image-generation-h3-generations.md (error.json).

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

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

func TestRoundTrips(t *testing.T) {
	for _, f := range []string{"t2i_request.json", "edit_request.json"} {
		body := read(t, f)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(err, d.Issues)
		}
		jsontest.Same(t, f, body, w.Body.Flat())
	}
	body := read(t, "response.json")
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil || r.AspectRatio != "3:2" || r.Usage.InputTokens != 3489 || r.Prompt == "" {
		t.Fatal(err, r)
	}
	w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	jsontest.Same(t, "response", body, w.Body)
}

func TestErrors(t *testing.T) {
	body := read(t, "error.json")
	e := codec{}.DecodeError(&wire.Response{Status: 400, Body: body})
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "2013" || e.Type != "bad_request_error" {
		t.Errorf("%+v", e)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 400 {
		t.Error(w.Status)
	}
	e2 := codec{}.DecodeError(&wire.Response{Status: 402, Body: []byte(`{"type":"error","error":{"type":"insufficient_balance_error","message":"insufficient balance (1008)","http_code":"402"}}`)})
	if e2.Kind != neutral.ErrPayment || e2.Reason != neutral.ReasonInsufficientBalance || e2.Code != "1008" {
		t.Errorf("%+v", e2)
	}
}
