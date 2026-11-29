package metallama

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: request.json is the body of AWS's Llama 3 InvokeModel example (model-parameters-meta.html),
// verbatim; response.json and stream.jsonl are assembled from the response fields that page documents
// (a stream chunk carries them, as AWS's SDK examples read it; Bedrock adds its invocation metrics to
// the last chunk).

const model = "meta.llama3-3-70b-instruct-v1:0"

func registered(t *testing.T) wire.Codec {
	t.Helper()
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRequest(t *testing.T) {
	w := &wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, false), Body: dialecttest.Read(t, "testdata/request.json")}
	r := dialecttest.RequestRoundTrip(t, registered(t), w, nil)
	if r.Model != model || len(r.Messages) != 1 || *r.MaxOutputTokens != 512 {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, registered(t), r, wire.EncodeOptions{})
	// a conversation that is not one prompt is invalid, and refused
	r.System = []neutral.Part{{Type: neutral.PartText, Text: "Be brief."}}
	d := &wire.Diagnosis{}
	registered(t).CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "one_turn_required" || d.Issues[0].Kind != wire.Invalid || len(d.Issues[0].Actions) != 0 {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := registered(t).EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("system instructions taken without a template")
	}
	// images, the Llama 3.2 input, go as base64
	img := &neutral.Request{Model: model, Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "What is this?"}, {Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte("\x89PNG\r\n\x1a\n")}}}}}}
	out, d := dialecttest.Encode(t, registered(t), img, wire.EncodeOptions{})
	if len(d.Issues) != 0 || !bytes.Contains(out.Body.Flat(), []byte(`"images":["iVBORw0KGgo="]`)) {
		t.Errorf("%s %v", out.Body.Flat(), d.Issues)
	}
	// an image by URL has no place; a second text is not one prompt; the body has no seed
	seed := int64(1)
	img.Seed = &seed
	img.Messages[0].Parts = append(img.Messages[0].Parts, neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://example.com/a.png"}})
	d = &wire.Diagnosis{}
	registered(t).CheckRequest(img, wire.EncodeOptions{}, d)
	if len(d.Issues) != 2 || !dialecttest.Has(d, "messages[0].parts[2]", "media_source_unrepresentable") || !dialecttest.Has(d, "seed", "field_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
	img.Messages[0].Parts = append(img.Messages[0].Parts, neutral.Part{Type: neutral.PartText, Text: "more"})
	d = &wire.Diagnosis{}
	registered(t).CheckRequest(img, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "messages[0].parts[3]", "prompt_not_one_text") {
		t.Errorf("issues %v", d.Issues)
	}
}

func TestResponse(t *testing.T) {
	r := dialecttest.ResponseRoundTrip(t, registered(t), dialecttest.Read(t, "testdata/response.json"), nil)
	if r.StopReason != neutral.StopEnd || r.Usage.InputTokens != 31 || r.Usage.OutputTokens != 24 {
		t.Errorf("%+v", r)
	}
}

func stream(t *testing.T) ([]byte, [][]byte) {
	t.Helper()
	var lines [][]byte
	for _, l := range strings.Split(strings.TrimSpace(string(dialecttest.Read(t, "testdata/stream.jsonl"))), "\n") {
		lines = append(lines, []byte(l))
	}
	all := bedrocktest.ChunkStream(t, lines)
	return all, lines
}

func TestStream(t *testing.T) {
	all, lines := stream(t)
	c := registered(t)
	r := dialecttest.StreamRoundTrip(t, c, all)
	if r.Parts[0].Text != "\n\nA 'hello world' program checks that a toolchain works." || r.StopReason != neutral.StopEnd ||
		r.Usage.InputTokens != 31 || r.Usage.OutputTokens != 14 || r.Extra.Of(Name)[runtime.MetricsField] == nil {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	d := c.NewEventDecoder(bytes.NewReader(all), wire.StreamContext{})
	if _, err := d.Next(); err != nil || d.Raw().Name != "chunk" || !bytes.HasPrefix(d.Raw().Data, []byte(`{"generation"`)) {
		t.Errorf("raw %+v %v", d.Raw(), err)
	}
	head := bedrocktest.ChunkStream(t, lines[:2])
	for _, cut := range [][]byte{head, all[:len(all)-5]} {
		dialecttest.Truncated(t, c, cut)
	}
	var buf bytes.Buffer
	buf.Write(head)
	if err := runtime.WriteException(&buf, Name, &neutral.Error{Kind: neutral.ErrTimeout, Type: "ModelTimeoutException", Message: "timed out", Origin: Name}); err != nil {
		t.Fatal(err)
	}
	es := dialecttest.Events(t, c, &buf)
	if last := es[len(es)-1]; last.Type != neutral.EventError || last.Error.Kind != neutral.ErrTimeout {
		t.Errorf("last %+v", last)
	}
}

func TestErrors(t *testing.T) {
	e := registered(t).DecodeError(&wire.Response{Status: 400, Headers: http.Header{"X-Amzn-Errortype": {"ValidationException"}},
		Body: []byte(`{"message":"Malformed input request"}`)})
	if e.Kind != neutral.ErrInvalidRequest || e.Origin != Name {
		t.Errorf("%+v", e)
	}
}
