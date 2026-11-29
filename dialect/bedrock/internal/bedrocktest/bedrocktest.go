// Package bedrocktest holds the checks the Bedrock codecs share in their tests: wire round trips, errors,
// and checking requests against real catalog offers.
package bedrocktest

import (
	"bytes"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Read reads a test file.
func Read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RequestRoundTrip decodes a request and encodes it again without a model: the decoded request must have
// no issue, and path, method and body must come back the same.
func RequestRoundTrip[Req, Resp any](t *testing.T, c wire.Endpoint[Req, Resp], w *wire.Inbound) *Req {
	t.Helper()
	r, err := c.DecodeRequest(w)
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Errorf("issues on a round trip: %v", d.Issues)
	}
	out, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	if out.Path != w.Path || out.Method != w.Method {
		t.Errorf("request %s %s, want %s %s", out.Method, out.Path, w.Method, w.Path)
	}
	jsontest.Same(t, "request", w.Body, out.Body.Flat())
	return r
}

// ResponseRoundTrip decodes a 200 response and encodes it again: the bodies must be the same.
func ResponseRoundTrip[Req, Resp any](t *testing.T, c wire.Endpoint[Req, Resp], body []byte) *Resp {
	t.Helper()
	r, err := c.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatalf("decode response: %v", err)
	}
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatalf("encode response: %v", err)
	}
	jsontest.Same(t, "response", body, out.Body)
	return r
}

// Errors checks that an error with x-amzn-errortype decodes to its kind and encodes back with it.
func Errors[Req, Resp any](t *testing.T, c wire.Endpoint[Req, Resp]) {
	t.Helper()
	e := c.DecodeError(&wire.Response{Status: 400, Headers: http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/"}},
		Body: []byte(`{"message":"Malformed input request, please reformat your input and try again."}`)})
	if e.Type != "ValidationException" || e.Status != 400 || e.Message == "" {
		t.Errorf("decoded error %+v", e)
	}
	w := c.EncodeError(e)
	if w.Status != 400 || w.Headers.Get("X-Amzn-Errortype") != "ValidationException" || string(w.Body) != `{"message":"Malformed input request, please reformat your input and try again."}` {
		t.Errorf("encoded error %+v %s", w, w.Body)
	}
}

// Offer returns the model of the Amazon Bedrock offer that names the wire id, as the dialect serves it.
func Offer(t *testing.T, id, dialectName string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := cat.Provider("amazon")
	if !ok {
		t.Fatal("no amazon provider")
	}
	o, ok := p.Offer(id)
	if !ok {
		t.Fatalf("amazon has no offer %s", id)
	}
	m, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	v, err := m.For(dialectName)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Model returns the catalog model id (one Amazon publishes itself, with no offer file), as the dialect
// serves it.
func Model(t *testing.T, id, dialectName string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatalf("%s is not in the catalog", id)
	}
	v, err := m.For(dialectName)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Want is an expected issue: its path, and words its message contains.
type Want struct {
	Path, Says string
}

// Check checks a request for a codec and target (opt), takes every issue's first action and encodes the
// result (dialecttest.Encode: no issue of the dialect's scope may be left); it fails unless the issues are
// exactly want, in any order (none when want is empty). It returns the encoding and the diagnosis.
func Check[Req, Resp any](t *testing.T, what string, c wire.Endpoint[Req, Resp], req *Req, opt wire.EncodeOptions, want ...Want) (*wire.Outbound, *wire.Diagnosis) {
	t.Helper()
	w, d := dialecttest.Encode(t, c, req, opt)
	if len(d.Issues) != len(want) {
		t.Fatalf("%s: issues %v, want %v", what, d.Issues, want)
	}
	for _, x := range want {
		found := false
		for _, is := range d.Issues {
			found = found || is.Path == x.Path && strings.Contains(is.Message, x.Says)
		}
		if !found {
			t.Errorf("%s: no issue %s: ...%s... in %v", what, x.Path, x.Says, d.Issues)
		}
	}
	return w, d
}

// NoAllocs fails unless checking a request the codec finds nothing in allocates nothing (nor finds
// anything).
func NoAllocs[Req, Resp any](t *testing.T, c wire.Endpoint[Req, Resp], req *Req, opt wire.EncodeOptions) {
	t.Helper()
	d := &wire.Diagnosis{}
	if raceEnabled {
		return // the race detector changes allocation counts
	}
	if n := testing.AllocsPerRun(10, func() { c.CheckRequest(req, opt, d) }); n != 0 || len(d.Issues) != 0 {
		t.Errorf("checking allocates %v times; issues %v", n, d.Issues)
	}
}

// Hi is a conversation of one user message saying hi.
func Hi() []neutral.Message {
	return []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}
}

// PNG is an image part holding a PNG signature.
func PNG() neutral.Part {
	return neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte("\x89PNG\r\n\x1a\n")}}
}

// ChunkStream renders model stream events as an InvokeModelWithResponseStream body, one chunk each.
func ChunkStream(t *testing.T, events [][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	for _, e := range events {
		if err := runtime.WriteChunk(&buf, e); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}
