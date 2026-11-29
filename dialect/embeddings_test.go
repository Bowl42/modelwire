package dialect_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	cohereembed "github.com/Bowl42/modelwire/dialect/bedrock/cohereembed"
	openaiembed "github.com/Bowl42/modelwire/dialect/openai/embeddings"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// closeTracker is a body that reports whether it was closed.
type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

func answer(status int, body string) (*http.Response, *closeTracker) {
	b := &closeTracker{Reader: strings.NewReader(body)}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: b, ContentLength: -1}, b
}

// openAIVectors is an OpenAI embeddings answer of n vectors of dims values, base64; value j of vector i
// is i*dims+j.
func openAIVectors(n, dims int) string {
	var buf strings.Builder
	buf.WriteString(`{"object":"list","data":[`)
	var raw []byte
	for i := range n {
		if i > 0 {
			buf.WriteByte(',')
		}
		v := make([]float32, dims)
		for j := range v {
			v[j] = float32(i*dims + j)
		}
		raw = wire.AppendLittleEndianFloats(raw[:0], v)
		fmt.Fprintf(&buf, `{"object":"embedding","index":%d,"embedding":"%s"}`, i, base64.StdEncoding.EncodeToString(raw))
	}
	fmt.Fprintf(&buf, `],"model":"text-embedding-3-large","usage":{"prompt_tokens":%d,"total_tokens":%d}}`, 3*n, 3*n)
	return buf.String()
}

