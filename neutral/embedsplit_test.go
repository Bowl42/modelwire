package neutral

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

func textInputs(n int) []EmbeddingInput {
	in := make([]EmbeddingInput, n)
	for i := range in {
		in[i] = EmbeddingInput{Parts: []Part{{Type: PartText, Text: fmt.Sprint("text ", i)}}, Extra: Extra{"d": {"k": json.RawMessage(`1`)}}}
	}
	return in
}

// Every field but Inputs is copied to each request; inputs keep their order, are never split, and share
// their parts.
func TestSplitEmbeddings(t *testing.T) {
	dims, norm := 256, true
	req := &EmbeddingRequest{Model: "m", Inputs: textInputs(7), Dimensions: &dims, Types: []VectorType{VectorFloat, VectorInt8},
		Purpose: "query", Instructions: "i", Truncate: "end", Normalize: &norm, Packing: PackBase64, User: "u",
		Extra: Extra{"x": {"y": json.RawMessage(`2`)}}}
	p, err := SplitEmbeddings(req, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Requests) != 3 || !reflect.DeepEqual(p.Inputs, [][]int{{0, 1, 2}, {3, 4, 5}, {6}}) {
		t.Fatalf("%d requests, inputs %v", len(p.Requests), p.Inputs)
	}
	for k, r := range p.Requests {
		rest := *r
		rest.Inputs = req.Inputs
		if !reflect.DeepEqual(&rest, req) {
			t.Errorf("request %d: %+v, want the fields of %+v", k, r, req)
		}
		for j, in := range r.Inputs {
			orig := &req.Inputs[p.Inputs[k][j]]
			if &in.Parts[0] != &orig.Parts[0] {
				t.Errorf("request %d input %d: parts copied", k, j)
			}
		}
		if cap(r.Inputs) != len(r.Inputs) {
			t.Errorf("request %d: an append to its inputs would write over the next request's", k)
		}
	}
	// a request's inputs are its own values: setting one leaves req as it was
	p.Requests[0].Inputs[0].Title = "changed"
	if req.Inputs[0].Title != "" {
		t.Error("a request's input aliases the original")
	}
	if p, err := SplitEmbeddings(&EmbeddingRequest{Model: "m"}, 2); err != nil || len(p.Requests) != 1 || len(p.Requests[0].Inputs) != 0 {
		t.Errorf("no inputs: %+v %v", p, err)
	}
	if _, err := SplitEmbeddings(req, 0); err == nil {
		t.Error("n = 0 split")
	}
}

// Splitting costs the same few allocations whatever the size of the inputs' media.
func TestSplitEmbeddingsAllocations(t *testing.T) {
	req := &EmbeddingRequest{Inputs: textInputs(2048)}
	for i := range req.Inputs {
		req.Inputs[i].Parts = append(req.Inputs[i].Parts, Part{Type: PartImage, Media: &Media{Data: make([]byte, 1<<10)}})
	}
	n := testing.AllocsPerRun(10, func() { _, _ = SplitEmbeddings(req, 96) })
	if n > 6 {
		t.Errorf("%v allocations; want at most 6 (inputs, indices, plan, its two slices, the requests)", n)
	}
}

func vec(in int, typ VectorType, x float32) Vector {
	return Vector{Input: in, Type: typ, Dimensions: 1, Float: []float32{x}}
}

func plan3(t *testing.T) *EmbeddingPlan {
	p, err := SplitEmbeddings(&EmbeddingRequest{Model: "m", Inputs: textInputs(5)}, 2)
	if err != nil {
		t.Fatal(err)
	}
	return p // {0,1} {2,3} {4}
}

// Indices are mapped back; records come in input order, then in their order within their answer; usage
// is summed with Calls counting the requests, and Parts are each request's own.
func TestMerge(t *testing.T) {
	p := plan3(t)
	u := func(n int) *Usage {
		return &Usage{InputTokens: n, Reported: UsageInputTokens, Raw: json.RawMessage(fmt.Sprintf(`{"prompt_tokens":%d}`, n))}
	}
	resps := []*EmbeddingResponse{
		// by type: float for both inputs, then int8 for both
		{Model: "m", Packing: PackJSON, Origin: "o", Usage: u(3), Extra: Extra{"o": {"object": json.RawMessage(`"list"`), "id": json.RawMessage(`"a"`)}},
			Vectors: []Vector{vec(0, VectorFloat, 1), vec(1, VectorFloat, 2), vec(0, VectorInt8, 3), vec(1, VectorInt8, 4)}},
		{Model: "m", Packing: PackJSON, Origin: "o", Usage: u(5), Extra: Extra{"o": {"object": json.RawMessage(`"list"`), "id": json.RawMessage(`"b"`)}},
			Vectors:  []Vector{vec(1, VectorFloat, 6)},
			Failures: []InputFailure{{Input: 0, Error: &Error{Kind: ErrInvalidRequest, Message: "segment failed"}}}},
		{Model: "", Usage: u(7), Vectors: []Vector{vec(0, VectorFloat, 7)}},
	}
	m, err := p.Merge(resps, make([]error, 3))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range m.Vectors {
		got = append(got, fmt.Sprintf("%d%s%g", v.Input, v.Type, v.Float[0]))
	}
	if want := "0float1 0int83 1float2 1int84 3float6 4float7"; strings.Join(got, " ") != want {
		t.Errorf("records %s, want %s", strings.Join(got, " "), want)
	}
	if len(m.Failures) != 1 || m.Failures[0].Input != 2 || m.Failures[0].Error.Message != "segment failed" {
		t.Errorf("failures %+v", m.Failures)
	}
	if m.Model != "m" || m.Packing != PackJSON || m.Origin != "o" {
		t.Errorf("model %q packing %q origin %q", m.Model, m.Packing, m.Origin)
	}
	if m.Usage.InputTokens != 15 || m.Usage.Calls != 3 || m.Usage.Reported != UsageInputTokens || m.Usage.Raw != nil {
		t.Errorf("usage %+v", m.Usage)
	}
	if len(m.Parts) != 3 || m.Parts[0] != resps[0].Usage || m.Parts[2] != resps[2].Usage || string(m.Parts[1].Raw) != `{"prompt_tokens":5}` {
		t.Errorf("parts %+v", m.Parts)
	}
	if string(m.Extra.Of("o")["object"]) != `"list"` || m.Extra.Of("o")["id"] != nil {
		t.Errorf("extra %v: want the members the answers agree on", m.Extra)
	}
	// the answers are not changed, and the payloads are shared
	if resps[1].Vectors[0].Input != 1 || &m.Vectors[4].Float[0] != &resps[1].Vectors[0].Float[0] {
		t.Error("an answer changed, or a payload copied")
	}
}

