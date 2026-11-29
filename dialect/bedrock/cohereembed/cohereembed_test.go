package cohereembed

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The requests and answers are the examples of the Cohere Embed v4 page
// (https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-embed-v4.html: examples A and
// B, their "..." cut and the {{BASE64_PAGE_IMG}} placeholder replaced by the base64 of a PNG signature)
// and the code examples of the v3 page (.../model-parameters-embed-v3.html, the image placeholder
// likewise). response_by_type_kept.json is example A's answer shape with float, int8 and ubinary lists.

type endpoint = wire.Endpoint[neutral.EmbeddingRequest, neutral.EmbeddingResponse]

func invoke(t *testing.T, model, file string) *wire.Inbound {
	return &wire.Inbound{Method: "POST", Path: "model/" + model + "/invoke", Body: bedrocktest.Read(t, "testdata/"+file)}
}

func TestRequests(t *testing.T) {
	r := bedrocktest.RequestRoundTrip(t, endpoint(codec{}), invoke(t, "cohere.embed-v4:0", "v4_request_interleaved.json"))
	if r.Purpose != "document" || len(r.Inputs) != 1 || len(r.Inputs[0].Parts) != 2 || *r.Dimensions != 512 || r.Truncate != "end" ||
		r.Inputs[0].Parts[1].Media.MIMEType != "image/png" || string(r.Extra.Of(Name)["max_tokens"]) != "128000" {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, endpoint(codec{}), r, wire.EncodeOptions{})
	r = bedrocktest.RequestRoundTrip(t, endpoint(codec{}), invoke(t, "cohere.embed-v4:0", "v4_request_texts.json"))
	if len(r.Inputs) != 2 || r.Inputs[1].Parts[0].Text != "Actuarial loss triangles and reserving primer" {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.RequestRoundTrip(t, endpoint(codec{}), invoke(t, "cohere.embed-english-v3", "v3_request_texts.json"))
	if !reflect.DeepEqual(r.Types, []neutral.VectorType{neutral.VectorInt8, neutral.VectorFloat}) {
		t.Errorf("%+v", r)
	}
	// v3's input_type image names no registry purpose: it stays as written
	r = bedrocktest.RequestRoundTrip(t, endpoint(codec{}), invoke(t, "cohere.embed-english-v3", "v3_request_image.json"))
	if r.Purpose != "" || string(r.Extra.Of(Name)["input_type"]) != `"image"` || string(r.Inputs[0].Parts[0].Media.Data) != "\x89PNG\r\n\x1a\n" {
		t.Errorf("%+v", r)
	}

	// truncate words by family: the word read, else the model id's
	end := func(model string) string {
		r := &neutral.EmbeddingRequest{Model: model, Purpose: "query", Truncate: "end", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}}}
		w, _ := dialecttest.Encode(t, endpoint(codec{}), r, wire.EncodeOptions{})
		return string(w.Body.Flat())
	}
	if b := end("cohere.embed-v4:0"); !strings.Contains(b, `"truncate":"RIGHT"`) {
		t.Errorf("v4: %s", b)
	}
	if b := end("us.cohere.embed-multilingual-v3"); !strings.Contains(b, `"truncate":"END"`) {
		t.Errorf("v3: %s", b)
	}
	arn := &neutral.EmbeddingRequest{Model: "arn:aws:bedrock:us-east-1:123456789012:provisioned-model/abc", Purpose: "query", Truncate: "start",
		Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(arn, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "truncate_family_unknown" {
		t.Errorf("issues %v", d.Issues)
	}

	// the undocumented vector types, a purpose input_type lacks, no purpose at all, a URL image,
	// a fused input and texts with images on v3
	img := neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://example.com/a.png"}}
	bad := &neutral.EmbeddingRequest{Model: "cohere.embed-v4:0", Purpose: "code_query", Types: []neutral.VectorType{neutral.VectorUbinary},
		Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{img}}}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(bad, wire.EncodeOptions{}, d)
	if len(d.Issues) != 3 || !dialecttest.Has(d, "types[0]", "value_unrepresentable") || !strings.Contains(d.Issues[2].Message+d.Issues[1].Message+d.Issues[0].Message, "not documented") ||
		!dialecttest.Has(d, "purpose", "value_unrepresentable") || !dialecttest.Has(d, "inputs[0].parts[0]", "media_source_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
	v3 := &neutral.EmbeddingRequest{Model: "cohere.embed-english-v3", Inputs: []neutral.EmbeddingInput{
		{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}, bedrocktest.PNG()}}, {Parts: []neutral.Part{bedrocktest.PNG()}}}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(v3, wire.EncodeOptions{}, d)
	if len(d.Issues) != 3 || !dialecttest.Has(d, "purpose", "purpose_required") || !dialecttest.Has(d, "inputs[0]", "input_parts_unrepresentable") ||
		!dialecttest.Has(d, "inputs", "inputs_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
	for _, body := range []string{`{"input_type":"search_query","texts":["a"],"images":["data:image/png;base64,AA=="]}`,
		`{"input_type":"search_query","texts":["a"],"texts":["b"]}`, `{"input_type":"search_query","texts":["a"],"truncate":"MIDDLE"}`} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Method: "POST", Path: "model/cohere.embed-v4:0/invoke", Body: []byte(body)}); err == nil {
			t.Errorf("decoded %s", body)
		}
	}
}

