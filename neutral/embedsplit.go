package neutral

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"slices"
)

// EmbeddingPlan is a request split into requests of at most n inputs each (SplitEmbeddings), never
// splitting an input: what a caller sends when a request has more inputs than a model takes in one call
// (embedding.max_inputs), or when a dialect takes one input per call. Merge puts the answers back
// together as the answer to the request that was split.
type EmbeddingPlan struct {
	// Requests are the requests to send, in order.
	Requests []*EmbeddingRequest
	// Inputs[k][j] is the original index of input j of request k.
	Inputs [][]int
}

// SplitEmbeddings splits req into requests of at most n inputs each, in order: request k carries the
// inputs from k*n on. Every field but Inputs is copied to each request as it is (a shallow copy: the
// pointers, the Types slice and the Extra map are shared with req), and each input is copied as a value
// whose Parts, Tokens and Extra are shared, never copied: a split of inputs of megabytes of media
// allocates one array of inputs and one of indices, whatever their size. The requests and req are to be
// read, not changed in place (Apply returns a changed copy). A request of no inputs is one request of no
// inputs. n < 1 is an error.
func SplitEmbeddings(req *EmbeddingRequest, n int) (*EmbeddingPlan, error) {
	if n < 1 {
		return nil, fmt.Errorf("split embeddings: %d inputs per request; want at least 1", n)
	}
	total := len(req.Inputs)
	count := max(1, (total+n-1)/n)
	inputs := slices.Clone(req.Inputs) // one array for every request's inputs, so that no request aliases req's
	index := make([]int, total)
	for i := range index {
		index[i] = i
	}
	p := &EmbeddingPlan{Requests: make([]*EmbeddingRequest, count), Inputs: make([][]int, count)}
	parts := make([]EmbeddingRequest, count)
	for k := range count {
		from, to := min(k*n, total), min((k+1)*n, total)
		parts[k] = *req
		parts[k].Inputs = inputs[from:to:to]
		p.Requests[k] = &parts[k]
		p.Inputs[k] = index[from:to:to]
	}
	return p, nil
}

