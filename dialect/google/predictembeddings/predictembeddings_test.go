package predictembeddings

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// sample reads a file of testdata.
func sample(name string) string {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		panic(err)
	}
	return string(b)
}

// The request and response bodies in testdata are the reference pages' own examples (read 2026-11-20):
// text: https://docs.cloud.google.com/vertex-ai/generative-ai/docs/model-reference/text-embeddings-api
// multimodal: https://docs.cloud.google.com/vertex-ai/generative-ai/docs/model-reference/multimodal-embeddings-api
// Edits: placeholders (TEXT, AUTO_TRUNCATE, B64_ENCODED_IMG, VIDEO_URI, START_SECOND, ...) are given
// values, a trailing comma the page prints is dropped, and vectors the pages shorten with "..." or
// "[...]" keep the values printed.

const textPath = "publishers/google/models/gemini-embedding-001:predict"

// the text page's "Request body"
var textRequest = sample("request_text.json")

// the text page's "Embed a text string" request
var textRequest2 = sample("request_text_parameters.json")

// the text page's "Sample response"
var textResponse = sample("response_text.json")

// the multimodal page's image and text request
var multiRequest = sample("request_multimodal.json")

// the multimodal page's video request
var videoRequest = sample("request_video.json")

// the multimodal page's image and text response
var multiResponse = sample("response_multimodal.json")

// the multimodal page's response for a 59 second video (two of its six segments)
var videoResponse = sample("response_video.json")

func decode(t *testing.T, path, body string) *neutral.EmbeddingRequest {
	t.Helper()
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: path, Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// roundTrip encodes r, decodes what was encoded, encodes that again: the two bodies are equal.
func roundTrip(t *testing.T, r *neutral.EmbeddingRequest) []byte {
	t.Helper()
	var d wire.Diagnosis
	codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
	if len(d.Issues) > 0 {
		t.Fatalf("issues: %+v", d.Issues)
	}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first := out.Body.Flat()
	if !json.Valid(first) {
		t.Fatalf("not JSON: %s", first)
	}
	back, err := codec{}.DecodeRequest(out.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, r) {
		t.Fatalf("round trip:\n%+v\n%+v", back, r)
	}
	out2, err := codec{}.EncodeRequest(back, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if second := out2.Body.Flat(); !bytes.Equal(first, second) {
		t.Fatalf("not byte-equal:\n%s\n%s", first, second)
	}
	return first
}

func TestTextRequest(t *testing.T) {
	r := decode(t, textPath, textRequest)
	if r.Model != "gemini-embedding-001" || r.Purpose != "document" || len(r.Inputs) != 1 || r.Inputs[0].Title != "document title" ||
		r.Inputs[0].Parts[0].Text != "I would like embeddings for this text!" {
		t.Fatalf("%+v", r)
	}
	b := roundTrip(t, r)
	want := `{"instances":[{"content":"I would like embeddings for this text!","task_type":"RETRIEVAL_DOCUMENT","title":"document title"}]}`
	if string(b) != want {
		t.Fatalf("%s", b)
	}
	r = decode(t, textPath, textRequest2)
	if r.Truncate != "none" || r.Dimensions == nil || *r.Dimensions != 256 || r.Purpose != "" {
		t.Fatalf("%+v", r)
	}
	if b := roundTrip(t, r); !strings.Contains(string(b), `"parameters":{"autoTruncate":false,"outputDimensionality":256}`) {
		t.Fatalf("%s", b)
	}
}

// Instances naming different task types keep each its own; unknown members are kept.
func TestTextRequestKept(t *testing.T) {
	body := `{"instances":[{"content":"a","task_type":"RETRIEVAL_QUERY"},{"content":"b","task_type":"CLUSTERING","x":1}],
		"parameters":{"autoTruncate":true,"other":"y"},"labels":{"k":"v"}}`
	r := decode(t, textPath, body)
	if r.Purpose != "" || r.Truncate != "auto" || string(r.Inputs[1].Extra.Of(Name)["task_type"]) != `"CLUSTERING"` ||
		string(r.Extra.Of(Name)["parameters.other"]) != `"y"` || string(r.Extra.Of(Name)["labels"]) == "" {
		t.Fatalf("%+v", r)
	}
	b := roundTrip(t, r)
	want := `{"instances":[{"content":"a","task_type":"RETRIEVAL_QUERY"},{"content":"b","task_type":"CLUSTERING","x":1}],"parameters":{"autoTruncate":true,"other":"y"},"labels":{"k":"v"}}`
	if string(b) != want {
		t.Fatalf("%s", b)
	}
}

func TestMultimodalRequest(t *testing.T) {
	path := "publishers/google/models/multimodalembedding@001:predict"
	r := decode(t, path, multiRequest)
	ps := r.Inputs[0].Parts
	if len(ps) != 2 || ps[0].Text != "a cat" || ps[1].Type != neutral.PartImage || string(ps[1].Media.Data) != "hello image" {
		t.Fatalf("%+v", r)
	}
	b := roundTrip(t, r)
	if string(b) != `{"instances":[{"text":"a cat","image":{"bytesBase64Encoded":"aGVsbG8gaW1hZ2U="}}]}` {
		t.Fatalf("%s", b)
	}
	r = decode(t, path, videoRequest)
	v := r.Inputs[0].Parts[0]
	if v.Type != neutral.PartVideo || v.Media.URL != "gs://my-bucket/embeddings/supermarket-video.mp4" || v.Extra.Of(Name)[segmentKey] == nil {
		t.Fatalf("%+v", r)
	}
	roundTrip(t, r)
}

// A request built by hand: the image's bytes are a base64 segment of the body, not a copy.
func TestMultimodalEncode(t *testing.T) {
	data := []byte("\x89PNG....")
	dims := 512
	r := &neutral.EmbeddingRequest{Model: "multimodalembedding@001", Dimensions: &dims, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{
		{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: data}}, {Type: neutral.PartText, Text: "Colosseum"}}}}}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Path != "publishers/google/models/multimodalembedding@001:predict" {
		t.Fatal(out.Path)
	}
	want := `{"instances":[{"text":"Colosseum","image":{"bytesBase64Encoded":"iVBORy4uLi4=","mimeType":"image/png"}}],"parameters":{"dimension":512}}`
	if got := string(out.Body.Flat()); got != want {
		t.Fatalf("%s", got)
	}
	data[1] = 'Q' // the body aliases the media's bytes
	if got := string(out.Body.Flat()); got == want {
		t.Fatal("the body copied the image")
	}
	// a text-only request to a model that embeds per modality takes the multimodal shape
	m := &catalog.Model{ID: "multimodalembedding@001", Embedding: &catalog.Embedding{RecordsPerInput: "per_modality"}}
	r = &neutral.EmbeddingRequest{Model: "multimodalembedding@001", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "x"}}}}}
	out, err = codec{}.EncodeRequest(r, wire.EncodeOptions{Model: m})
	if err != nil || string(out.Body.Flat()) != `{"instances":[{"text":"x"}]}` {
		t.Fatalf("%v %s", err, out.Body.Flat())
	}
}