// Encoded and read back: the same request, images as data URIs.
func TestRequestsBack(t *testing.T) {
	dims := 512
	img := &neutral.Media{MIMEType: "image/png", Data: []byte{1, 2, 3}}
	for _, r := range []*neutral.EmbeddingRequest{
		{Model: "cohere.embed-v4:0", Purpose: "document", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}},
			Types: []neutral.VectorType{neutral.VectorFloat, neutral.VectorInt8}, Dimensions: &dims, Truncate: "none"},
		{Model: "cohere.embed-v4:0", Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartImage, Media: img}}}}},
		{Model: "cohere.embed-v4:0", Purpose: "clustering", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "caption"}, {Type: neutral.PartImage, Media: img}}}}},
	} {
		w, d := dialecttest.Encode(t, endpoint(codec{}), r, wire.EncodeOptions{})
		if len(d.Issues) > 0 || w.Path != "model/cohere.embed-v4:0/invoke" {
			t.Errorf("%s %v", w.Path, d.Issues)
		}
		back, err := codec{}.DecodeRequest(w.Inbound())
		if err != nil {
			t.Fatal(err)
		}
		back.Extra = nil // the truncate word read
		if !reflect.DeepEqual(back, r) {
			t.Errorf("%s read back as\n%+v\nwant\n%+v", w.Body.Flat(), back, r)
		}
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

// The by-type form: one record per documented type and input, in the body's order; the ubinary list,
// whose shape is not documented, kept as it came.
func TestRecordsByType(t *testing.T) {
	body := bedrocktest.Read(t, "testdata/response_by_type_kept.json")
	for name, wrap := range map[string]func(io.Reader) io.Reader{"whole": func(r io.Reader) io.Reader { return r }, "one byte": iotest.OneByteReader} {
		vs, r, err := readAll(codec{}.NewEmbeddingBodyReader(wrap(bytes.NewReader(body)), wire.BodyLimits{}))
		if err != nil {
			t.Fatal(name, err)
		}
		want := []neutral.Vector{
			{Input: 0, Type: neutral.VectorFloat, Dimensions: 4, Float: []float32{0.0135, -0.0272, 0.5, -1}},
			{Input: 1, Type: neutral.VectorFloat, Dimensions: 4, Float: []float32{0.0047, 0.0189, 0, 2.5}},
			{Input: 0, Type: neutral.VectorInt8, Dimensions: 4, Int8: []int8{7, -3, 127, -128}},
			{Input: 1, Type: neutral.VectorInt8, Dimensions: 4, Int8: []int8{0, 1, -1, 2}},
		}
		if !reflect.DeepEqual(vs, want) {
			t.Errorf("%s: records\n%+v\nwant\n%+v", name, vs, want)
		}
		x := r.Extra.Of(Name)
		if r.Vectors != nil || r.Packing != neutral.PackJSON || r.Usage != nil || string(x["id"]) != `"836a33cc-61ec-4e65-afaf-c4628171a315"` ||
			len(x["texts"]) == 0 || string(x["@response_type"]) != `"embeddings_by_type"` || string(x["embeddings"]) != `{"ubinary":[[255], [3]]}` {
			t.Errorf("%s: response %+v", name, r)
		}
	}
	bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), body)
}

