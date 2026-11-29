package multimodalembeddings

import (
	"bytes"
	"encoding/base64"
	"io"
	"reflect"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Samples are copied from the reference https://docs.volcengine.com/docs/zh/ark/multimodal-vectorization-api.md
// (the default, multi-vector, video frame and sparse examples, requests and answers); the only edit is
// the answers' "..." elisions in the vectors, cut.

func read(t *testing.T, name string) []byte {
	t.Helper()
	return dialecttest.Read(t, "testdata/"+name)
}

func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file  string
		parts int
		check func(*neutral.EmbeddingRequest) bool
	}{
		{"request.json", 3, func(r *neutral.EmbeddingRequest) bool {
			return r.Packing == neutral.PackJSON && r.Inputs[0].Parts[0].Type == neutral.PartVideo && r.Inputs[0].Parts[2].Text == "视频和图片里有什么"
		}},
		{"request_multi.json", 1, func(r *neutral.EmbeddingRequest) bool {
			return r.Instructions != "" && r.Extra.Of(Name)["multi_embedding"] != nil
		}},
		{"request_frames.json", 3, func(r *neutral.EmbeddingRequest) bool {
			return string(r.Inputs[0].Parts[0].Extra.Of(Name)["fps"]) == "1"
		}},
		{"request_sparse.json", 1, func(r *neutral.EmbeddingRequest) bool {
			return *r.Dimensions == 1024 && reflect.DeepEqual(r.Types, []neutral.VectorType{neutral.VectorFloat, neutral.VectorSparse})
		}},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if len(r.Inputs) != 1 || len(r.Inputs[0].Parts) != tc.parts || !tc.check(r) {
			t.Errorf("%s: %+v", tc.file, r)
		}
		w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(tc.file, d.Issues)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
}

func TestCheck(t *testing.T) {
	text := neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}
	img := neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{Data: []byte{1, 2, 3}, MIMEType: "image/png"}}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{text, img}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "inputs_unrepresentable") {
		t.Errorf("two inputs: %v", d.Issues)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{img}, Types: []neutral.VectorType{neutral.VectorSparse},
		Purpose: "query"}, wire.EncodeOptions{}, d)
	for _, w := range [][2]string{{"types[0]", "value_unsupported"}, {"types", "value_unsupported"}, {"purpose", "field_unrepresentable"}} {
		if !dialecttest.Has(d, w[0], w[1]) {
			t.Errorf("no %s at %s: %v", w[1], w[0], d.Issues)
		}
	}
	clean := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{text}}
	if n := testing.AllocsPerRun(100, func() { codec{}.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean request's check allocates %v times", n)
	}
	// an inline image is a data: URL whose base64 is a lazy segment
	w, _ := dialecttest.Encode(t, codec{}, &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{img}}, wire.EncodeOptions{})
	want := `{"model":"m","input":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString([]byte{1, 2, 3}) + `"}}]}`
	jsontest.Same(t, "inline", []byte(want), w.Body.Flat())
	for _, b := range []string{`{"model":"a","model":"b","input":[]}`, `{"model":"a","input":[{"type":"text","text":"x","text":"y"}]}`,
		`{"model":"a","input":[{"type":"audio_url","audio_url":{"url":"u"}}]}`} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: Path, Body: []byte(b)}); err == nil {
			t.Errorf("%s: no error", b)
		}
	}
}

func decode(t *testing.T, body []byte) *neutral.EmbeddingResponse {
	t.Helper()
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestResponses(t *testing.T) {
	r := decode(t, read(t, "response.json"))
	if len(r.Vectors) != 1 || r.Vectors[0].Input != 0 || r.Vectors[0].Dimensions != 4 || r.Model != "doubao-embedding-vision-251215" ||
		r.Usage.InputTokens != 13987 || r.Usage.InputByModality["image"] != 13800 || r.Packing != neutral.PackJSON {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	r = decode(t, read(t, "response_sparse.json"))
	if len(r.Vectors) != 2 || r.Vectors[1].Type != neutral.VectorSparse || r.Vectors[1].Sparse[1].Index != 2684 {
		t.Errorf("sparse %+v", r.Vectors)
	}
	r = decode(t, read(t, "response_multi.json"))
	if r.Vectors[0].Extra.Of(Name)["multi_embedding"] == nil {
		t.Errorf("multi %+v", r.Vectors[0])
	}
	for _, name := range []string{"response.json", "response_sparse.json", "response_multi.json"} {
		r := decode(t, read(t, name))
		for _, p := range []neutral.Packing{neutral.PackJSON, neutral.PackBase64} {
			r.Packing = p
			d := &wire.Diagnosis{}
			w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: d})
			if err != nil {
				t.Fatal(name, err)
			}
			if len(d.Issues) > 0 {
				t.Errorf("%s %s: losses %v", name, p, d.Issues)
			}
			back := decode(t, w.Body)
			if !sameResponse(r, back) {
				t.Errorf("%s %s: read back otherwise:\n%s", name, p, w.Body)
			}
		}
	}
}

func TestBodyReader(t *testing.T) {
	want := decode(t, read(t, "response_sparse.json"))
	br := codec{}.NewEmbeddingBodyReader(iotest.OneByteReader(bytes.NewReader(read(t, "response_sparse.json"))), wire.BodyLimits{})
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
	if rest, err := br.Response(); err != nil || rest.Usage.InputTokens != 17 || rest.Model == "" {
		t.Errorf("rest %+v %v", rest, err)
	}
	s, err := codec{}.ScanBody(read(t, "response.json"))
	if err != nil || s.Usage.InputTokens != 13987 || s.Model.End == 0 {
		t.Errorf("scan %+v %v", s, err)
	}
	out, err := codec{}.PatchBody(nil, read(t, "response.json"), patch.New(patch.Model("renamed")), nil)
	if err != nil || !bytes.Contains(out, []byte(`"renamed"`)) {
		t.Errorf("patch %s %v", out, err)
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