func TestCheckRequest(t *testing.T) {
	text := func(s string) neutral.Part { return neutral.Part{Type: neutral.PartText, Text: s} }
	cases := []struct {
		r    neutral.EmbeddingRequest
		path string
		code string
	}{
		{neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}}}}, "model", "model_required"},
		{neutral.EmbeddingRequest{Model: "m"}, "inputs", "inputs_required"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}, Title: "t"}}}, "inputs[0].title", "field_conflict"},
		{neutral.EmbeddingRequest{Model: "m", Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}, Title: "t"}}}, "inputs[0].title", "field_conflict"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a"), text("b")}}}}, "inputs[0]", "input_parts_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Purpose: "nonsense", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}}}}, "purpose", "value_unsupported"},
		{neutral.EmbeddingRequest{Model: "m", Truncate: "start", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}}}}, "truncate", "value_unsupported"},
		{neutral.EmbeddingRequest{Model: "m", Packing: neutral.PackBase64, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}}}}, "packing", "value_unsupported"},
		{neutral.EmbeddingRequest{Model: "m", Types: []neutral.VectorType{neutral.VectorInt8}, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}}}}, "types[0]", "value_unsupported"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Tokens: []int{1}}}}, "inputs[0].tokens", "field_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartAudio, Media: &neutral.Media{Data: []byte{1}}}}}}}, "inputs[0].parts[0]", "input_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://x/y.png"}}}}}}, "inputs[0].parts[0]", "media_source_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartVideo, Media: &neutral.Media{URL: "gs://a/b.mp4"}}, {Type: neutral.PartVideo, Media: &neutral.Media{URL: "gs://a/c.mp4"}}}}}}, "inputs[0]", "input_parts_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{Data: []byte{1}}}}}}}, "purpose", "field_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartVideo, Media: &neutral.Media{Data: []byte{1}, MIMEType: "video/mp4"}}}}}}, "inputs[0].parts[0].media.mime_type", "media_field_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", User: "u", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}}}}, "user", "field_unrepresentable"},
	}
	for _, c := range cases {
		var d wire.Diagnosis
		codec{}.CheckRequest(&c.r, wire.EncodeOptions{}, &d)
		if !dialecttest.Has(&d, c.path, c.code) {
			t.Errorf("%s %s: %+v", c.path, c.code, d.Issues)
		}
	}
	// a clean request: no issue, no allocation
	clean := &neutral.EmbeddingRequest{Model: "m", Purpose: "document", Truncate: "auto", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}, Title: "t"}, {Parts: []neutral.Part{text("b")}}}}
	var d wire.Diagnosis
	if n := testing.AllocsPerRun(100, func() { d = wire.Diagnosis{}; codec{}.CheckRequest(clean, wire.EncodeOptions{}, &d) }); n != 0 || len(d.Issues) != 0 {
		t.Fatalf("%v allocations, %+v", n, d.Issues)
	}
}