func TestResponses(t *testing.T) {
	r := bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), bedrocktest.Read(t, "testdata/v4_response_interleaved.json"))
	if len(r.Vectors) != 1 || r.Vectors[0].Type != neutral.VectorInt8 || r.Vectors[0].Int8[1] != -3 {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), bedrocktest.Read(t, "testdata/v4_response_floats.json"))
	if len(r.Vectors) != 2 || r.Vectors[1].Input != 1 || r.Vectors[1].Float[1] != 0.0189 {
		t.Errorf("%+v", r)
	}
	// an answer from elsewhere: floats alone as embeddings_floats, with int8 by type
	f := neutral.Vector{Type: neutral.VectorFloat, Dimensions: 1, Float: []float32{0.5}}
	w, err := codec{}.EncodeResponse(&neutral.EmbeddingResponse{Vectors: []neutral.Vector{f}}, wire.ResponseOptions{})
	if err != nil || string(w.Body) != `{"embeddings":[[0.5]],"response_type":"embeddings_floats"}` {
		t.Errorf("%s %v", w.Body, err)
	}
	w, err = codec{}.EncodeResponse(&neutral.EmbeddingResponse{Vectors: []neutral.Vector{f, {Type: neutral.VectorInt8, Dimensions: 1, Int8: []int8{-1}}}}, wire.ResponseOptions{})
	if err != nil || string(w.Body) != `{"embeddings":{"float":[[0.5]],"int8":[[-1]]},"response_type":"embeddings_by_type"}` {
		t.Errorf("%s %v", w.Body, err)
	}
	// a record of an undocumented type is a loss
	diag := &wire.Diagnosis{}
	if _, err := (codec{}).EncodeResponse(&neutral.EmbeddingResponse{Vectors: []neutral.Vector{f, {Type: neutral.VectorUbinary, Dimensions: 8, Bits: []byte{1}}}},
		wire.ResponseOptions{Diag: diag}); err != nil || len(diag.Issues) == 0 {
		t.Errorf("losses %v %v", diag.Issues, err)
	}
	for _, bad := range []string{
		`{"embeddings":{"int8":[[128]]}}`,
		`{"embeddings":{"float":[[1]],"float":[[2]]}}`,
		`{"embeddings":"x"}`,
		`{"id":"x"}`,
		`{"embeddings":[[1]],"embeddings":[[1]]}`,
	} {
		if _, _, err := readAll(codec{}.NewEmbeddingBodyReader(strings.NewReader(bad), wire.BodyLimits{})); err == nil {
			t.Errorf("%s: read", bad)
		}
	}
	bedrocktest.Errors(t, endpoint(codec{}))
}

// Records are borrowed: one type's next record reuses the buffer; Clone keeps its values.
func TestRecordsAreBorrowed(t *testing.T) {
	r := codec{}.NewEmbeddingBodyReader(bytes.NewReader(bedrocktest.Read(t, "testdata/response_by_type_kept.json")), wire.BodyLimits{})
	first, _ := r.Next()
	kept, borrowed := first.Clone(), first.Float
	second, _ := r.Next()
	if &borrowed[0] != &second.Float[0] || kept.Float[0] != 0.0135 {
		t.Errorf("buffer not reused, or the clone changed: %v", kept.Float)
	}
}

// A body cut anywhere is an error wrapping wire.ErrTruncated and io.ErrUnexpectedEOF.
func TestTruncated(t *testing.T) {
	body := bytes.TrimSpace(bedrocktest.Read(t, "testdata/response_by_type_kept.json"))
	for n := range len(body) {
		_, _, err := readAll(codec{}.NewEmbeddingBodyReader(bytes.NewReader(body[:n]), wire.BodyLimits{}))
		if !errors.Is(err, wire.ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("cut at %d: %v", n, err)
		}
	}
}

// bigByType is a by-type body of n inputs of dims dimensions: float and int8.
func bigByType(n, dims int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"id":"x","embeddings":{`)
	for k, typ := range []string{"float", "int8"} {
		if k > 0 {
			buf.WriteByte(',')
		}
		fmt.Fprintf(&buf, `"%s":[`, typ)
		for i := range n {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.WriteByte('[')
			for j := range dims {
				if j > 0 {
					buf.WriteByte(',')
				}
				if typ == "float" {
					fmt.Fprintf(&buf, "%g", float32(i*dims+j)/1e4-0.5)
				} else {
					fmt.Fprintf(&buf, "%d", (i+j)%256-128)
				}
			}
			buf.WriteByte(']')
		}
		buf.WriteByte(']')
	}
	buf.WriteString(`},"response_type":"embeddings_by_type","texts":["a"]}`)
	return buf.Bytes()
}

// Reading allocates per body, not per record.
func TestRecordAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector allocates")
	}
	per := func(body []byte) float64 {
		return testing.AllocsPerRun(5, func() {
			r := codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{})
			for {
				if _, err := r.Next(); err != nil {
					break
				}
			}
		})
	}
	small, large := per(bigByType(4, 64)), per(bigByType(96, 64))
	if large > small {
		t.Errorf("%v allocations for 96 inputs of two types, %v for 4: want no allocation per record", large, small)
	}
}

// What the reader holds at once is one record of each element type and its 64 KB buffer.
func TestMemoryBudget(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector allocates")
	}
	const dims, slack = 1536, 1 << 10
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	body := bigByType(96, dims)
	budget := int64(4*dims+dims) + 64<<10
	warm := codec{}.NewEmbeddingBodyReader(bytes.NewReader(bigByType(2, 16)), wire.BodyLimits{})
	for {
		if _, err := warm.Next(); err != nil {
			break
		}
	}
	var before, now runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&before)
	var peak int64
	r := codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{})
	for n := 0; ; n++ {
		_, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if n%8 == 0 {
			runtime.GC()
			runtime.ReadMemStats(&now)
			peak = max(peak, int64(now.HeapAlloc)-int64(before.HeapAlloc))
		}
	}
	runtime.KeepAlive(r)
	if peak > budget+slack {
		t.Errorf("peak live %d bytes; budget %d", peak, budget)
	}
}
