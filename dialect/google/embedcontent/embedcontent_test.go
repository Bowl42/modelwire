package embedcontent

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The request examples are the publisher's own REST samples, as JSON (the shell quoting removed):
//   - embedRef: https://aistudio.google.com/api-reference/embeddings/embed-content.md
//   - batchRef: https://aistudio.google.com/api-reference/embeddings/batch-embed-contents.md (edited: the
//     sample's trailing commas after each request and the last element removed, which JSON does not allow)
//   - guideTop, guideImage, guideFused, guideBatch: https://aistudio.google.com/docs/embeddings.md (the
//     image's base64 shell variable replaced by "iVBORw0KGgo=", the first bytes of a PNG)

// The samples are in testdata (the crosstest matrix reads them too).
var (
	embedRef   = sample("request_embed_reference.json")
	batchRef   = sample("request_batch_reference.json")
	guideTop   = sample("request_guide_top_level.json")
	guideImage = sample("request_guide_image.json")
	guideFused = sample("request_guide_fused.json")
	guideBatch = sample("request_guide_batch.json")
	oneBody    = sample("response_embed.json")
	batchBody  = sample("response_batch.json")
)

func sample(name string) string {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(b))
}

func in(path, body string) *wire.Inbound {
	return &wire.Inbound{Method: "POST", Path: path, Body: []byte(body)}
}

func decode(t *testing.T, path, body string) *neutral.EmbeddingRequest {
	t.Helper()
	r, err := codec{}.DecodeRequest(in(path, body))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// roundTrip encodes r, decodes what it encoded, and encodes that again: the bytes must agree.
func roundTrip(t *testing.T, r *neutral.EmbeddingRequest) *wire.Outbound {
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
	back, err := codec{}.DecodeRequest(out.Inbound())
	if err != nil {
		t.Fatalf("%v\n%s", err, out.Body.Flat())
	}
	again, err := codec{}.EncodeRequest(back, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Body.Flat(), again.Body.Flat()) || out.Path != again.Path {
		t.Fatalf("not byte-equal:\n%s %s\n%s %s", out.Path, out.Body.Flat(), again.Path, again.Body.Flat())
	}
	return out
}

func TestEmbedContentReference(t *testing.T) {
	r := decode(t, "v1beta/models/gemini-embedding-001:embedContent", embedRef)
	if r.Model != "gemini-embedding-001" || len(r.Inputs) != 1 || r.Inputs[0].Parts[0].Text != "What is the meaning of life?" {
		t.Fatalf("%+v", r)
	}
	out := roundTrip(t, r)
	want := `{"model":"models/gemini-embedding-001","content":{"parts":[{"text":"What is the meaning of life?"}]}}`
	if got := string(out.Body.Flat()); got != want || out.Path != "v1beta/models/gemini-embedding-001:embedContent" {
		t.Fatalf("%s %s", out.Path, got)
	}
}

func TestBatchEmbedContentsReference(t *testing.T) {
	r := decode(t, "v1beta/models/gemini-embedding-001:batchEmbedContents", batchRef)
	if len(r.Inputs) != 3 || r.Inputs[2].Parts[0].Text != "How does the brain work?" {
		t.Fatalf("%+v", r)
	}
	out := roundTrip(t, r)
	if out.Path != "v1beta/models/gemini-embedding-001:batchEmbedContents" ||
		strings.Count(string(out.Body.Flat()), `"model":"models/gemini-embedding-001"`) != 3 {
		t.Fatalf("%s %s", out.Path, out.Body.Flat())
	}
	// one request read from batchEmbedContents is written as a batch again
	one := decode(t, "v1beta/models/gemini-embedding-001:batchEmbedContents", `{"requests":[{"model":"models/gemini-embedding-001","content":{"parts":[{"text":"x"}]}}]}`)
	if out := roundTrip(t, one); !strings.HasSuffix(out.Path, ":batchEmbedContents") {
		t.Fatal(out.Path)
	}
}

func TestGuideExamples(t *testing.T) {
	// the guide writes output_dimensionality at the request's top level (the reference puts it in
	// embedContentConfig): read as the dimensions, and written there again
	r := decode(t, "v1beta/models/gemini-embedding-2:embedContent", guideTop)
	if r.Dimensions == nil || *r.Dimensions != 768 || len(r.Extra.Of(Name)) != 0 {
		t.Fatalf("%+v", r)
	}
	out := roundTrip(t, r)
	if got := string(out.Body.Flat()); got != `{"model":"models/gemini-embedding-2","content":{"parts":[{"text":"What is the meaning of life?"}]},"outputDimensionality":768}` {
		t.Fatal(got)
	}
	// the guide's gemini-embedding-001 sample with a top-level taskType
	r = decode(t, "v1beta/models/gemini-embedding-001:embedContent", `{"taskType":"SEMANTIC_SIMILARITY","content":{"parts":[{"text":"a"}]}}`)
	if r.Purpose != "similarity" {
		t.Fatalf("%+v", r)
	}
	roundTrip(t, r)

	r = decode(t, "v1beta/models/gemini-embedding-2:embedContent", guideImage)
	p := r.Inputs[0].Parts[0]
	if p.Type != neutral.PartImage || p.Media.MIMEType != "image/png" || len(p.Media.Data) != 8 {
		t.Fatalf("%+v", p)
	}
	out = roundTrip(t, r)
	if got := string(out.Body.Flat()); got != `{"model":"models/gemini-embedding-2","content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgo="}}]}}` {
		t.Fatal(got)
	}

	r = decode(t, "v1beta/models/gemini-embedding-2:embedContent", guideFused)
	if len(r.Inputs) != 1 || len(r.Inputs[0].Parts) != 2 {
		t.Fatalf("a fused input: %+v", r.Inputs)
	}
	roundTrip(t, r)

	r = decode(t, "v1beta/models/gemini-embedding-2:batchEmbedContents", guideBatch)
	if len(r.Inputs) != 2 || r.Inputs[1].Parts[0].Type != neutral.PartImage {
		t.Fatalf("%+v", r.Inputs)
	}
	roundTrip(t, r)
}

// The inline media's base64 is a lazy segment of the body: the body aliases the media's bytes.
func TestMediaIsLazyBase64(t *testing.T) {
	data := []byte("RIFF....WAVE")
	r := &neutral.EmbeddingRequest{Model: "gemini-embedding-2", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{
		{Type: neutral.PartAudio, Media: &neutral.Media{MIMEType: "audio/wav", Data: data}}}}}}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	before := string(out.Body.Flat())
	data[0] = 'X'
	if string(out.Body.Flat()) == before {
		t.Fatal("the body copied the media's bytes")
	}
}

