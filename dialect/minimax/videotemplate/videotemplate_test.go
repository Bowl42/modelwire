package videotemplate

// Fixtures are the examples of https://platform.minimax.io/docs/api-reference/video-agent-create.md (the
// request with callback_url added; the response) and .../video-agent-query.md .

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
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
	body := read(t, "request.json")
	r, err := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: body})
	if err != nil || len(r.Inputs) != 1 {
		t.Fatal(err, r)
	}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 {
		t.Fatal(err, d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	for _, f := range []string{"start_response.json", "query_response.json"} {
		body := read(t, f)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		out, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, f, body, out.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "query_response.json")))
	if j.Status != neutral.JobCompleted || j.Videos[0].Media.URL == "" {
		t.Errorf("%+v", j)
	}
	if _, err := (codec{}).EncodeRequest(&neutral.VideoRequest{Prompt: "p"}, wire.EncodeOptions{}); err == nil {
		t.Error("no template, no error")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.VideoRequest{Prompt: "p"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "extra["+Name+"][template_id]", "template_required") || !dialecttest.Has(d, "prompt", "field_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
}

func TestCheckRequest(t *testing.T) {
	r := &neutral.VideoRequest{Operation: neutral.VideoEdit, Model: "m", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://x/a.png"}},
		{Role: neutral.RoleReference, Kind: "video", Media: neutral.Media{URL: "https://x/b.mp4"}},
	}}
	r.Extra.Set(Name, "template_id", json.RawMessage(`"t1"`))
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	for _, want := range [][2]string{{"operation", "operation_unrepresentable"}, {"inputs[0].role", "input_role_unrepresentable"},
		{"inputs[1]", "input_unrepresentable"}, {"model", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s issue on %s: %v", want[1], want[0], d.Issues)
		}
	}
	jsontest.Same(t, "fixed", []byte(`{"template_id":"t1","media_inputs":[{"value":"https://x/a.png"}]}`), w.Body.Flat())
	if r.Inputs[0].Role != neutral.RoleFirstFrame || r.Model != "m" {
		t.Errorf("the request changed: %+v", r)
	}
}
