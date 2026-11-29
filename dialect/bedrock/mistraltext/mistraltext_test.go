package mistraltext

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

// Samples: request.json is the body of AWS's Mistral 7B Instruct example
// (model-parameters-mistral-text-completion.html), verbatim; response.json and stream.jsonl are
// assembled from the response shape that page documents (a stream chunk has the same shape, as AWS's
// SDK examples read it; Bedrock adds its invocation metrics to the last chunk).

const model = "mistral.mistral-7b-instruct-v0:2"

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
	if r.Model != model || *r.MaxOutputTokens != 400 || *r.TopK != 50 {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, registered(t), r, wire.EncodeOptions{})
	// an image has no place in the prompt; the action removes it
	img := *r
	img.Messages = []neutral.Message{{Role: neutral.RoleUser, Parts: append([]neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte("x")}}}, r.Messages[0].Parts...)}}
	out, d := dialecttest.Encode(t, registered(t), &img, wire.EncodeOptions{})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "messages[0].parts[0]", "part_image") || bytes.Contains(out.Body.Flat(), []byte("image")) {
		t.Errorf("%s %v", out.Body.Flat(), d.Issues)
	}
	// a conversation is not one prompt: invalid, and refused
	r.Messages = append(r.Messages, neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartText, Text: "x"}}})
	d = &wire.Diagnosis{}
	registered(t).CheckRequest(r, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "messages", "one_turn_required") {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := registered(t).EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("a conversation taken without a template")
	}
}

func TestResponse(t *testing.T) {
	r := dialecttest.ResponseRoundTrip(t, registered(t), dialecttest.Read(t, "testdata/response.json"), nil)
	if r.StopReason != neutral.StopEnd || r.Parts[0].Text == "" {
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
	if r.Parts[0].Text != " Use find: find . -maxdepth 1 -name '*.txt' -mtime -30" || r.StopReason != neutral.StopEnd ||
		r.Usage.InputTokens != 38 || r.Usage.OutputTokens != 21 || r.Extra.Of(Name)[runtime.MetricsField] == nil {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	d := c.NewEventDecoder(bytes.NewReader(all), wire.StreamContext{})
	if _, err := d.Next(); err != nil || d.Raw().Name != "chunk" || !bytes.HasPrefix(d.Raw().Data, []byte(`{"outputs"`)) {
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