func TestConfig(t *testing.T) {
	dims := 768
	r := &neutral.EmbeddingRequest{Model: "gemini-embedding-001", Purpose: "similarity", Dimensions: &dims, Truncate: "auto",
		Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}, Title: "T"}}}
	r.Extra.Set(Name, "embedContentConfig", json.RawMessage(`{"documentOcr":true}`))
	out := roundTrip(t, r)
	want := `{"model":"models/gemini-embedding-001","content":{"parts":[{"text":"a"}]},"embedContentConfig":{"title":"T","taskType":"SEMANTIC_SIMILARITY","autoTruncate":true,"outputDimensionality":768,"documentOcr":true}}`
	if got := string(out.Body.Flat()); got != want {
		t.Fatal(got)
	}
	back, _ := codec{}.DecodeRequest(out.Inbound())
	if back.Purpose != "similarity" || *back.Dimensions != 768 || back.Truncate != "auto" || back.Inputs[0].Title != "T" {
		t.Fatalf("%+v", back)
	}
}

// A batch whose requests differ in a config member keeps it per input; the members they agree on are the
// request's.
func TestBatchConfigs(t *testing.T) {
	body := `{"requests":[
 {"model":"models/gemini-embedding-001","content":{"parts":[{"text":"q"}]},"embedContentConfig":{"taskType":"RETRIEVAL_QUERY","outputDimensionality":256}},
 {"model":"models/gemini-embedding-001","content":{"parts":[{"text":"d"}]},"embedContentConfig":{"taskType":"RETRIEVAL_DOCUMENT","title":"D","outputDimensionality":256}}]}`
	r := decode(t, "v1beta/models/gemini-embedding-001:batchEmbedContents", body)
	if r.Purpose != "" || r.Dimensions == nil || *r.Dimensions != 256 || r.Inputs[1].Title != "D" {
		t.Fatalf("%+v", r)
	}
	if got := string(r.Inputs[0].Extra.Of(Name)["embedContentConfig"]); got != `{"taskType":"RETRIEVAL_QUERY"}` {
		t.Fatalf("%s", r.Inputs[0].Extra.Of(Name)["embedContentConfig"])
	}
	out := roundTrip(t, r)
	for _, s := range []string{`"taskType":"RETRIEVAL_QUERY"`, `"taskType":"RETRIEVAL_DOCUMENT"`, `"title":"D"`} {
		if !strings.Contains(string(out.Body.Flat()), s) {
			t.Fatalf("no %s in %s", s, out.Body.Flat())
		}
	}
}