// Merge combines the answers to a plan's requests, in plan order, into the answer to the request that
// was split: resps[k] is the answer to request k, or errs[k] the error that request ended with
// (len(resps) == len(errs) == len(p.Requests); exactly one of resps[k] and errs[k] is set).
//
//   - Indices: every record's Input and every Failures entry's Input is mapped back to its index in the
//     original request (Inputs).
//   - Order: records are ordered by original input, then by their order within their answer (a stable
//     sort: an answer giving its records type by type, as Cohere's by-type form does, comes out input by
//     input); failures likewise.
//   - Partial failure: a request that failed contributes one InputFailure per input it carried, with its
//     error: the *Error errors.As finds in it, else an Error of kind ErrOther whose Message is the
//     error's text and whose Cause is the error (map a transport error with dialect.ErrorOf first to
//     classify it). The merged answer succeeds with the failures listed.
//   - The merged answer is an error only when every request failed (the error then wraps every
//     request's error, errors.Join, in plan order), or when the answers contradict each other: different
//     models, different packings, a record or failure of an input its request did not carry, or a job
//     (a pending job's answer has no records to merge; poll it to its end first).
//   - Usage: neutral.Sum folded over the answers' usages, a failed request's being nil, so that Calls
//     counts every request of the plan (a failed call may still have been billed; its usage is unknown);
//     nil when no answer reported usage. Parts is each request's own usage, as it reported it (with its
//     Raw), in plan order, nil for a failed request or one that reported none.
//   - Model, Packing and Origin come from the answers (the ones that state them); Extra keeps the
//     members every answer that has Extra agrees on, and drops those they differ in (a per-call id): the
//     answers keep theirs.
//
// The merged answer's records are copies of the answers' records whose payloads are shared, not
// copied. A plan of one request merges to that answer with its indices mapped, Parts nil and Usage the
// answer's own.
func (p *EmbeddingPlan) Merge(resps []*EmbeddingResponse, errs []error) (*EmbeddingResponse, error) {
	if len(resps) != len(p.Requests) || len(errs) != len(p.Requests) || len(p.Inputs) != len(p.Requests) {
		return nil, fmt.Errorf("merge embeddings: %d answers and %d errors for a plan of %d requests", len(resps), len(errs), len(p.Requests))
	}
	out := &EmbeddingResponse{}
	failed := 0
	records, failures := 0, 0
	for k, r := range resps {
		switch {
		case errs[k] != nil && r != nil:
			return nil, fmt.Errorf("merge embeddings: request %d has both an answer and an error", k)
		case errs[k] != nil:
			failed++
			failures += len(p.Inputs[k])
			continue
		case r == nil:
			return nil, fmt.Errorf("merge embeddings: request %d has neither an answer nor an error", k)
		case r.Job != nil:
			return nil, fmt.Errorf("merge embeddings: request %d answered with a job, not records", k)
		}
		if err := agree(&out.Model, r.Model, "model", k); err != nil {
			return nil, err
		}
		if err := agree((*string)(&out.Packing), string(r.Packing), "packing", k); err != nil {
			return nil, err
		}
		if out.Origin == "" {
			out.Origin = r.Origin
		}
		records += len(r.Vectors)
		failures += len(r.Failures)
	}
	if failed == len(p.Requests) {
		if len(errs) == 1 {
			return nil, errs[0]
		}
		return nil, fmt.Errorf("merge embeddings: every request of the plan failed: %w", errors.Join(errs...))
	}
	if records > 0 {
		out.Vectors = make([]Vector, 0, records)
	}
	if failures > 0 {
		out.Failures = make([]InputFailure, 0, failures)
	}
	for k, r := range resps {
		in := p.Inputs[k]
		if errs[k] != nil {
			e := errorOf(errs[k])
			for _, i := range in {
				out.Failures = append(out.Failures, InputFailure{Input: i, Error: e})
			}
			continue
		}
		for _, v := range r.Vectors {
			if v.Input < 0 || v.Input >= len(in) {
				return nil, fmt.Errorf("merge embeddings: request %d answers input %d of %d", k, v.Input, len(in))
			}
			v.Input = in[v.Input]
			out.Vectors = append(out.Vectors, v)
		}
		for _, f := range r.Failures {
			if f.Input < 0 || f.Input >= len(in) {
				return nil, fmt.Errorf("merge embeddings: request %d reports a failure of input %d of %d", k, f.Input, len(in))
			}
			f.Input = in[f.Input]
			out.Failures = append(out.Failures, f)
		}
	}
	byInput := func(a, b int) int { return cmp.Compare(a, b) }
	slices.SortStableFunc(out.Vectors, func(a, b Vector) int { return byInput(a.Input, b.Input) })
	slices.SortStableFunc(out.Failures, func(a, b InputFailure) int { return byInput(a.Input, b.Input) })
	if len(p.Requests) == 1 {
		out.Usage, out.Extra = resps[0].Usage, resps[0].Extra
		return out, nil
	}
	out.Parts = make([]*Usage, len(p.Requests))
	reported := false
	for k, r := range resps {
		if r != nil && r.Usage != nil {
			out.Parts[k], reported = r.Usage, true
		}
	}
	if reported {
		u := Sum(out.Parts[0], out.Parts[1])
		for _, x := range out.Parts[2:] {
			u = Sum(u, x)
		}
		// Sum(nil, nil) is nil: a run of requests that reported nothing would drop out of the count
		u.Calls = len(p.Requests)
		out.Usage = u
	}
	out.Extra = commonExtra(resps)
	return out, nil
}

// agree sets *have to v, or reports that request k's answer names another one.
func agree(have *string, v, what string, k int) error {
	switch {
	case v == "" || *have == v:
	case *have == "":
		*have = v
	default:
		return fmt.Errorf("merge embeddings: request %d answers with %s %q, another with %q", k, what, v, *have)
	}
	return nil
}

// errorOf is a failed request's error as the *Error its InputFailures carry.
func errorOf(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Kind: ErrOther, Message: err.Error(), Cause: err}
}

// commonExtra is the Extra members every answer that has Extra holds alike.
func commonExtra(resps []*EmbeddingResponse) Extra {
	var first Extra
	for _, r := range resps {
		if r != nil && len(r.Extra) > 0 {
			first = r.Extra
			break
		}
	}
	if first == nil {
		return nil
	}
	var out Extra
	for d, fs := range first {
	member:
		for k, v := range fs {
			for _, r := range resps {
				if r == nil || len(r.Extra) == 0 {
					continue
				}
				if w, ok := r.Extra[d][k]; !ok || !bytes.Equal(v, w) {
					continue member
				}
			}
			out.Set(d, k, v)
		}
	}
	return out
}
