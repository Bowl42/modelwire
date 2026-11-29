package image

// Fixtures are assembled from https://platform.minimax.io/docs/api-reference/image-generation-t2i.md and
// .../image-generation-i2i.md: their request examples with the schema's other fields, and the response
// example (its XXX placeholders replaced by URLs).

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

func TestRequests(t *testing.T) {
	for _, f := range []string{"t2i_request.json", "i2i_request.json", "size_request.json"} {
		body := read(t, f)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(f, err, d.Issues)
		}
		jsontest.Same(t, f, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Body: read(t, "size_request.json")})
	if r.Size != "1024x1536" || r.Deliver != neutral.DeliverData {
		t.Errorf("%+v", r)
	}
}

func TestResponses(t *testing.T) {
	body := read(t, "response.json")
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Images) != 3 || r.Usage.Units["images_out"] != "3" {
		t.Errorf("%+v", r)
	}
	w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	jsontest.Same(t, "response", body, w.Body)
	_, err = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"id":"x","data":null,"base_resp":{"status_code":1026,"status_msg":"input new_sensitive"}}`)))
	if e, ok := err.(*neutral.Error); !ok || e.Kind != neutral.ErrInvalidRequest {
		t.Error(err)
	}
}
