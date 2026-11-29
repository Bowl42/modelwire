package multimodalembedding

import (
	"bytes"
	"encoding/base64"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples are copied from https://www.alibabacloud.com/help/en/model-studio/multimodal-embedding-api-reference:
// the two curl requests, the answer (its vectors' "..." elisions cut), the error. response_fusion.json is
// that answer with one record of type fusion (the type the page names for a fused request) and the
// qwen3-vl-embedding usage example the page gives.

func read(t *testing.T, name string) []byte {
	t.Helper()
	return dialecttest.Read(t, "testdata/"+name)
}

func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file   string
		inputs int
		parts  int // of the last input
	}{
		{"request.json", 4, 2},
		{"request_fusion.json", 1, 4},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if len(r.Inputs) != tc.inputs || len(r.Inputs[len(r.Inputs)-1].Parts) != tc.parts {
			t.Fatalf("%s: %+v", tc.file, r.Inputs)
		}
		w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(tc.file, d.Issues)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
}

// One input of a text and an image is fused; one of images alone is an image sequence, unless the model
// takes enable_fusion and not multi_images; an inline image is a data: URL whose base64 is lazy.
func TestFusion(t *testing.T) {
	png := []byte("\x89PNG....")
	r := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "t"}, {Type: neutral.PartImage, Media: &neutral.Media{Data: png, MIMEType: "image/png"}}}}}}
	w, _ := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	want := `{"model":"m","input":{"contents":[{"text":"t"},{"image":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(png) + `"}]},"parameters":{"enable_fusion":true}}`
	jsontest.Same(t, "fused", []byte(want), w.Body.Flat())
	imgs := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{
		{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://x/a"}}, {Type: neutral.PartImage, Media: &neutral.Media{URL: "https://x/b"}}}}}}
	w, _ = dialecttest.Encode(t, codec{}, imgs, wire.EncodeOptions{})
	jsontest.Same(t, "sequence", []byte(`{"model":"m","input":{"contents":[{"multi_images":["https://x/a","https://x/b"]}]}}`), w.Body.Flat())
	m := &catalog.Model{ID: "m", RequestFields: map[string]bool{"parameters.enable_fusion": true, "input.contents.multi_images": false}}
	w, _ = dialecttest.Encode(t, codec{}, imgs, wire.EncodeOptions{Model: m})
	if !strings.Contains(string(w.Body.Flat()), `"enable_fusion":true`) {
		t.Errorf("a fusing model: %s", w.Body.Flat())
	}
}

func TestCheck(t *testing.T) {
	r := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{
		{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}, {Type: neutral.PartImage, Media: &neutral.Media{URL: "u"}}}},
		{Parts: []neutral.Part{{Type: neutral.PartVideo, Media: &neutral.Media{Data: []byte{1}}}}},
		{Parts: []neutral.Part{{Type: neutral.PartAudio, Media: &neutral.Media{URL: "u"}}}},
	}, Types: []neutral.VectorType{neutral.VectorSparse}, Purpose: "query"}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, w := range [][2]string{{"inputs[0]", "input_parts_unrepresentable"}, {"inputs[1].parts[0]", "input_unrepresentable"},
		{"inputs[2].parts[0]", "input_unrepresentable"}, {"types[0]", "value_unsupported"}, {"purpose", "field_unrepresentable"}} {
		if !dialecttest.Has(d, w[0], w[1]) {
			t.Errorf("no %s at %s: %v", w[1], w[0], d.Issues)
		}
	}
	clean := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}}}
	if n := testing.AllocsPerRun(100, func() { codec{}.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean request's check allocates %v times", n)
	}
	for _, b := range []string{`{"model":"m","model":"n","input":{"contents":["a"]}}`, `{"model":"m","input":{"contents":[{"audio":"u"}]}}`,
		`{"model":"m","input":{"contents":[{"text":"a","image":"u"}]}}`} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: Path, Body: []byte(b)}); err == nil {
			t.Errorf("%s: no error", b)
		}
	}
}