func TestDecodeRequestStrict(t *testing.T) {
	for _, body := range []string{
		`{"instances":[{"content":"a"}],"instances":[]}`,
		`{"instances":[{"content":"a","content":"b"}]}`,
		`{"instances":[{"text":"a","image":{"gcsUri":"gs://a","gcsUri":"gs://b"}}]}`,
		`{"instances":[{"content":"a"},{"text":"b"}]}`,
		`{"instances":[{"content":"a"}],"parameters":{"autoTruncate":"yes"}}`,
	} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: textPath, Body: []byte(body)}); err == nil {
			t.Errorf("no error: %s", body)
		}
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: "v1/models/x:embedContent", Body: []byte(textRequest)}); err == nil {
		t.Error("another path read")
	}
	p, err := codec{}.Peek(&wire.Inbound{Path: textPath})
	if err != nil || p.Model != "gemini-embedding-001" {
		t.Fatal(p, err)
	}
}

func readAll(t *testing.T, r io.Reader) ([]neutral.Vector, *neutral.EmbeddingResponse) {
	t.Helper()
	br := codec{}.NewEmbeddingBodyReader(r, wire.BodyLimits{})
	var vs []neutral.Vector
	for {
		v, err := br.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		vs = append(vs, v.Clone())
	}
	resp, err := br.Response()
	if err != nil {
		t.Fatal(err)
	}
	return vs, resp
}

func TestTextResponse(t *testing.T) {
	vs, resp := readAll(t, iotest.OneByteReader(strings.NewReader(textResponse)))
	if len(vs) != 1 || vs[0].Dimensions != 5 || vs[0].Modality != "" || vs[0].Truncated == nil || *vs[0].Truncated ||
		vs[0].Float[0] != float32(0.0058424929156899452) {
		t.Fatalf("%+v", vs)
	}
	if u := resp.Usage; u == nil || u.InputTokens != 4 || u.Reported != neutral.UsageInputTokens || u.Raw != nil {
		t.Fatalf("%+v", resp.Usage)
	}
	r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(textResponse)))
	if err != nil {
		t.Fatal(err)
	}
	responseRoundTrip(t, r)
	sc, err := codec{}.ScanBody([]byte(textResponse))
	if err != nil || sc.Usage == nil || sc.Usage.InputTokens != 4 || sc.Model.End != 0 {
		t.Fatalf("%+v %v", sc, err)
	}
	if (codec{}).ReportsModel() {
		t.Error("the answer names no model")
	}
}

// Several text predictions: their token counts are summed, and written again each in its place.
func TestTextResponses(t *testing.T) {
	// the text page's sample response, edited: two predictions of one value each
	body := strings.TrimSpace(sample("response_text_several.json"))
	r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.InputTokens != 9 || len(r.Vectors) != 2 || r.Vectors[1].Input != 1 || !*r.Vectors[0].Truncated {
		t.Fatalf("%+v", r)
	}
	if w := responseRoundTrip(t, r); string(w) != body {
		t.Fatalf("%s", w)
	}
}

func TestMultimodalResponse(t *testing.T) {
	vs, resp := readAll(t, strings.NewReader(multiResponse))
	if len(vs) != 2 || vs[0].Modality != "text" || vs[0].Dimensions != 6 || vs[1].Modality != "image" || vs[1].Dimensions != 8 ||
		vs[0].Input != 0 || vs[1].Input != 0 {
		t.Fatalf("%+v", vs)
	}
	if resp.Usage != nil || string(resp.Extra.Of(Name)["deployedModelId"]) != `"DEPLOYED_MODEL_ID"` {
		t.Fatalf("%+v", resp)
	}
	vs, _ = readAll(t, iotest.HalfReader(strings.NewReader(videoResponse)))
	if len(vs) != 2 || vs[0].Modality != "video" || *vs[0].Span.StartSeconds != 0 || *vs[0].Span.EndSeconds != 10 ||
		*vs[1].Span.StartSeconds != 50 || *vs[1].Span.EndSeconds != 59 || vs[1].Dimensions != 4 {
		t.Fatalf("%+v", vs)
	}
	for _, body := range []string{multiResponse, videoResponse} {
		r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		responseRoundTrip(t, r)
	}
}

