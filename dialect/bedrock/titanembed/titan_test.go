package titanembed

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The requests are the examples of the Titan Text Embeddings parameters page and the V2 model card
// (https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-titan-embed-text.html,
// .../model-card-amazon-titan-text-embeddings-v2.html) and of the Titan Multimodal page
// (.../model-parameters-titan-embed-mm.html; its image a placeholder, here the base64 of a PNG
// signature). The answers are the pages' response schemas with values put in (three dimensions).

type endpoint = wire.Endpoint[neutral.EmbeddingRequest, neutral.EmbeddingResponse]

func invoke(model, file string, t *testing.T) *wire.Inbound {
	return &wire.Inbound{Method: "POST", Path: "model/" + model + "/invoke", Body: bedrocktest.Read(t, "testdata/"+file)}
}

func TestTextRequests(t *testing.T) {
	r := bedrocktest.RequestRoundTrip(t, endpoint(textCodec{}), invoke("amazon.titan-embed-text-v2:0", "request_v2.json", t))
	if r.Model != "amazon.titan-embed-text-v2:0" || len(r.Inputs) != 1 || *r.Dimensions != 1024 || !*r.Normalize ||
		r.Inputs[0].Parts[0].Text != "What are the different services that you offer?" {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, endpoint(textCodec{}), r, wire.EncodeOptions{})
	bedrocktest.RequestRoundTrip(t, endpoint(textCodec{}), invoke("amazon.titan-embed-text-v1", "request_g1.json", t))

	// binary vectors are asked for in a documented field, but their answer cannot be read
	r, err := textCodec{}.DecodeRequest(invoke("amazon.titan-embed-text-v2:0", "request_binary.json", t))
	if err != nil {
		t.Fatal(err)
	}
	d := &wire.Diagnosis{}
	textCodec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Path != "types[0]" || !strings.Contains(d.Issues[0].Message, "not documented") {
		t.Errorf("issues %v", d.Issues)
	}

	// several inputs: one per request; a fused input: split; no purpose nor truncation
	two := &neutral.EmbeddingRequest{Model: "amazon.titan-embed-text-v2:0", Purpose: "query", Truncate: "end", Inputs: []neutral.EmbeddingInput{
		{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}, {Parts: []neutral.Part{{Type: neutral.PartText, Text: "b"}}}}}
	d = &wire.Diagnosis{}
	textCodec{}.CheckRequest(two, wire.EncodeOptions{}, d)
	if len(d.Issues) != 3 || !dialecttest.Has(d, "inputs", "inputs_unrepresentable") || !dialecttest.Has(d, "purpose", "field_unrepresentable") ||
		!dialecttest.Has(d, "truncate", "field_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
	fused := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}, {Type: neutral.PartText, Text: "b"}}}}}
	d = &wire.Diagnosis{}
	textCodec{}.CheckRequest(fused, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "input_parts_unrepresentable" || d.Issues[0].Actions[0].Key != "split" {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := (textCodec{}).DecodeRequest(&wire.Inbound{Method: "POST", Path: "model/m/invoke-with-response-stream", Body: []byte(`{"inputText":"a"}`)}); err == nil {
		t.Error("decoded a streaming invocation")
	}
	if _, err := (textCodec{}).DecodeRequest(&wire.Inbound{Method: "POST", Path: "model/m/invoke", Body: []byte(`{"inputText":"a","inputText":"b"}`)}); err == nil {
		t.Error("decoded a member named twice")
	}
	if p, err := (textCodec{}).Peek(invoke("amazon.titan-embed-text-v2:0", "request_v2.json", t)); err != nil || p.Model != "amazon.titan-embed-text-v2:0" {
		t.Errorf("peek %+v %v", p, err)
	}
}

// The catalog's facts: the dimensions a model makes.
func TestTextCatalog(t *testing.T) {
	m := &catalog.Model{ID: "amazon.titan-embed-text-v2:0", Dialect: TextName,
		Embedding: &catalog.Embedding{Dimensions: &catalog.EmbeddingDimensions{Values: []int{256, 512, 1024}}}}
	dims := 300
	r := &neutral.EmbeddingRequest{Model: m.ID, Dimensions: &dims, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}}}
	w, d := bedrocktest.Check(t, "dimensions", endpoint(textCodec{}), r, wire.EncodeOptions{Model: m}, bedrocktest.Want{Path: "dimensions", Says: "300"})
	if strings.Contains(string(w.Body.Flat()), "dimensions") {
		t.Errorf("%s %v", w.Body.Flat(), d.Issues)
	}
}

