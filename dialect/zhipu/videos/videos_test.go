package videos

// The roles of an image_url list come from the codec's catalog's facts on the model (cogvideox-3: frames;
// vidu2-reference: references); without a catalog they are unspecified. Fixtures are assembled from the request schemas of
// https://docs.bigmodel.cn/api-reference/模型-api/视频生成异步 (one per model family, every field), its
// response schema (accepted.json) and the video task's result in .../查询异步结果 (result.json).

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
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

func TestRequests(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	withCat := codec{Catalog: cat}
	for _, c := range []codec{{}, withCat} {
		for _, f := range []string{"cogvideox.json", "vidu_text.json", "vidu_reference.json"} {
			body := read(t, f)
			r, err := c.DecodeRequest(&wire.Inbound{Path: Path, Body: body})
			if err != nil {
				t.Fatal(err)
			}
			d := &wire.Diagnosis{}
			c.CheckRequest(r, wire.EncodeOptions{}, d)
			w, err := c.EncodeRequest(r, wire.EncodeOptions{})
			if err != nil || len(d.Issues) > 0 {
				t.Fatal(f, err, d.Issues)
			}
			jsontest.Same(t, f, body, w.Body.Flat())
		}
	}
	r, _ := withCat.DecodeRequest(&wire.Inbound{Body: read(t, "cogvideox.json")})
	if len(r.Inputs) != 2 || r.Inputs[1].Role != neutral.RoleLastFrame || *r.Seconds != 5 || !*r.Audio {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Body: read(t, "cogvideox.json")})
	if len(r.Inputs) != 2 || r.Inputs[1].Role != neutral.RoleUnspecified {
		t.Errorf("%+v", r.Inputs) // no catalog: the wire does not say
	}
	r, _ = withCat.DecodeRequest(&wire.Inbound{Body: read(t, "vidu_reference.json")})
	if len(r.Inputs) != 3 || r.Inputs[0].Role != neutral.RoleReference {
		t.Errorf("%+v", r)
	}
	r, _ = withCat.DecodeRequest(&wire.Inbound{Body: []byte(`{"model":"vidu-unknown","image_url":["https://example.com/a.png","https://example.com/b.png"]}`)})
	if len(r.Inputs) != 2 || r.Inputs[0].Role != neutral.RoleUnspecified {
		t.Errorf("%+v", r.Inputs) // the catalog does not describe the model: the wire does not say
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Body: []byte(`{"model":"cogvideox-flash","image_url":"https://example.com/a.png"}`)})
	if r.Inputs[0].Role != neutral.RoleSource {
		t.Errorf("%+v", r.Inputs)
	}
	for _, body := range []string{`{"model":"cogvideox-flash","image_url":"aGVsbG8="}`, `{"model":"viduq1-start-end","image_url":["https://example.com/a.png"]}`,
		`{"model":"vidu-unknown","image_url":["https://example.com/a.png","https://example.com/b.png"]}`} {
		r, err := codec{}.DecodeRequest(&wire.Inbound{Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		jsontest.Same(t, body, []byte(body), w.Body.Flat())
	}
}

// Frames from another dialect, without a catalog to say what a list is: image_url holds them as a list
// whose roles the model decides; with a catalog that says they are frames, as they are. A last frame
// alone is not taken, nor a source with frames.
func TestIssues(t *testing.T) {
	r := &neutral.VideoRequest{Model: "cogvideox-3", Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
		{Role: neutral.RoleLastFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/b.png"}},
	}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "inputs[0].role", "input_role_unrepresentable") || !dialecttest.Has(d, "inputs[1].role", "input_role_unrepresentable") {
		t.Errorf("%v", d.Issues)
	}
	want := `{"model":"cogvideox-3","prompt":"p","image_url":["https://example.com/a.png","https://example.com/b.png"]}`
	jsontest.Same(t, "frames", []byte(want), w.Body.Flat())
	cat, _ := embedded.Catalog()
	w, d = dialecttest.Encode(t, codec{Catalog: cat}, r, wire.EncodeOptions{})
	if len(d.Issues) != 0 {
		t.Errorf("%v", d.Issues)
	}
	jsontest.Same(t, "frames", []byte(want), w.Body.Flat())
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.VideoRequest{Model: "m", Inputs: r.Inputs[1:]}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "first_frame_required") {
		t.Errorf("%v", d.Issues)
	}
	d = &wire.Diagnosis{}
	both := &neutral.VideoRequest{Model: "m", Inputs: append([]neutral.MediaInput{{Role: neutral.RoleSource, Kind: "image",
		Media: neutral.Media{URL: "https://example.com/s.png"}}}, r.Inputs...)}
	codec{}.CheckRequest(both, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "inputs_invalid") {
		t.Errorf("%v", d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(both, wire.EncodeOptions{}); err == nil {
		t.Error("a source with frames encoded")
	}
}

func TestResponses(t *testing.T) {
	for _, f := range []string{"accepted.json", "result.json"} {
		body := read(t, f)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, f, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "result.json")))
	if j.Status != neutral.JobCompleted || len(j.Videos) != 1 || j.Videos[0].Media.URL == "" {
		t.Errorf("%+v", j)
	}
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 400, Body: []byte(`{"error":{"code":"1214","message":"duration 参数非法"}}`)}); err == nil {
		t.Error("no error")
	}
}