// ReadEmbeddings yields whole records, borrowed until the next Next, then the rest of the answer.
func TestReadEmbeddings(t *testing.T) {
	resp, body := answer(200, openAIVectors(3, 4))
	b, err := openaiembed.Embeddings.ReadEmbeddings(resp)
	if err != nil {
		t.Fatal(err)
	}
	if b.Vector() != nil {
		t.Error("a record before Next")
	}
	var kept []neutral.Vector
	var prev []float32
	for b.Next() {
		v := b.Vector()
		if prev != nil && &prev[0] != &v.Float[0] {
			t.Error("the reader does not reuse its buffer")
		}
		prev = v.Float
		kept = append(kept, v.Clone())
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 3 || kept[0].Float[3] != 3 || kept[2].Input != 2 || kept[2].Float[0] != 8 {
		t.Errorf("records %+v", kept)
	}
	if b.Vector() != nil {
		t.Error("a record after the last")
	}
	r, err := b.Response()
	if err != nil || r.Vectors != nil || r.Usage.InputTokens != 9 || r.Usage.Raw == nil || r.Packing != neutral.PackBase64 {
		t.Errorf("response %+v %v", r, err)
	}
	b.Close()
	if !body.closed {
		t.Error("Close does not close the body")
	}
}

// Mixed types in one body come out as separate records, in the body's order (Cohere v4 documents float
// and int8).
func TestReadEmbeddingsMixedTypes(t *testing.T) {
	resp, _ := answer(200, `{"id":"x","embeddings":{"float":[[0.5,1],[2,3]],"int8":[[1,-1],[0,2]]},"response_type":"embeddings_by_type"}`)
	b, err := cohereembed.Embeddings.ReadEmbeddings(resp)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for b.Next() {
		v := b.Vector()
		got = append(got, fmt.Sprintf("%d:%s/%d", v.Input, v.Type, v.Dimensions))
	}
	if b.Err() != nil {
		t.Fatal(b.Err())
	}
	if want := "0:float/2 1:float/2 0:int8/2 1:int8/2"; strings.Join(got, " ") != want {
		t.Errorf("records %s, want %s", strings.Join(got, " "), want)
	}
}

// An error status is the upstream's error; a body cut short wraps ErrTruncated; a record over WithMaxEvent
// wraps ErrEventTooLarge; members over WithMaxBody, ErrBodyTooLarge; a dialect without a body reader is
// unsupported.
func TestReadEmbeddingsErrors(t *testing.T) {
	resp, _ := answer(429, `{"error":{"message":"slow down","type":"rate_limit_exceeded"}}`)
	_, err := openaiembed.Embeddings.ReadEmbeddings(resp)
	var ne *neutral.Error
	if !errors.As(err, &ne) || ne.Kind != neutral.ErrRateLimit || ne.Message != "slow down" {
		t.Errorf("error status: %v", err)
	}
	full := openAIVectors(2, 64)
	resp, _ = answer(200, full[:len(full)/2])
	b, err := openaiembed.Embeddings.ReadEmbeddings(resp)
	if err != nil {
		t.Fatal(err)
	}
	for b.Next() {
	}
	if !errors.Is(b.Err(), dialect.ErrTruncated) || !errors.Is(b.Err(), io.ErrUnexpectedEOF) {
		t.Errorf("cut body: %v", b.Err())
	}
	if _, err := b.Response(); err == nil {
		t.Error("the response of a cut body")
	}
	resp, _ = answer(200, full)
	b, _ = openaiembed.Embeddings.ReadEmbeddings(resp, dialect.WithMaxEvent(100))
	for b.Next() {
	}
	if !errors.Is(b.Err(), dialect.ErrEventTooLarge) {
		t.Errorf("record over WithMaxEvent: %v", b.Err())
	}
	resp, _ = answer(200, full)
	b, _ = openaiembed.Embeddings.ReadEmbeddings(resp, dialect.WithMaxBody(10))
	if _, err := b.Response(); !errors.Is(err, dialect.ErrBodyTooLarge) {
		t.Errorf("members over WithMaxBody: %v", err)
	}
	resp, body := answer(200, `{}`)
	images, err := dialect.Lookup[*dialect.Images]("openai.images_generations")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := images.ReadEmbeddings(resp); !errors.Is(err, errors.ErrUnsupported) || !body.closed {
		t.Errorf("a dialect without a body reader: %v", err)
	}
}

// The P-4 path end to end: a request of 5 inputs split into requests of 2, each sent; the second fails
// with a rate limit; the answers read record by record and merged: the failed request's inputs listed as
// failures with the upstream's error, the records mapped back to the original inputs, usage summed with
// every request counted and each request's own kept in Parts.
func TestSplitReadMerge(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		n := len(req.Input)
		if calls == 2 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_exceeded"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, openAIVectors(n, 3))
	}))
	defer srv.Close()
	inputs := make([]neutral.EmbeddingInput, 5)
	for i := range inputs {
		inputs[i] = neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartText, Text: fmt.Sprint("text ", i)}}}
	}
	plan, err := neutral.SplitEmbeddings(&neutral.EmbeddingRequest{Model: "text-embedding-3-large", Inputs: inputs, Packing: neutral.PackBase64}, 2)
	if err != nil {
		t.Fatal(err)
	}
	resps := make([]*neutral.EmbeddingResponse, len(plan.Requests))
	errs := make([]error, len(plan.Requests))
	for k, req := range plan.Requests {
		hr, _, err := openaiembed.Embeddings.NewRequest(context.Background(), req, dialect.WithBaseURL(srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(hr)
		if err != nil {
			t.Fatal(err)
		}
		b, err := openaiembed.Embeddings.ReadEmbeddings(resp)
		if err != nil {
			errs[k] = err
			continue
		}
		var vs []neutral.Vector
		for b.Next() {
			vs = append(vs, b.Vector().Clone())
		}
		r, err := b.Response()
		b.Close()
		if err != nil {
			t.Fatal(err)
		}
		r.Vectors = vs
		resps[k] = r
	}
	m, err := plan.Merge(resps, errs)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range m.Vectors {
		got = append(got, fmt.Sprint(v.Input))
	}
	if strings.Join(got, " ") != "0 1 4" {
		t.Errorf("records of inputs %v", got)
	}
	if len(m.Failures) != 2 || m.Failures[0].Input != 2 || m.Failures[1].Input != 3 || m.Failures[0].Error.Kind != neutral.ErrRateLimit {
		t.Errorf("failures %+v", m.Failures)
	}
	if m.Usage.InputTokens != 9 || m.Usage.Calls != 3 || len(m.Parts) != 3 || m.Parts[1] != nil || !bytes.Contains(m.Parts[2].Raw, []byte(`"prompt_tokens":3`)) {
		t.Errorf("usage %+v, parts %+v", m.Usage, m.Parts)
	}
	if m.Model != "text-embedding-3-large" || m.Packing != neutral.PackBase64 {
		t.Errorf("model %q packing %q", m.Model, m.Packing)
	}
}
