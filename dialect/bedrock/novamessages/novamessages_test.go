package novamessages

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: request.json is the request body of the Nova user guide's InvokeModelWithResponseStream
// example (using-invoke-api.html), verbatim; request_reasoning.json is the Nova 2 guide's request with
// the reasoningConfig of complete-request-schema.html added; response.json and stream.jsonl are
// assembled from the response fields the guides read and the stream event types they list.

const model = "us.amazon.nova-lite-v1:0"

func registered(t *testing.T) wire.Codec {
	t.Helper()
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRequests(t *testing.T) {
	c := registered(t)
	r := dialecttest.RequestRoundTrip(t, c, &wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, true),
		Body: dialecttest.Read(t, "testdata/request.json")}, nil)
	if !r.Stream || *r.TopK != 20 || *r.MaxOutputTokens != 500 || len(r.System) != 1 {
		t.Errorf("%+v", r)
	}
	r.TopK = nil // the Converse shapes are checked as they are: a request with topK is copied without it
	bedrocktest.NoAllocs(t, c, r, wire.EncodeOptions{})
	r = dialecttest.RequestRoundTrip(t, c, &wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, false),
		Body: dialecttest.Read(t, "testdata/request_reasoning.json")}, nil)
	if r.Thinking == nil || r.Thinking.Mode != "enabled" || r.Thinking.Level != "low" {
		t.Errorf("%+v", r.Thinking)
	}
	r.Messages[0].Parts = append(r.Messages[0].Parts, neutral.Part{Type: neutral.PartDocument, Media: &neutral.Media{MIMEType: "application/pdf", Data: []byte("%PDF")}})
	n := len(r.Messages[0].Parts)
	w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
	if len(d.Issues) != 1 || !dialecttest.Has(d, fmt.Sprintf("messages[0].parts[%d]", n-1), "part_document") || bytes.Contains(w.Body.Flat(), []byte("document")) {
		t.Errorf("%s %v", w.Body.Flat(), d.Issues)
	}
	if len(r.Messages[0].Parts) != n {
		t.Error("the request changed")
	}
}

func TestResponse(t *testing.T) {
	r := dialecttest.ResponseRoundTrip(t, registered(t), dialecttest.Read(t, "testdata/response.json"), nil)
	if r.Origin != Name || r.StopReason != neutral.StopEnd || r.Usage.InputTokens != 34 {
		t.Errorf("%+v", r)
	}
}

func TestStream(t *testing.T) {
	var lines [][]byte
	for _, l := range strings.Split(strings.TrimSpace(string(dialecttest.Read(t, "testdata/stream.jsonl"))), "\n") {
		lines = append(lines, []byte(l))
	}
	all := bedrocktest.ChunkStream(t, lines)
	c := registered(t)
	r := dialecttest.StreamRoundTrip(t, c, all)
	if r.Parts[0].Text != "The tents went up just before the rain." || r.StopReason != neutral.StopEnd || r.Usage.OutputTokens != 11 ||
		r.Extra.Of(Name)[runtime.MetricsField] == nil {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	d := c.NewEventDecoder(bytes.NewReader(all), wire.StreamContext{})
	if e, err := d.Next(); err != nil || e.Type != neutral.EventStart || e.Response.Origin != Name ||
		d.Raw().Name != "chunk" || !bytes.Contains(d.Raw().Data, []byte("messageStart")) {
		t.Errorf("%+v %+v %v", e, d.Raw(), err)
	}
	head := bedrocktest.ChunkStream(t, lines[:5])
	for _, cut := range [][]byte{head, all[:len(all)-5]} {
		dialecttest.Truncated(t, c, cut)
	}
	var buf bytes.Buffer
	buf.Write(head[:0])
	first := bedrocktest.ChunkStream(t, lines[:3])
	buf.Write(first)
	if err := runtime.WriteException(&buf, Name, &neutral.Error{Kind: neutral.ErrServer, Type: "ModelStreamErrorException", Message: "stream failed", Origin: Name}); err != nil {
		t.Fatal(err)
	}
	es := dialecttest.Events(t, c, &buf)
	if last := es[len(es)-1]; last.Type != neutral.EventError || last.Error.Type != "ModelStreamErrorException" {
		t.Errorf("last %+v", last)
	}
}