func readAll(r wire.EmbeddingBodyReader) ([]neutral.Vector, *neutral.EmbeddingResponse, error) {
	var out []neutral.Vector
	for {
		v, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, nil, err
		}
		out = append(out, v.Clone())
	}
	resp, err := r.Response()
	return out, resp, err
}

func TestTextResponses(t *testing.T) {
	want := []neutral.Vector{{Type: neutral.VectorFloat, Dimensions: 3, Float: []float32{0.031115104, -0.032478657, 0.10006265}}}
	body := bedrocktest.Read(t, "testdata/response_v2.json")
	for name, wrap := range map[string]func(io.Reader) io.Reader{"whole": func(r io.Reader) io.Reader { return r }, "one byte": iotest.OneByteReader} {
		vs, r, err := readAll(textCodec{}.NewEmbeddingBodyReader(wrap(bytes.NewReader(body)), wire.BodyLimits{}))
		if err != nil {
			t.Fatal(name, err)
		}
		if !reflect.DeepEqual(vs, want) {
			t.Errorf("%s: %+v", name, vs)
		}
		if r.Usage == nil || r.Usage.InputTokens != 9 || r.Usage.Reported != neutral.UsageInputTokens || string(r.Extra.Of(TextName)[memberByType]) != `{"binary":[1, 0, 1]}` {
			t.Errorf("%s: %+v", name, r)
		}
	}
	r := bedrocktest.ResponseRoundTrip(t, endpoint(textCodec{}), body)
	if len(r.Vectors) != 1 {
		t.Errorf("%+v", r)
	}
	bedrocktest.ResponseRoundTrip(t, endpoint(textCodec{}), bedrocktest.Read(t, "testdata/response_g1.json"))
	// binary only: no float record, the list kept
	r = bedrocktest.ResponseRoundTrip(t, endpoint(textCodec{}), bedrocktest.Read(t, "testdata/response_binary.json"))
	if len(r.Vectors) != 0 || r.Usage.InputTokens != 9 {
		t.Errorf("%+v", r)
	}
	// an answer from another dialect: the float vector as embedding
	out, err := textCodec{}.EncodeResponse(&neutral.EmbeddingResponse{Vectors: want, Usage: &neutral.Usage{InputTokens: 4, Reported: neutral.UsageInputTokens}}, wire.ResponseOptions{})
	if err != nil || string(out.Body) != `{"embedding":[0.031115104,-0.032478657,0.10006265],"inputTextTokenCount":4}` {
		t.Errorf("%s %v", out.Body, err)
	}
	// a record the body has no place for is a loss
	diag := &wire.Diagnosis{}
	if _, err := (textCodec{}).EncodeResponse(&neutral.EmbeddingResponse{Vectors: append(want, neutral.Vector{Input: 0, Type: neutral.VectorInt8, Dimensions: 1, Int8: []int8{1}})},
		wire.ResponseOptions{Diag: diag}); err != nil || len(diag.Issues) == 0 {
		t.Errorf("losses %v %v", diag.Issues, err)
	}
	// cut short
	_, _, err = readAll(textCodec{}.NewEmbeddingBodyReader(bytes.NewReader(body[:40]), wire.BodyLimits{}))
	if !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("truncated: %v", err)
	}
	// a record over the bound
	_, _, err = readAll(textCodec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{Record: 8}))
	if !errors.Is(err, wire.ErrEventTooLarge) {
		t.Errorf("too large: %v", err)
	}
	bedrocktest.Errors(t, endpoint(textCodec{}))
}

func TestScanBody(t *testing.T) {
	s, err := textCodec{}.ScanBody(bedrocktest.Read(t, "testdata/response_v2.json"))
	if err != nil || s.Usage == nil || s.Usage.InputTokens != 9 || s.Model.End != 0 {
		t.Errorf("%+v %v", s, err)
	}
	if (textCodec{}).ReportsModel() {
		t.Error("the body names no model")
	}
}

