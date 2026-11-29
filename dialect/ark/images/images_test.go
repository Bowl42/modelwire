package images

import (
	"bytes"
	"errors"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// testdata: the examples of https://docs.volcengine.com/docs/zh/ark/image-generation-api.md (request
// bodies of the cURL samples, their answers; the stream sample with each event's JSON on one line, as it
// goes on the wire) and https://docs.volcengine.com/docs/zh/ark/image-generation-streaming-responses.md
// (stream_failed.txt: the partial_succeeded, partial_failed and error event examples, the error's
// full-width comma made ASCII); error.json is the MissingParameter row of
// https://docs.volcengine.com/docs/zh/ark/error-codes.md in the error body shape. Checked 2026-11-18; the
// partial_failed code is a moderation code of that table (checked 2026-11-20).

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequests(t *testing.T) {
	c := codec{}
	for _, f := range []string{"generate_request.json", "edit_request.json", "edit_markup_request.json", "multi_request.json",
		"group_request.json", "stream_request.json", "web_search_request.json", "layer_request.json"} {
		body := read(t, f)
		r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(f, err)
		}
		d := &wire.Diagnosis{Check: true}
		c.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := c.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || w.Path != Path {
			t.Fatalf("%s: %v %v %s", f, err, d.Issues, w.Path)
		}
		jsontest.Same(t, f, body, w.Body.Flat())
	}
	r, _ := c.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "multi_request.json")})
	if len(r.Inputs) != 2 || r.Inputs[1].Role != neutral.RoleReference || r.Resolution != "2K" || r.Format != "png" {
		t.Errorf("%+v", r)
	}
	r, _ = c.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "layer_request.json")})
	if len(r.Inputs) != 1 || r.Inputs[0].Role != neutral.RoleSource || r.Deliver != neutral.DeliverURL {
		t.Errorf("%+v", r)
	}
	p, err := c.Peek(&wire.Inbound{Body: read(t, "stream_request.json")})
	if err != nil || !p.Stream || p.Model != "doubao-seedream-5-0-260128" {
		t.Errorf("%+v %v", p, err)
	}
}

func TestEncodeNeutral(t *testing.T) {
	n := 2
	r := &neutral.ImageRequest{Model: "doubao-seedream-5-5-261028", Prompt: "p", Size: "2048x2048", N: &n, Quality: "high",
		Deliver: neutral.DeliverData, User: "u1",
		Inputs: []neutral.MediaInput{{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{MIMEType: "image/png", Data: []byte("x")}},
			{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://example.com/m.png"}}}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	// the source image reads back as a reference, the mask is removed, and n and quality
	if len(d.Issues) != 4 || !dialecttest.Has(d, "inputs[0].role", "input_role_unrepresentable") || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") ||
		!dialecttest.Has(d, "n", "field_unrepresentable") || !dialecttest.Has(d, "quality", "field_unrepresentable") {
		t.Fatal(d.Issues)
	}
	if a := d.Issues[0].Actions[0]; a.Key != "as_reference" || a.Edits[0].Op != wire.OpSet {
		t.Errorf("role action %+v", a)
	}
	if r.Inputs[0].Role != neutral.RoleSource || len(r.Inputs) != 2 {
		t.Error("the request was changed")
	}
	jsontest.Same(t, "neutral", []byte(`{"model":"doubao-seedream-5-5-261028","prompt":"p","image":"data:image/png;base64,eA==",
		"size":"2048x2048","response_format":"b64_json","safety_identifier":"u1"}`), w.Body.Flat())
}

func TestResponses(t *testing.T) {
	c := codec{}
	for _, f := range []string{"edit_response.json", "group_response.json", "layer_response.json"} {
		body := read(t, f)
		r, err := c.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(f, err)
		}
		w, err := c.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, f, body, w.Body)
	}
	r, _ := c.DecodeResponse(wire.JSONResponse(read(t, "layer_response.json")))
	if len(r.Images) != 2 || r.Images[1].Media.URL != "https://..." || r.Model != "doubao-seedream-5-5-261028" ||
		r.Usage.OutputTokens != 23107 || r.Usage.Units["images_out"] != "8" || r.Usage.Units["images_in"] != "1" {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	_, err := c.DecodeResponse(wire.JSONResponse([]byte(`{"model":"m","created":1,"data":[],"error":{"code":"InternalServiceError","message":"x"}}`)))
	var ne *neutral.Error
	if !errors.As(err, &ne) || ne.Code != "InternalServiceError" {
		t.Errorf("%v", err)
	}
}

func TestErrors(t *testing.T) {
	c := codec{}
	e := c.DecodeError(wire.JSONError(400, read(t, "error.json")))
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "MissingParameter" || e.Type != "BadRequest" {
		t.Errorf("%+v", e)
	}
	w := c.EncodeError(e)
	if back := c.DecodeError(w); !reflect.DeepEqual(back, e) || w.Status != 400 {
		t.Errorf("%+v %d", back, w.Status)
	}
}

func stream(t *testing.T, file string) []neutral.ImageEvent {
	t.Helper()
	body := read(t, file)
	d := codec{}.NewEventDecoder(bytes.NewReader(body), wire.StreamContext{})
	var evs []neutral.ImageEvent
	for {
		e, err := d.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	var out bytes.Buffer
	enc := codec{}.NewEventEncoder(&out, wire.ResponseOptions{}, wire.Events)
	for _, e := range evs {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = enc.Close()
	jsontest.SameEvents(t, body, out.Bytes())
	return evs
}

func TestStreams(t *testing.T) {
	evs := stream(t, "stream.txt")
	if len(evs) != 4 || evs[2].Index != 2 || evs[2].Image.Media.URL != "https://..." || evs[3].Image != nil ||
		evs[3].Usage.Units["images_out"] != "3" || evs[0].Size != "2496x1664" {
		t.Errorf("%+v", evs)
	}
	evs = stream(t, "stream_failed.txt")
	if len(evs) != 3 || evs[1].Type != neutral.ImageError || evs[1].Index != 2 ||
		evs[1].Error.Code != "OutputImageSensitiveContentDetected" || evs[2].Error.Code != "BadRequest" ||
		evs[1].Error.Reason != neutral.ReasonModeration || evs[2].Error.Reason != "" {
		t.Errorf("%+v", evs)
	}
	body := read(t, "stream.txt")
	d := codec{}.NewEventDecoder(bytes.NewReader(body[:bytes.Index(body, []byte("event: image_generation.completed"))]), wire.StreamContext{})
	var err error
	for err == nil {
		_, err = d.Next()
	}
	if !errors.Is(err, wire.ErrTruncated) {
		t.Error(err)
	}
}