// responseRoundTrip encodes r and decodes it back equal; it reports no loss.
func responseRoundTrip(t *testing.T, r *neutral.EmbeddingResponse) []byte {
	t.Helper()
	var d wire.Diagnosis
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: &d})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Issues) > 0 {
		t.Fatalf("losses: %+v", d.Issues)
	}
	back, err := codec{}.DecodeResponse(w)
	if err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if !reflect.DeepEqual(back, r) {
		t.Fatalf("round trip:\n%+v\n%+v\n%s", back, r, w.Body)
	}
	return w.Body
}

// An answer of another dialect: what predict has no place for is a loss.
func TestEncodeResponseLoss(t *testing.T) {
	r := &neutral.EmbeddingResponse{Model: "m", Vectors: []neutral.Vector{{Input: 0, Type: neutral.VectorFloat, Dimensions: 1, Float: []float32{1}},
		{Input: 1, Type: neutral.VectorFloat, Dimensions: 1, Float: []float32{2}}}, Usage: &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens}}
	var d wire.Diagnosis
	if _, err := (codec{}).EncodeResponse(r, wire.ResponseOptions{Diag: &d}); err != nil {
		t.Fatal(err)
	}
	if !dialecttest.Has(&d, "model", "not_read_back") || !dialecttest.Has(&d, "usage", "not_read_back") {
		t.Fatalf("%+v", d.Issues)
	}
	if _, err := (codec{}).EncodeResponse(&neutral.EmbeddingResponse{Vectors: []neutral.Vector{{Type: neutral.VectorInt8}}}, wire.ResponseOptions{}); err == nil {
		t.Fatal("an int8 vector written")
	}
}

func TestBadResponses(t *testing.T) {
	for _, body := range []string{
		`{"predictions":[{"embeddings":{"values":[1]},"textEmbedding":[1]}]}`,
		`{"predictions":[{"textEmbedding":[1],"textEmbedding":[2]}]}`,
		`{"predictions":[{"embeddings":{"statistics":{"token_count":1}}}]}`,
		`{"predictions":[{"embeddings":{"values":[1]}}`,
	} {
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse([]byte(body))); err == nil {
			t.Errorf("no error: %s", body)
		}
	}
}

func TestErrors(t *testing.T) {
	body := `{"error":{"code":400,"message":"Invalid value at 'instances[0]'","status":"INVALID_ARGUMENT"}}`
	e := codec{}.DecodeError(&wire.Response{Status: 400, Body: []byte(body)})
	if e.Kind != neutral.ErrInvalidRequest || e.Type != "INVALID_ARGUMENT" || e.Status != 400 {
		t.Fatalf("%+v", e)
	}
	if w := (codec{}).EncodeError(e); w.Status != 400 || !json.Valid(w.Body) || !strings.Contains(string(w.Body), "INVALID_ARGUMENT") {
		t.Fatalf("%d %s", w.Status, w.Body)
	}
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 400, Body: []byte(body)}); err == nil {
		t.Fatal("an error status decoded as an answer")
	}
}

func TestFieldPaths(t *testing.T) {
	fp := codec{}.FieldPaths()
	if v, ok := fp[0].Value("RETRIEVAL_QUERY", nil); !ok || v != "query" {
		t.Fatal(v, ok)
	}
	if v, ok := fp[1].Value(true, nil); !ok || v != "auto" {
		t.Fatal(v, ok)
	}
	if _, ok := fp[0].Value("OTHER", nil); ok {
		t.Fatal("an unknown task type read")
	}
}

// A body cut short is a truncation, at every cut.
func TestTruncatedBody(t *testing.T) {
	for _, body := range []string{textResponse, videoResponse} {
		for n := 1; n < len(body)-1; n += 7 {
			br := codec{}.NewEmbeddingBodyReader(strings.NewReader(body[:n]), wire.BodyLimits{})
			var err error
			for err == nil {
				_, err = br.Next()
			}
			if err == io.EOF {
				_, err = br.Response()
			}
			if err == nil || err == io.EOF {
				t.Fatalf("cut at %d: no error", n)
			}
		}
	}
}