func TestStrict(t *testing.T) {
	for _, body := range []string{
		`{"model":"models/m","model":"models/m","content":{"parts":[{"text":"a"}]}}`,
		`{"content":{"parts":[{"text":"a"}]},"embedContentConfig":{"outputDimensionality":1,"output_dimensionality":2}}`,
		`{"content":{"parts":[{"text":"a","text":"b"}]}}`,
	} {
		if _, err := (codec{}).DecodeRequest(in("v1beta/models/m:embedContent", body)); err == nil {
			t.Errorf("no error for %s", body)
		}
	}
	if _, err := (codec{}).DecodeRequest(in("v1beta/models/m:embedContent", `{"model":"models/n","content":{"parts":[]}}`)); err == nil {
		t.Error("a body naming another model than its path")
	}
	if _, err := (codec{}).Peek(in("v1beta/models/m:embedContent", `{"model":"a","model":"b"}`)); err == nil {
		t.Error("Peek: model named twice")
	}
	p, err := codec{}.Peek(in("v1beta/models/gemini-embedding-2:embedContent", embedRef))
	if err != nil || p.Model != "gemini-embedding-2" {
		t.Fatal(p, err)
	}
}

func TestCheckRequest(t *testing.T) {
	no := false
	r := &neutral.EmbeddingRequest{Purpose: "nothing", Truncate: "end", Normalize: &no, Packing: neutral.PackBase64,
		Types: []neutral.VectorType{neutral.VectorInt8}, Instructions: "x",
		Inputs: []neutral.EmbeddingInput{{Tokens: []int{1}}, {Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{Data: []byte("x")}}}}}}
	var d wire.Diagnosis
	codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
	var got []string
	for _, is := range d.Issues {
		got = append(got, is.Path+" "+is.Code)
	}
	want := []string{"model field_required", "inputs[0].tokens field_unrepresentable", "inputs[1].parts[0] input_unrepresentable",
		"types[0] value_unsupported", "packing value_unsupported", "purpose value_unsupported", "truncate value_unsupported",
		"instructions field_unrepresentable", "normalize field_unrepresentable"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	// a clean request makes no issue and allocates nothing
	ok := &neutral.EmbeddingRequest{Model: "m", Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}}}
	if n := testing.AllocsPerRun(20, func() {
		var d wire.Diagnosis
		codec{}.CheckRequest(ok, wire.EncodeOptions{}, &d)
	}); n != 0 {
		t.Fatalf("%v allocations", n)
	}
}

// A purpose the model's catalog entry gives a value of its own takes it.
func TestModelPurpose(t *testing.T) {
	m := &catalog.Model{ID: "m", Embedding: &catalog.Embedding{Purposes: []catalog.EmbeddingPurpose{{Word: "query", Value: "CUSTOM_QUERY"}}}}
	r := &neutral.EmbeddingRequest{Model: "m", Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}}}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{Model: m})
	if err != nil || !strings.Contains(string(out.Body.Flat()), `"taskType":"CUSTOM_QUERY"`) {
		t.Fatalf("%v %s", err, out.Body.Flat())
	}
}