// A failed request contributes one failure per input it carried; its error is the *Error in it, or one of
// kind other carrying the error as its cause. Usage counts it as a call that reported nothing.
func TestMergePartialFailure(t *testing.T) {
	p := plan3(t)
	upstream := &Error{Kind: ErrRateLimit, Status: 429, Message: "slow down"}
	cut := fmt.Errorf("reading: %w", io.ErrUnexpectedEOF)
	resps := []*EmbeddingResponse{nil, nil, {Model: "m", Usage: &Usage{InputTokens: 4, Reported: UsageInputTokens}, Vectors: []Vector{vec(0, VectorFloat, 1)}}}
	m, err := p.Merge(resps, []error{fmt.Errorf("request 0: %w", upstream), cut, nil})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Failures) != 4 {
		t.Fatalf("failures %+v", m.Failures)
	}
	for i, f := range m.Failures {
		if f.Input != i {
			t.Errorf("failure %d is of input %d", i, f.Input)
		}
	}
	if m.Failures[0].Error != upstream || m.Failures[1].Error != upstream {
		t.Errorf("the upstream's error is not kept: %+v", m.Failures[0].Error)
	}
	if e := m.Failures[2].Error; e.Kind != ErrOther || e.Message != cut.Error() || !errors.Is(e, io.ErrUnexpectedEOF) {
		t.Errorf("a transport error: %+v", e)
	}
	if len(m.Vectors) != 1 || m.Vectors[0].Input != 4 {
		t.Errorf("records %+v", m.Vectors)
	}
	if m.Usage.InputTokens != 4 || m.Usage.Calls != 3 || m.Usage.Reported != 0 {
		t.Errorf("usage %+v: want 3 calls, the failed ones reporting nothing", m.Usage)
	}
	if m.Parts[0] != nil || m.Parts[1] != nil || m.Parts[2] != resps[2].Usage {
		t.Errorf("parts %+v", m.Parts)
	}
}

// The merge is an error when every request failed, or when the answers contradict each other.
func TestMergeErrors(t *testing.T) {
	p := plan3(t)
	a, b := errors.New("a"), &Error{Kind: ErrServer, Message: "b"}
	_, err := p.Merge(make([]*EmbeddingResponse, 3), []error{a, b, a})
	var ne *Error
	if err == nil || !errors.Is(err, a) || !errors.As(err, &ne) || ne != b {
		t.Errorf("every request failed: %v", err)
	}
	ok := func(model string, packing Packing, v ...Vector) *EmbeddingResponse {
		return &EmbeddingResponse{Model: model, Packing: packing, Vectors: v}
	}
	for name, resps := range map[string][]*EmbeddingResponse{
		"models":   {ok("m", ""), ok("n", ""), ok("", "")},
		"packings": {ok("", PackJSON), ok("", PackBase64), ok("", "")},
		"index":    {ok("m", "", vec(2, VectorFloat, 1)), ok("m", ""), ok("m", "")},
		"job":      {ok("m", ""), {Job: &Job{ID: "j"}}, ok("m", "")},
		"missing":  {ok("m", ""), nil, ok("m", "")},
	} {
		if _, err := p.Merge(resps, make([]error, 3)); err == nil {
			t.Errorf("%s: merged", name)
		}
	}
	if _, err := p.Merge(make([]*EmbeddingResponse, 2), make([]error, 2)); err == nil {
		t.Error("two answers for three requests merged")
	}
	if _, err := p.Merge([]*EmbeddingResponse{ok("m", ""), ok("m", ""), ok("m", "")}, []error{nil, a, nil}); err == nil {
		t.Error("an answer and an error for one request merged")
	}
}

// A plan of one request merges to its answer, indices mapped, Usage its own and Parts nil; if it failed,
// the merge is its error.
func TestMergeOneRequest(t *testing.T) {
	p, _ := SplitEmbeddings(&EmbeddingRequest{Inputs: textInputs(2)}, 8)
	u := &Usage{InputTokens: 2}
	m, err := p.Merge([]*EmbeddingResponse{{Model: "m", Usage: u, Vectors: []Vector{vec(1, VectorFloat, 1), vec(0, VectorFloat, 2)}}}, []error{nil})
	if err != nil || m.Usage != u || m.Parts != nil || m.Vectors[0].Input != 0 {
		t.Errorf("%+v %v", m, err)
	}
	e := &Error{Kind: ErrServer}
	if _, err := p.Merge([]*EmbeddingResponse{nil}, []error{e}); err != e {
		t.Errorf("%v", err)
	}
}
