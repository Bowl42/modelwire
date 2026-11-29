package textembedding

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsembed"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// NewEmbeddingBodyReader reads an answer as it arrives, one record at a time: each embedding decoded from
// the read buffer into a []float32 the reader reuses, each sparse_embedding into a []SparseValue it reuses
// (its tokens are strings of their own).
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return dsembed.NewReader(r, Name, limits, rest)
}

// DecodeResponse reads an answer held whole: the records (owned copies), or a task's state.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return dsembed.Decode(w.Body, Name, rest)
}

// rest reads the members around the records: request_id and the other top-level members (Extra), usage,
// and of output a task's task_id, task_status, code, message and url (Job, Result); output's other members
// (submit_time, ...) stay in Extra as the object "output".
func rest(top, out []byte, index string) (*neutral.EmbeddingResponse, error) {
	o, err := wirejson.Parse(top)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.EmbeddingResponse{Origin: Name}
	if raw, ok := o.TakeRaw("usage"); ok && !jsonscan.IsNull(raw) {
		if r.Usage, err = decodeUsage(raw); err != nil {
			return nil, fmt.Errorf("%s response: usage: %w", Name, err)
		}
	}
	op, err := wirejson.Parse(out)
	if err != nil {
		return nil, fmt.Errorf("%s response: output: %w", Name, err)
	}
	if id := op.String("task_id"); id != "" {
		st := op.String("task_status")
		delete(op, "task_id")
		delete(op, "task_status")
		r.Job = &neutral.Job{ID: id, Status: dsapi.Statuses[st], Detail: st}
		code, msg := op.String("code"), op.String("message")
		if e := dsapi.JobError(Name, code, msg); e != nil {
			delete(op, "code")
			delete(op, "message")
			r.Job.Error = e
		}
		if u := op.String("url"); u != "" {
			delete(op, "url")
			r.Result = &neutral.Media{URL: u}
		}
	}
	if index == dsembed.Index {
		mediawire.SetMark(&r.Extra, Name, "index", index)
	}
	keepObject(&r.Extra, "output", op)
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// DecodeUsage reads a usage object as the response decoder does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// decodeUsage reads {total_tokens}: the input tokens. The other members (prompt_tokens, equal to it where
// it is given) stay in the usage's Extra, whatever their values. A total_tokens that is not a count (a
// string, a fraction, a negative number) is left out and named in Unread, kept as it came.
func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Raw: raw}
	dsapi.ReadCount(u, o, "total_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u, nil
}

// EncodeResponse writes the records as output.embeddings (a float and a sparse record of one input after
// each other as one item), or a task's state; what the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.EmbeddingResponse) (*wire.Response, error) {
	var b dsapi.ResponseBuilder
	if j := r.Job; j != nil {
		b.Output.Set("task_id", j.ID)
		st := j.Detail
		if dsapi.Statuses[st] != j.Status || st == "" {
			st = dsapi.WireStatuses[j.Status]
		}
		b.Output.Set("task_status", st)
		if e := j.Error; e != nil {
			code := e.Code
			if e.Origin != Name || code == "" {
				code = dsapi.CodeOf(e.Kind)
			}
			b.Output.Set("code", code)
			b.Output.Set("message", e.Message)
		}
		if r.Result != nil && r.Result.URL != "" {
			b.Output.Set("url", r.Result.URL)
		}
	}
	if len(r.Vectors) > 0 || r.Job == nil {
		index := mediawire.Mark(r.Extra, Name, "index")
		if index == "" {
			index = dsembed.TextIndex
		}
		items, err := dsembed.AppendItems(nil, Name, r.Vectors, index, true, nil)
		if err != nil {
			return nil, err
		}
		b.Output.Set("embeddings", json.RawMessage(items))
	}
	if u := r.Usage; u != nil {
		// the API reference marks no usage member required (its response tables label none required or
		// optional; checked 2026-11-22, https://www.alibabacloud.com/help/en/model-studio/text-embedding-synchronous-api): a
		// member the usage does not state is left out, no loss raised
		// input tokens the usage does not state are never written (as 0): a total_tokens that came (null,
		// or no count) is written back as it came (Extra)
		if u.States(neutral.CountOf(neutral.UsageInputTokens)) {
			b.Usage.Set("total_tokens", u.InputTokens)
		}
		b.Usage.Merge(u.Extra.Of(Name))
	}
	return wire.JSONResponse(b.Bytes(r.Extra, Name)), nil
}

// ---------------------------------------------------------------- passthrough

// Patching (wire.BodyPatcher): the answer's usage (usage.total_tokens) and request_id; it names no model.
var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{"total_tokens": patch.Leaf, "prompt_tokens": patch.Leaf}}

var responseShape = patch.Obj(patch.KindResponse, []string{"request_id", "output", "code", "message"}, map[string]*patch.Shape{"usage": usageShape})

func spec() *patch.Spec {
	return patch.Cached(Name, func() *patch.Spec {
		return &patch.Spec{Body: responseShape, UsageAt: "usage", DecodeUsage: func(raw []byte) (*neutral.Usage, error) { return decodeUsage(raw) },
			// output, which every DashScope answer carries ({request_id, output, usage}); an error body has none
			Identity: []patch.Ident{patch.Is("output")}}
	})
}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec().PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec().ScanBody(body) }

func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning(body []byte) (bool, error) { return false, nil }

// ---------------------------------------------------------------- the task API

var (
	_ wire.Cancels = codec{}
	_ wire.Lists   = codec{}
)

func (codec) EncodeCancel(id string) *wire.Outbound { return dsapi.EncodeCancel(id) }

func (codec) DecodeCancel(w *wire.Inbound) (string, bool) { return dsapi.DecodeCancel(w) }

func (codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	return dsapi.DecodeCancelled(Name, w)
}

func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	return dsapi.EncodeCancelled(Name, c)
}

func (codec) EncodeList(q *neutral.JobQuery) *wire.Outbound { return dsapi.EncodeList(Name, q) }

func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) { return dsapi.DecodeList(Name, w) }

func (codec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) { return dsapi.DecodeJobs(Name, w) }

func (codec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) { return dsapi.EncodeJobs(Name, p) }
