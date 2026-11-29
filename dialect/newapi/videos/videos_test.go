package videos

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

// Samples are the examples of docs.newapi.ai and doc.newapi.pro.
func TestRequests(t *testing.T) {
	for _, file := range []string{"kling_request.json", "jimeng_request.json", "vidu_request.json"} {
		body := read(t, file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(file, err)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(file, err, d.Issues)
		}
		if w.Path != Path {
			t.Error(w.Path)
		}
		jsontest.Same(t, file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "kling_request.json")})
	if r.Size != "1920x1080" || *r.Seconds != 5 || r.Inputs[0].Role != neutral.RoleFirstFrame || r.Extra.Of(Name)["metadata"] == nil {
		t.Errorf("%+v", r)
	}
	// width and height, as the field table has them; bare base64 written back bare
	in := []byte(`{"model":"m","prompt":"p","width":1280,"height":720,"image":"iVBORw0KGgo=","fps":24,"n":1}`)
	r, err := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: in})
	if err != nil || r.Size != "1280x720" || r.Inputs[0].Media.Data == nil {
		t.Fatalf("%+v %v", r, err)
	}
	w, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "width and height", in, w.Body.Flat())
	// what the format has no field for is an issue whose action removes it
	w, d := dialecttest.Encode(t, codec{}, &neutral.VideoRequest{Model: "m", Prompt: "p", AspectRatio: "16:9", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleLastFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}}}, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "aspect_ratio", "field_unrepresentable") || !dialecttest.Has(d, "inputs[0]", "input_unrepresentable") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "fixed", []byte(`{"model":"m","prompt":"p"}`), w.Body.Flat())
	extend := &neutral.VideoRequest{Operation: neutral.VideoExtend}
	if _, err := (codec{}).EncodeRequest(extend, wire.EncodeOptions{}); err == nil {
		t.Error("an extension encoded")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(extend, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_unrepresentable") {
		t.Error(d.Issues)
	}
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"start_response.json", "start_created_response.json", "poll_response.json", "poll_completed_response.json"} {
		body := read(t, file)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if j.Status != neutral.JobCompleted || j.ID != "abcd1234efgh" || j.Videos[0].Media.URL != "https://example.com/video.mp4" || *j.Videos[0].Seconds != 5 {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "start_created_response.json")))
	if j.Status != neutral.JobRunning || j.ID != "abcd1234efgh" || j.Model != "kling-v1" {
		t.Errorf("%+v", j)
	}
	e := codec{}.DecodeError(&wire.Response{Status: 400, Body: read(t, "error_body.json")})
	if e.Kind != neutral.ErrInvalidRequest || e.Message != "string" {
		t.Errorf("%+v", e)
	}
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("abcd1234efgh").Inbound()); !ok || id != "abcd1234efgh" {
		t.Error(id, ok)
	}
}