func TestMultimodal(t *testing.T) {
	r := bedrocktest.RequestRoundTrip(t, endpoint(mmCodec{}), invoke("amazon.titan-embed-image-v1", "mm_request_text.json", t))
	if *r.Dimensions != 256 || r.Inputs[0].Parts[0].Type != neutral.PartText {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.RequestRoundTrip(t, endpoint(mmCodec{}), invoke("amazon.titan-embed-image-v1", "mm_request_image.json", t))
	if p := r.Inputs[0].Parts[0]; p.Type != neutral.PartImage || string(p.Media.Data) != "\x89PNG\r\n\x1a\n" {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, endpoint(mmCodec{}), r, wire.EncodeOptions{})

	// a text and an image: one fused input; the image goes as base64 of its bytes
	png := bedrocktest.PNG()
	fused := &neutral.EmbeddingRequest{Model: "amazon.titan-embed-image-v1", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a dog"}, png}}}}
	out, d := dialecttest.Encode(t, endpoint(mmCodec{}), fused, wire.EncodeOptions{})
	if len(d.Issues) != 0 || string(out.Body.Flat()) != `{"inputText":"a dog","inputImage":"`+base64.StdEncoding.EncodeToString(png.Media.Data)+`"}` {
		t.Errorf("%s %v", out.Body.Flat(), d.Issues)
	}
	// an image by URL, a second text, an int8 vector, normalization: no place for them
	bad := &neutral.EmbeddingRequest{Model: "m", Types: []neutral.VectorType{neutral.VectorInt8}, Normalize: new(bool), Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{
		{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://example.com/a.png"}}, {Type: neutral.PartText, Text: "a"}, {Type: neutral.PartText, Text: "b"}}}}}
	d = &wire.Diagnosis{}
	mmCodec{}.CheckRequest(bad, wire.EncodeOptions{}, d)
	if len(d.Issues) != 4 || !dialecttest.Has(d, "inputs[0].parts[0]", "media_source_unrepresentable") || !dialecttest.Has(d, "inputs[0].parts[2]", "input_unrepresentable") ||
		!dialecttest.Has(d, "types[0]", "value_unrepresentable") || !dialecttest.Has(d, "normalize", "field_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}

	resp := bedrocktest.ResponseRoundTrip(t, endpoint(mmCodec{}), bedrocktest.Read(t, "testdata/mm_response.json"))
	if len(resp.Vectors) != 1 || resp.Usage.InputTokens != 9 {
		t.Errorf("%+v", resp)
	}
	// message reports an error during generation: kept
	resp = bedrocktest.ResponseRoundTrip(t, endpoint(mmCodec{}), []byte(`{"embedding":[0.5],"inputTextTokenCount":1,"message":"an error"}`))
	if string(resp.Extra.Of(MultimodalName)["message"]) != `"an error"` {
		t.Errorf("%+v", resp)
	}
	bedrocktest.Errors(t, endpoint(mmCodec{}))
	if paths := (mmCodec{}).FieldPaths(); len(paths) != 1 || paths[0].Field != "embeddingConfig.outputEmbeddingLength" {
		t.Errorf("%+v", paths)
	}
}

// embeddingsByType is a member of Titan Text V2's answer only: Titan Multimodal's decoder reads no
// vector from it (an answer with nothing else has no embedding), and keeps it as it came where it comes
// beside the embedding, so that the answer encodes again with nothing lost.
func TestMultimodalHasNoEmbeddingsByType(t *testing.T) {
	if _, err := (mmCodec{}).DecodeResponse(wire.JSONResponse([]byte(`{"inputTextTokenCount":9,"embeddingsByType":{"binary":[1,0,1]}}`))); err == nil {
		t.Error("an answer of embeddingsByType alone decoded as Titan Multimodal's")
	}
	body := `{"embedding":[0.5,0.25],"inputTextTokenCount":9,"embeddingsByType":{"binary":[1,0]}}`
	r, err := (mmCodec{}).DecodeResponse(wire.JSONResponse([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	d := &wire.Diagnosis{}
	w, err := (mmCodec{}).EncodeResponse(r, wire.ResponseOptions{Diag: d})
	if err != nil || len(d.Issues) > 0 {
		t.Fatalf("%v %v", err, d.Issues)
	}
	if !strings.Contains(string(w.Body), `"embeddingsByType":{"binary":[1,0]}`) {
		t.Errorf("wrote %s", w.Body)
	}
}
