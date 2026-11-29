package novaembed

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The requests are the examples of the Nova user guides
// (https://docs.aws.amazon.com/nova/latest/userguide/nova-embeddings.html: the synchronous text and the
// asynchronous video; https://docs.aws.amazon.com/nova/latest/nova2-userguide/embeddings.html: the
// batch record's modelInput, a text in S3 with its bucket owner). sync_response.json is the guide's
// output, its "..." cut. The result files are the schema's Asynchronous Output shapes
// (https://docs.aws.amazon.com/nova/latest/userguide/embeddings-schema.html) with values put in.

type endpoint = wire.Endpoint[neutral.EmbeddingRequest, neutral.EmbeddingResponse]

const model = "amazon.nova-2-multimodal-embeddings-v1:0"

func invoke(t *testing.T, file string) *wire.Inbound {
	return &wire.Inbound{Method: "POST", Path: "model/" + model + "/invoke", Body: bedrocktest.Read(t, "testdata/"+file)}
}

func TestRequests(t *testing.T) {
	r := bedrocktest.RequestRoundTrip(t, endpoint(codec{}), invoke(t, "sync_text.json"))
	if r.Purpose != "document" || *r.Dimensions != 3072 || r.Truncate != "end" || r.Inputs[0].Parts[0].Text != "Hello, World!" || r.Deferred {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, endpoint(codec{}), r, wire.EncodeOptions{})
	r = bedrocktest.RequestRoundTrip(t, endpoint(codec{}), invoke(t, "sync_text_s3.json"))
	if p := r.Inputs[0].Parts[0]; p.Type != neutral.PartDocument || p.Media.URL != "s3://batch-inference-input-bucket/text_001.txt" || p.Media.MIMEType != "text/plain" {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, endpoint(codec{}), r, wire.EncodeOptions{})

	start := &wire.Inbound{Method: "POST", Path: "async-invoke", Body: bedrocktest.Read(t, "testdata/async_video.json")}
	r = bedrocktest.RequestRoundTrip(t, endpoint(codec{}), start)
	if !r.Deferred || r.Output.URL != "s3://amzn-s3-demo-bucket" || r.Model != model || r.Inputs[0].Parts[0].Media.MIMEType != "video/mp4" ||
		r.Inputs[0].Parts[0].Media.URL != "s3://amzn-s3-demo-bucket/path/to/video.mp4" || string(r.Inputs[0].Extra.Of(Name)["embeddingMode"]) != `"AUDIO_VIDEO_COMBINED"` {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, endpoint(codec{}), r, wire.EncodeOptions{})
	if p, err := (codec{}).Peek(start); err != nil || p.Model != model {
		t.Errorf("peek %+v %v", p, err)
	}

	// the job without its output location, segmentation or embedding mode; inline bytes; a purpose the
	// schema has no value for
	video := neutral.Part{Type: neutral.PartVideo, Media: &neutral.Media{MIMEType: "video/mp4", Data: []byte{0}}}
	bad := &neutral.EmbeddingRequest{Model: model, Deferred: true, Purpose: "code_query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{video}}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(bad, wire.EncodeOptions{}, d)
	if len(d.Issues) != 5 || !dialecttest.Has(d, "output", "output_required") || !dialecttest.Has(d, "inputs[0].parts[0]", "media_source_unrepresentable") ||
		!dialecttest.Has(d, "inputs[0].extra[bedrock.nova_embeddings][embeddingMode]", "embedding_mode_required") ||
		!dialecttest.Has(d, "inputs[0].extra[bedrock.nova_embeddings][segmentationConfig]", "segmentation_required") ||
		!dialecttest.Has(d, "purpose", "value_unrepresentable") || !strings.Contains(d.Issues[1].Message+d.Issues[0].Message, "not documented") {
		t.Errorf("issues %v", d.Issues)
	}
	// text without truncation, no purpose, two inputs; a fused input
	two := &neutral.EmbeddingRequest{Model: model, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}, {Parts: []neutral.Part{{Type: neutral.PartText, Text: "b"}}}}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(two, wire.EncodeOptions{}, d)
	if len(d.Issues) != 2 || !dialecttest.Has(d, "inputs", "inputs_unrepresentable") || !dialecttest.Has(d, "purpose", "purpose_required") {
		t.Errorf("issues %v", d.Issues)
	}
	one := &neutral.EmbeddingRequest{Model: model, Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(one, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "truncate_required" {
		t.Errorf("issues %v", d.Issues)
	}
	fused := &neutral.EmbeddingRequest{Model: model, Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"},
		{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", URL: "s3://b/a.png"}}}}}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(fused, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "input_parts_unrepresentable" || d.Issues[0].Actions[0].Key != "split" {
		t.Errorf("issues %v", d.Issues)
	}

	// an image from S3: its format word; mpg read is written back as mpg
	img := &neutral.EmbeddingRequest{Model: model, Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/jpeg", URL: "s3://b/a.jpg"}}}}}}
	w, _ := dialecttest.Encode(t, endpoint(codec{}), img, wire.EncodeOptions{})
	if string(w.Body.Flat()) != `{"taskType":"SINGLE_EMBEDDING","singleEmbeddingParams":{"embeddingPurpose":"GENERIC_RETRIEVAL","image":{"format":"jpeg","source":{"s3Location":{"uri":"s3://b/a.jpg"}}}}}` {
		t.Errorf("%s", w.Body.Flat())
	}
	mpg := `{"taskType":"SINGLE_EMBEDDING","singleEmbeddingParams":{"embeddingPurpose":"VIDEO_RETRIEVAL","video":{"format":"mpg","source":{"s3Location":{"uri":"s3://b/a.mpg"}},"embeddingMode":"AUDIO_VIDEO_SEPARATE"}}}`
	r = bedrocktest.RequestRoundTrip(t, endpoint(codec{}), &wire.Inbound{Method: "POST", Path: "model/" + model + "/invoke", Body: []byte(mpg)})
	if r.Purpose != "" || string(r.Extra.Of(Name)["embeddingPurpose"]) != `"VIDEO_RETRIEVAL"` || r.Inputs[0].Parts[0].Media.MIMEType != "video/mpeg" {
		t.Errorf("%+v", r)
	}
	for _, body := range []string{
		`{"taskType":"SEGMENTED_EMBEDDING","singleEmbeddingParams":{"text":{"value":"a"}}}`,
		`{"taskType":"SINGLE_EMBEDDING","singleEmbeddingParams":{"text":{"value":"a"},"image":{"format":"png"}}}`,
		`{"taskType":"SINGLE_EMBEDDING","singleEmbeddingParams":{"image":{"format":"tiff"}}}`,
		`{"taskType":"SINGLE_EMBEDDING","taskType":"SINGLE_EMBEDDING","singleEmbeddingParams":{}}`,
	} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Method: "POST", Path: "model/" + model + "/invoke", Body: []byte(body)}); err == nil {
			t.Errorf("decoded %s", body)
		}
	}
	// a source of a form the schema does not show is kept as it came
	kept := `{"taskType":"SINGLE_EMBEDDING","singleEmbeddingParams":{"embeddingPurpose":"GENERIC_INDEX","image":{"format":"png","source":{"bytes":"AAAA"}}}}`
	r = bedrocktest.RequestRoundTrip(t, endpoint(codec{}), &wire.Inbound{Method: "POST", Path: "model/" + model + "/invoke", Body: []byte(kept)})
	if string(r.Inputs[0].Extra.Of(Name)["source"]) != `{"bytes":"AAAA"}` {
		t.Errorf("%+v", r.Inputs[0])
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

func TestResponses(t *testing.T) {
	body := bedrocktest.Read(t, "testdata/sync_response.json")
	want := []neutral.Vector{{Type: neutral.VectorFloat, Dimensions: 3, Float: []float32{0.031115104, 0.032478657, 0.10006265}, Modality: "text"}}
	for name, wrap := range map[string]func(io.Reader) io.Reader{"whole": func(r io.Reader) io.Reader { return r }, "one byte": iotest.OneByteReader} {
		vs, r, err := readAll(codec{}.NewEmbeddingBodyReader(wrap(bytes.NewReader(body)), wire.BodyLimits{}))
		if err != nil || !reflect.DeepEqual(vs, want) || r.Job != nil || r.Usage != nil {
			t.Errorf("%s: %+v %+v %v", name, vs, r, err)
		}
	}
	bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), body)
	// two records (AUDIO_VIDEO_SEPARATE), a truncated text
	r := bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), []byte(`{"embeddings":[{"embeddingType":"VIDEO","embedding":[0.5]},{"embeddingType":"AUDIO","embedding":[0.25]}]}`))
	if len(r.Vectors) != 2 || r.Vectors[1].Modality != "audio" || r.Vectors[1].Input != 0 {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), []byte(`{"embeddings":[{"embeddingType":"TEXT","embedding":[0.5],"truncatedCharLength":8192}]}`))
	if r.Vectors[0].Truncated == nil || !*r.Vectors[0].Truncated {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), []byte(`{"embeddings":[{"embeddingType":"AUDIO_VIDEO_COMBINED","embedding":[0.5]}]}`))
	if r.Vectors[0].Modality != "fusion" {
		t.Errorf("%+v", r)
	}
	// the job: started, then done
	r = bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), []byte(`{"invocationArn":"arn:aws:bedrock:us-east-1:111122223333:async-invoke/g7ur3b32a10n"}`))
	if r.Job == nil || r.Job.Status != neutral.JobPending || r.Job.ID != "arn:aws:bedrock:us-east-1:111122223333:async-invoke/g7ur3b32a10n" {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.ResponseRoundTrip(t, endpoint(codec{}), []byte(`{"invocationArn":"arn:aws:bedrock:us-east-1:111122223333:async-invoke/g7ur3b32a10n","outputDataConfig":{"s3OutputDataConfig":{"s3Uri":"s3://amzn-s3-demo-bucket/g7ur3b32a10n"}},"status":"Completed"}`))
	if r.Job.Status != neutral.JobCompleted || r.Job.Output.URL != "s3://amzn-s3-demo-bucket/g7ur3b32a10n" {
		t.Errorf("%+v", r)
	}
	if id, ok := (codec{}).DecodePoll((codec{}).EncodePoll(r.Job.ID).Inbound()); !ok || id != r.Job.ID {
		t.Errorf("poll %s %v", id, ok)
	}
	// a record naming no modality cannot be written
	if _, err := (codec{}).EncodeResponse(&neutral.EmbeddingResponse{Vectors: []neutral.Vector{{Type: neutral.VectorFloat, Float: []float32{1}}}}, wire.ResponseOptions{}); err == nil {
		t.Error("wrote a record without embeddingType")
	}
	_, _, err := readAll(codec{}.NewEmbeddingBodyReader(bytes.NewReader(body[:30]), wire.BodyLimits{}))
	if !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("truncated: %v", err)
	}
	bedrocktest.Errors(t, endpoint(codec{}))
}