func decode(t *testing.T, name string) *neutral.EmbeddingResponse {
	t.Helper()
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: read(t, name)})
	if err != nil {
		t.Fatal(name, err)
	}
	return r
}

func TestResponses(t *testing.T) {
	r := decode(t, "response.json")
	u := r.Usage
	if len(r.Vectors) != 3 || r.Vectors[2].Modality != "video" || r.Vectors[2].Input != 2 || r.Vectors[0].Dimensions != 3 {
		t.Errorf("%+v", r.Vectors)
	}
	if u.InputTokens != 10 || u.InputByModality["image"] != 896 || u.InputByModality["text"] != 7 || u.OutputTokens != 3 ||
		!u.Reported.Has(neutral.UsageInputTokens|neutral.UsageOutputTokens) {
		t.Errorf("usage %+v", u)
	}
	r = decode(t, "response_fusion.json")
	if len(r.Vectors) != 1 || r.Vectors[0].Modality != "fusion" || r.Usage.InputTokens != 1290 || r.Usage.InputByModality["image"] != 1247 {
		t.Errorf("fusion %+v %+v", r.Vectors, r.Usage)
	}
	v1 := []byte(`{"output":{"embeddings":[{"index":0,"embedding":[0.5],"type":"multi_images"}]},"usage":{"input_tokens":4,"image_tokens":20,"image_count":1,"duration":12},"request_id":"x"}`)
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: v1})
	if err != nil {
		t.Fatal(err)
	}
	if r.Vectors[0].Modality != "image" || r.Usage.Units["images_in"] != "1" || r.Usage.Units["video_in_seconds"] != "12" || r.Usage.InputTokens != 24 {
		t.Errorf("v1 %+v %+v", r.Vectors[0], r.Usage)
	}
	for name, body := range map[string][]byte{"response.json": read(t, "response.json"), "response_fusion.json": read(t, "response_fusion.json"), "v1": v1} {
		r, _ := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
		d := &wire.Diagnosis{}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: d})
		if err != nil {
			t.Fatal(name, err)
		}
		if len(d.Issues) > 0 {
			t.Errorf("%s: losses %v", name, d.Issues)
		}
		back, err := codec{}.DecodeResponse(w)
		if err != nil || !sameResponse(r, back) {
			t.Errorf("%s: read back otherwise (%v):\n%s", name, err, w.Body)
		}
	}
}

func TestBodyReader(t *testing.T) {
	want := decode(t, "response.json")
	br := codec{}.NewEmbeddingBodyReader(iotest.OneByteReader(bytes.NewReader(read(t, "response.json"))), wire.BodyLimits{})
	var got []neutral.Vector
	for {
		v, err := br.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, v.Clone())
	}
	if !reflect.DeepEqual(got, want.Vectors) {
		t.Error("records differ")
	}
	if rest, err := br.Response(); err != nil || rest.Usage.InputTokens != 10 {
		t.Errorf("rest %+v %v", rest, err)
	}
	s, err := codec{}.ScanBody(read(t, "response.json"))
	if err != nil || s.Usage == nil || s.Usage.InputTokens != 10 {
		t.Errorf("scan %+v %v", s, err)
	}
	e := codec{}.DecodeError(&wire.Response{Status: 401, Body: read(t, "error.json")})
	if e.Code != "InvalidApiKey" || e.Kind != neutral.ErrAuthentication {
		t.Errorf("error %+v", e)
	}
}

// sameResponse compares two answers but their usage's Raw (the bytes read).
func sameResponse(a, b *neutral.EmbeddingResponse) bool {
	x, y := *a, *b
	if x.Usage != nil && y.Usage != nil {
		u, v := *x.Usage, *y.Usage
		u.Raw, v.Raw = nil, nil
		x.Usage, y.Usage = &u, &v
	}
	return reflect.DeepEqual(&x, &y)
}