// The response samples (oneBody, batchBody) are built from the reference's response fields (embedding.values, embeddings,
// usageMetadata.promptTokenCount, promptTokenDetails): the pages show no example response.

func TestResponses(t *testing.T) {
	r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(oneBody)))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Vectors) != 1 || r.Vectors[0].Dimensions != 3 || r.Vectors[0].Float[1] != -0.25 || r.Usage.InputTokens != 8 ||
		r.Usage.InputByModality["text"] != 8 || r.Usage.Reported&neutral.UsageInputTokens == 0 || string(r.Usage.Raw) == "" {
		t.Fatalf("%+v %+v", r, r.Usage)
	}
	var d wire.Diagnosis
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: &d})
	if err != nil || string(w.Body) != oneBody || len(d.Issues) > 0 {
		t.Fatalf("%v %s %+v", err, w.Body, d.Issues)
	}
	r, err = codec{}.DecodeResponse(wire.JSONResponse([]byte(batchBody)))
	if err != nil || len(r.Vectors) != 2 || r.Vectors[1].Input != 1 || r.Vectors[1].Float[0] != 3 {
		t.Fatalf("%v %+v", err, r)
	}
	w, err = codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: &d})
	if err != nil || string(w.Body) != batchBody || len(d.Issues) > 0 {
		t.Fatalf("%v %s %+v", err, w.Body, d.Issues)
	}
	// what the dialect has no place for is a loss
	r.Failures = []neutral.InputFailure{{Input: 2, Error: &neutral.Error{Message: "x"}}}
	if _, err := (codec{}).EncodeResponse(r, wire.ResponseOptions{Diag: &d}); err != nil || len(d.Issues) == 0 {
		t.Fatalf("%v %+v", err, d.Issues)
	}
}

func TestBodyReader(t *testing.T) {
	br := codec{}.NewEmbeddingBodyReader(iotest.OneByteReader(strings.NewReader(batchBody)), wire.BodyLimits{})
	n := 0
	for {
		v, err := br.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if v.Input != n {
			t.Fatal(v.Input)
		}
		n++
	}
	resp, err := br.Response()
	if err != nil || n != 2 || resp.Usage.InputTokens != 10 || resp.Vectors != nil {
		t.Fatalf("%v %d %+v", err, n, resp)
	}
	// cut short
	br = codec{}.NewEmbeddingBodyReader(strings.NewReader(batchBody[:30]), wire.BodyLimits{})
	var last error
	for last == nil {
		_, last = br.Next()
	}
	if !errors.Is(last, wire.ErrTruncated) {
		t.Fatal(last)
	}
}

func TestBodyPatcher(t *testing.T) {
	sc, err := codec{}.ScanBody([]byte(oneBody))
	if err != nil || sc.Usage == nil || sc.Usage.InputTokens != 8 || sc.Model.End != 0 {
		t.Fatalf("%v %+v", err, sc)
	}
	out, err := codec{}.PatchBody(nil, []byte(oneBody), &patch.Patch{}, nil)
	if err != nil || string(out) != oneBody {
		t.Fatalf("%v %s", err, out)
	}
}

func TestErrors(t *testing.T) {
	// the error body of https://aistudio.google.com/docs/api-errors.md?generate-content=true's shape
	body := `{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`
	e := codec{}.DecodeError(&wire.Response{Status: 400, Body: []byte(body)})
	if e.Kind != neutral.ErrInvalidRequest || e.Type != "INVALID_ARGUMENT" || e.Origin != Name {
		t.Fatalf("%+v", e)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 400 || !strings.Contains(string(w.Body), `"status":"INVALID_ARGUMENT"`) {
		t.Fatalf("%d %s", w.Status, w.Body)
	}
}

func TestFieldPaths(t *testing.T) {
	ps := codec{}.FieldPaths()
	if v, ok := ps[0].Value(float64(3072), nil); !ok || v != 3072 {
		t.Fatal(v, ok)
	}
	if v, ok := ps[1].Value("RETRIEVAL_QUERY", nil); !ok || v != "query" {
		t.Fatal(v, ok)
	}
	if v, ok := ps[2].Value(false, nil); !ok || v != "none" {
		t.Fatal(v, ok)
	}
}
