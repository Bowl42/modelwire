package images

import (
	"bytes"
	"io"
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

// Samples are the OpenAPI document's examples, with valid base64 in place of the placeholders.
func TestRequestResponse(t *testing.T) {
	body := read(t, "request.json")
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 {
		t.Fatal(err, d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())

	body = read(t, "response.json")
	resp, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	if u := resp.Usage; u.Cost.Amount != "0.04" || u.Cost.Currency != "credits" || u.OutputTokens != 4175 || u.Units["images_out"] != "1" {
		t.Errorf("%+v", u)
	}
	out, _ := codec{}.EncodeResponse(resp, wire.ResponseOptions{})
	jsontest.Same(t, "response", body, out.Body)

	// a reference image and an edit source both go as input_references (the source reads back as a
	// reference); a mask is removed
	r = &neutral.ImageRequest{Model: "m", Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
		{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://example.com/m.png"}}}}
	w, d = dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "inputs[0].role", "input_role_unrepresentable") || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") {
		t.Errorf("%v", d.Issues)
	}
	for _, is := range d.Issues {
		if is.Path == "inputs[0].role" && string(is.Actions[0].Edits[0].After) != `"reference"` {
			t.Errorf("%+v", is.Actions)
		}
	}
	jsontest.Same(t, "references", []byte(`{"model":"m","prompt":"p","input_references":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}`), w.Body.Flat())
}

func TestStream(t *testing.T) {
	body := read(t, "stream.sse")
	d := codec{}.NewEventDecoder(bytes.NewReader(body), wire.StreamContext{})
	var buf bytes.Buffer
	enc := codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	var types []neutral.ImageEventType
	for {
		e, err := d.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, e.Type)
		_ = enc.Write(e)
	}
	_ = enc.Close()
	if len(types) != 3 || types[1] != neutral.ImageText || types[2] != neutral.ImageCompleted {
		t.Errorf("%v", types)
	}
	jsontest.SameEvents(t, body, buf.Bytes())
}

func TestErrors(t *testing.T) {
	body := read(t, "error_400.json")
	e := codec{}.DecodeError(wire.JSONError(400, body))
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "400" || e.Message != "Invalid request parameters" {
		t.Errorf("%+v", e)
	}
	out := codec{}.EncodeError(e)
	jsontest.Same(t, "error", body, out.Body)
}