func TestResultFiles(t *testing.T) {
	r, err := codec{}.ReadResultFile(bytes.NewReader(bedrocktest.Read(t, "testdata/embedding-video.jsonl")), http.Header{}, wire.BodyLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Vectors) != 2 || *r.Vectors[1].Span.EndSeconds != 29.5 || r.Vectors[1].Float[1] != 0.75 || string(r.Vectors[1].Extra.Of(Name)["segmentIndex"]) != "1" ||
		len(r.Failures) != 1 || r.Failures[0].Error.Reason != neutral.ReasonModeration || r.Failures[0].Error.Type != "RAI_VIOLATION_INPUT_IMAGE_DEFLECTION" {
		t.Errorf("%+v", r)
	}
	var gz bytes.Buffer
	z := gzip.NewWriter(&gz)
	z.Write(bedrocktest.Read(t, "testdata/embedding-text.jsonl"))
	z.Close()
	r, err = codec{}.ReadResultFile(&gz, http.Header{"Content-Encoding": {"gzip"}}, wire.BodyLimits{})
	if err != nil || len(r.Vectors) != 1 || *r.Vectors[0].Span.EndChar != 800 || !*r.Vectors[0].Truncated {
		t.Errorf("%+v %v", r, err)
	}
	r, err = codec{}.ReadResultFile(bytes.NewReader(bedrocktest.Read(t, "testdata/segmented-embedding-result.json")), http.Header{}, wire.BodyLimits{})
	if err != nil || len(r.Vectors) != 0 || len(r.Failures) != 1 || r.Failures[0].Error.Kind != neutral.ErrServer || r.Extra.Of(Name)["embeddingResults"] == nil {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := (codec{}).ReadResultFile(bytes.NewReader(bedrocktest.Read(t, "testdata/embedding-video.jsonl")), http.Header{}, wire.BodyLimits{Record: 4}); !errors.Is(err, wire.ErrEventTooLarge) {
		t.Errorf("too large: %v", err)
	}
	if _, err := (codec{}).ReadResultFile(strings.NewReader(`{"embedding":[1,`), http.Header{}, wire.BodyLimits{}); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("truncated: %v", err)
	}
}
