// Package batches is the codec of the OpenAI Batch API, openai.batches: create (POST /v1/batches),
// retrieve (GET /v1/batches/{id}), list (GET /v1/batches) and cancel (POST /v1/batches/{id}/cancel). A
// batch runs the requests of an uploaded JSONL file (openai.files, purpose batch) against one endpoint;
// its results come back as files too. Moonshot serves the same API (/v1/batches, completion windows of 12h
// to 7d, /v1/chat/completions only).
//
// Wire format read from the providers' references and guides (checked 2026-11-18):
//   - https://developers.openai.com/api/reference/resources/batches/methods/create (and retrieve, list,
//     cancel)
//   - https://developers.openai.com/api/docs/guides/batch (the input and output lines)
//   - https://platform.kimi.ai/docs/api/batch-create, https://platform.kimi.ai/docs/guide/use-batch-api
//     and https://platform.kimi.ai/docs/openapi.json (BatchObject)
//
// A batch is a job: NewPoll and ReadResponse read it until it ends. Line and the functions next to it
// read and write the input and output files; the request and response bodies in them are the
// endpoint's own (openai.chat_completions, openai.responses, ...): InputLine takes a request its API
// rendered, and Result.HTTPResponse is an answer for its API to read.
//
// Fields the neutral form does not model stay in Extra under this dialect's name, null ones as they came:
// the other timestamps (in_progress_at, finalizing_at, ...), errors (the input file's validation errors,
// whose first is Job.Error too) and output_expires_after. "@list" marks a response that was a list, and
// "@usage" keeps the usage object as it came while the counts agree with it.
package batches

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "openai.batches"
	Path = "batches"
)

// Batches is the OpenAI Batch API (openai.batches).
var Batches = apis.New[neutral.BatchRequest, neutral.BatchResponse, dialect.NoEvent](codec{})

// codec is the openai.batches codec.
type codec struct{}

// DecodeUsage reads a usage object as the batch decoder does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

var (
	_ wire.BatchCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "x-request-id" }

func (codec) Name() string { return Name }

func batchPath(id string) string { return Path + "/" + url.PathEscape(id) }

// ---------------------------------------------------------------- requests

// CheckRequest reports what a batch request lacks or holds that the Batch API has no place for: a batch
// reads an uploaded file, needs its endpoint and completion window, and takes no model, name, description
// or output; a list pages forward only, newest first; get and cancel need a batch id and take nothing
// else.
func (codec) CheckRequest(r *neutral.BatchRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	switch r.Operation {
	case neutral.OpCreate:
		if r.Input == nil || r.Input.FileID == "" {
			d.Add(wire.Issue{Code: "input_file_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "input",
				Message: "a batch reads an uploaded file; the request names no input file id"})
		} else {
			wire.UnsentMedia(d, func() string { return "input" }, "a Batch API input", r.Input, "file_id")
		}
		if r.Endpoint == "" {
			d.Add(wire.Issue{Code: "endpoint_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "endpoint",
				Message: "a batch needs the endpoint its requests go to"})
		}
		if r.Window == "" {
			d.Add(wire.Issue{Code: "window_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "window",
				Message: "a batch needs its completion window"})
		}
		if r.Model != "" {
			d.Add(wire.Unrep("field_unrepresentable", "model", wire.ImpactRemovesSetting, "the Batch API names no model for the batch (each line names its own)"))
		}
		if r.Name != "" {
			d.Add(wire.Unrep("field_unrepresentable", "name", wire.ImpactRemovesMetadata, "the Batch API takes no name"))
		}
		if r.Description != "" {
			d.Add(wire.Unrep("field_unrepresentable", "description", wire.ImpactRemovesMetadata, "the Batch API takes no description"))
		}
		if r.Output != nil {
			d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "the Batch API chooses where the results go"))
		}
		wire.UnsentFields(d, "a Batch API create", r, []string{"operation", "input", "endpoint", "window", "metadata",
			"model", "name", "description", "output"}, "extra")
	case neutral.OpList:
		if p := r.Page; p != nil {
			if p.Before != "" || p.Order != "" {
				a := wire.Action{Key: "remove", Impact: wire.ImpactRemovesSetting}
				if p.Before != "" {
					a.Edits = append(a.Edits, wire.Edit{Path: "page.before", Op: wire.OpRemove})
				}
				if p.Order != "" {
					a.Edits = append(a.Edits, wire.Edit{Path: "page.order", Op: wire.OpRemove})
				}
				d.Add(wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "page",
					Message: "the Batch API pages forward only (after), newest first: it takes no before or order", Actions: []wire.Action{a}})
			}
			if p.Number != nil {
				d.Add(wire.Unrep("field_unrepresentable", "page.number", wire.ImpactRemovesSetting, "the Batch API pages by cursor, not by number"))
			}
		}
		wire.UnsentFields(d, "a Batch API list", r, []string{"operation", "page"}, "extra")
	case neutral.OpGet, neutral.OpCancel:
		if r.ID == "" {
			d.Add(wire.Issue{Code: "batch_id_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "id",
				Message: fmt.Sprintf("%s of a batch needs its id", r.Operation)})
		}
		wire.UnsentFields(d, "a Batch API "+string(r.Operation), r, []string{"operation", "id"}, "extra")
		if q := r.Extra.Of(Name); len(q) > 0 {
			for _, k := range wire.SortedKeys(q) {
				d.Add(wire.Unrep("field_unrepresentable", "extra["+Name+"]["+k+"]", wire.ImpactRemovesSetting, "a Batch API %s takes no parameter %s", r.Operation, k))
			}
		}
	default:
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("the Batch API has no batch operation %q", r.Operation)})
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.BatchRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil {
		return nil, fmt.Errorf("%s: nil request", Name)
	}
	switch r.Operation {
	case neutral.OpCreate:
		if r.Input == nil || r.Input.FileID == "" {
			return nil, fmt.Errorf("%s: a batch reads an uploaded file; the request names no input file id", Name)
		}
		if r.Endpoint == "" || r.Window == "" {
			return nil, fmt.Errorf("%s: a batch needs its endpoint and completion window", Name)
		}
		var b wirejson.Builder
		b.Set("input_file_id", r.Input.FileID)
		b.Set("endpoint", r.Endpoint)
		b.Set("completion_window", r.Window)
		if r.Metadata != nil {
			b.Set("metadata", r.Metadata)
		}
		b.Merge(mediawire.Wire(r.Extra, Name)) // output_expires_after
		return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
	case neutral.OpList:
		q := url.Values{}
		if p := r.Page; p != nil {
			if p.Limit != nil {
				q.Set("limit", strconv.Itoa(*p.Limit))
			}
			if p.After != "" {
				q.Set("after", p.After)
			}
		}
		for k, v := range mediawire.Wire(r.Extra, Name) {
			q.Set(k, mediawire.FormValue(v))
		}
		p := Path
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		return &wire.Outbound{Method: "GET", Path: p}, nil
	case neutral.OpGet, neutral.OpCancel:
		if r.ID == "" {
			return nil, fmt.Errorf("%s: %s needs a batch id", Name, r.Operation)
		}
		if r.Operation == neutral.OpGet {
			return &wire.Outbound{Method: "GET", Path: batchPath(r.ID)}, nil
		}
		return &wire.Outbound{Method: "POST", Path: batchPath(r.ID) + "/cancel"}, nil
	}
	return nil, fmt.Errorf("%s: no batch operation %q", Name, r.Operation)
}

func route(w *wire.Inbound) (op neutral.ResourceOperation, id string, q url.Values, err error) {
	p, query, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	q, _ = url.ParseQuery(query)
	rest, ok := strings.CutPrefix(p, Path)
	if !ok || (rest != "" && rest[0] != '/') {
		return "", "", nil, fmt.Errorf("%s: not a batches path: %s", Name, w.Path)
	}
	rest = strings.TrimPrefix(rest, "/")
	method := strings.ToUpper(w.Method)
	if method == "" {
		method = "GET"
	}
	switch {
	case rest == "" && method == "POST":
		return neutral.OpCreate, "", q, nil
	case rest == "" && method == "GET":
		return neutral.OpList, "", q, nil
	}
	raw, cancel := strings.CutSuffix(rest, "/cancel")
	if id, err = url.PathUnescape(raw); err != nil || id == "" || strings.Contains(raw, "/") {
		return "", "", nil, fmt.Errorf("%s: not a batches path: %s", Name, w.Path)
	}
	switch {
	case cancel && method == "POST":
		return neutral.OpCancel, id, q, nil
	case !cancel && method == "GET":
		return neutral.OpGet, id, q, nil
	}
	return "", "", nil, fmt.Errorf("%s: no operation %s %s", Name, w.Method, w.Path)
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.BatchRequest, error) {
	op, id, q, err := route(w)
	if err != nil {
		return nil, err
	}
	r := &neutral.BatchRequest{Operation: op, ID: id}
	switch op {
	case neutral.OpCreate:
		o, err := wirejson.Parse(w.Body)
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", Name, err)
		}
		if f := o.String("input_file_id"); f != "" {
			r.Input = &neutral.Media{FileID: f}
		}
		r.Endpoint, r.Window = o.String("endpoint"), o.String("completion_window")
		if raw, ok := o["metadata"]; ok && string(raw) != "null" {
			if _, err := o.Take("metadata", &r.Metadata); err != nil {
				return nil, fmt.Errorf("metadata: %w", err)
			}
		}
		mediawire.Keep(&r.Extra, Name, o.Rest())
	case neutral.OpList:
		for k, vs := range q {
			switch k {
			case "limit":
				n, err := strconv.Atoi(vs[0])
				if err != nil {
					return nil, fmt.Errorf("limit: %w", err)
				}
				page(r).Limit = &n
			case "after":
				page(r).After = vs[0]
			default:
				r.Extra.Set(Name, k, mediawire.JSON(vs[0]))
			}
		}
	}
	return r, nil
}

func page(r *neutral.BatchRequest) *neutral.Page {
	if r.Page == nil {
		r.Page = &neutral.Page{}
	}
	return r.Page
}

func (codec) Peek(*wire.Inbound) (wire.Peek, error) { return wire.Peek{}, nil }

// EncodePoll reads a batch.
func (codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: "GET", Path: batchPath(id)}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	op, id, _, err := route(w)
	return id, err == nil && op == neutral.OpGet
}

// ---------------------------------------------------------------- responses

var statuses = map[string]neutral.JobStatus{
	"validating": neutral.JobPending, "in_progress": neutral.JobRunning, "finalizing": neutral.JobRunning,
	"cancelling": neutral.JobRunning, "completed": neutral.JobCompleted, "failed": neutral.JobFailed,
	"expired": neutral.JobExpired, "cancelled": neutral.JobCancelled,
}

// wireStatus is the API's status word for a job: its own when it maps to the same state.
func wireStatus(j neutral.Job) string {
	if s, ok := statuses[j.Detail]; ok && s == j.Status {
		return j.Detail
	}
	switch j.Status {
	case neutral.JobPending:
		return "validating"
	case neutral.JobRunning:
		return "in_progress"
	}
	return string(j.Status)
}

func (c codec) DecodeResponse(w *wire.Response) (*neutral.BatchResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.BatchResponse{Origin: Name}
	if _, ok := o["data"]; !ok && string(o["object"]) != `"list"` {
		b, err := decodeBatch(w.Body)
		if err != nil {
			return nil, err
		}
		r.Batches = []neutral.Batch{b}
		return r, nil
	}
	var raws []json.RawMessage
	if _, err := o.Take("data", &raws); err != nil {
		return nil, fmt.Errorf("data: %w", err)
	}
	if string(o["object"]) == `"list"` {
		delete(o, "object")
	}
	r.Batches = []neutral.Batch{}
	for i, raw := range raws {
		b, err := decodeBatch(raw)
		if err != nil {
			return nil, fmt.Errorf("data[%d]: %w", i, err)
		}
		r.Batches = append(r.Batches, b)
	}
	if string(o["has_more"]) == "true" {
		r.HasMore = true
		delete(o, "has_more")
		_ = json.Unmarshal(o["last_id"], &r.Next)
	}
	mediawire.SetMark(&r.Extra, Name, "list", "true")
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// takeString takes a string field; a null one stays.
func takeString(o wirejson.Object, name string) string {
	if raw, ok := o[name]; ok && len(raw) > 0 && raw[0] == '"' {
		return o.String(name)
	}
	return ""
}

// takeTime takes a Unix time; a null or zero one stays as it came.
func takeTime(o wirejson.Object, name string, dst *int64) error {
	if raw, ok := o[name]; ok && string(raw) != "null" && string(raw) != "0" {
		if _, err := o.Take(name, dst); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func fileMedia(id string) *neutral.Media {
	if id == "" {
		return nil
	}
	return &neutral.Media{FileID: id}
}

func decodeBatch(raw json.RawMessage) (neutral.Batch, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Batch{}, err
	}
	b := neutral.Batch{Job: neutral.Job{ID: o.String("id")}, Endpoint: o.String("endpoint"), Window: o.String("completion_window"),
		Model: takeString(o, "model")}
	if string(o["object"]) == `"batch"` {
		delete(o, "object")
	}
	b.Detail = o.String("status")
	b.Status = statuses[b.Detail]
	b.Input = fileMedia(takeString(o, "input_file_id"))
	b.Output = fileMedia(takeString(o, "output_file_id"))
	b.Errors = fileMedia(takeString(o, "error_file_id"))
	for name, dst := range map[string]*int64{"created_at": &b.CreatedAt, "completed_at": &b.CompletedAt, "expires_at": &b.ExpiresAt} {
		if err := takeTime(o, name, dst); err != nil {
			return b, err
		}
	}
	if raw, ok := o["request_counts"]; ok && string(raw) != "null" {
		b.Counts = &neutral.BatchCounts{}
		if _, err := o.Take("request_counts", b.Counts); err != nil {
			return b, fmt.Errorf("request_counts: %w", err)
		}
	}
	if raw, ok := o["metadata"]; ok && string(raw) != "null" {
		if _, err := o.Take("metadata", &b.Metadata); err != nil {
			return b, fmt.Errorf("metadata: %w", err)
		}
	}
	if raw, ok := o["errors"]; ok && string(raw) != "null" {
		// the validation errors stay whole; the first is the job's error
		var errs struct {
			Data []struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &errs) == nil && len(errs.Data) > 0 {
			b.Error = apierror.Classify(&neutral.Error{Code: errs.Data[0].Code, Message: errs.Data[0].Message, Origin: Name})
		}
	}
	if raw, ok := o.TakeRaw("usage"); ok && string(raw) != "null" {
		if b.Usage, err = decodeUsage(raw); err != nil {
			return b, fmt.Errorf("usage: %w", err)
		}
		if b.Usage != nil {
			b.Usage.Raw = raw
		}
	}
	mediawire.Keep(&b.Extra, Name, o.Rest())
	return b, nil
}

func fileID(m *neutral.Media) any {
	if m == nil || m.FileID == "" {
		return nil
	}
	return m.FileID
}

func encodeBatch(b neutral.Batch, opt wire.ResponseOptions, at string) json.RawMessage {
	x := b.Extra.Of(Name)
	var w wirejson.Builder
	w.Set("id", b.ID)
	w.Set("object", "batch")
	w.Set("endpoint", b.Endpoint)
	if b.Model != "" {
		w.Set("model", b.Model)
	}
	if x["errors"] == nil && b.Error != nil {
		w.Set("errors", map[string]any{"object": "list", "data": []map[string]any{{"code": b.Error.Code, "message": b.Error.Message}}})
	}
	w.Set("input_file_id", fileID(b.Input))
	w.Set("completion_window", b.Window)
	w.Set("status", wireStatus(b.Job))
	for _, f := range []struct {
		name string
		m    *neutral.Media
	}{{"output_file_id", b.Output}, {"error_file_id", b.Errors}} {
		if id := fileID(f.m); id != nil || x[f.name] == nil {
			w.Set(f.name, id)
		}
	}
	if b.CreatedAt != 0 || x["created_at"] == nil {
		w.Set("created_at", b.CreatedAt)
	}
	for _, f := range []struct {
		name string
		t    int64
	}{{"completed_at", b.CompletedAt}, {"expires_at", b.ExpiresAt}} {
		if f.t != 0 {
			w.Set(f.name, f.t)
		}
	}
	if b.Counts != nil {
		w.Set("request_counts", b.Counts)
	}
	if b.Metadata != nil {
		w.Set("metadata", b.Metadata)
	}
	if b.Usage != nil {
		w.Set("usage", encodeUsage(b.Usage, opt, at+"usage."))
	}
	w.Merge(x)
	return w.Bytes()
}

func (codec) EncodeResponse(r *neutral.BatchResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	x := r.Extra.Of(Name)
	if x["@list"] == nil && !r.HasMore && r.Next == "" && len(r.Batches) == 1 {
		return wire.JSONResponse(encodeBatch(r.Batches[0], opt, "")), nil
	}
	var b wirejson.Builder
	b.Set("object", "list")
	data := []json.RawMessage{}
	for _, x := range r.Batches {
		data = append(data, encodeBatch(x, opt, fmt.Sprintf("data[%d].", len(data))))
	}
	b.Set("data", data)
	if r.HasMore {
		b.Set("has_more", true)
		if x["last_id"] == nil && r.Next != "" {
			b.Set("last_id", r.Next)
		}
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

// ---------------------------------------------------------------- usage

// The batch's usage has the Responses API's shape: input_tokens (cached included), output_tokens
// (reasoning included) and their details. A count is reported (Usage.Reported) where its member is present
// and not null; the counts are integers (https://platform.openai.com/docs/api-reference/batch/object,
// usage), and one that is no count (a string, a fraction, 5.0 too, a negative number) is left out and named in
// Unread, the others read. The object is kept whole (@usage) and written back while its counts hold.

// batchCounts are the usage's counts: where each is (its members from the usage object) and its field.
var batchCounts = [...]struct {
	name, outer, inner string
	f                  neutral.UsageFields
}{
	{"input_tokens", "input_tokens", "", neutral.UsageInputTokens},
	{"input_tokens_details.cached_tokens", "input_tokens_details", "cached_tokens", neutral.UsageCacheReadTokens},
	{"output_tokens", "output_tokens", "", neutral.UsageOutputTokens},
	{"output_tokens_details.reasoning_tokens", "output_tokens_details", "reasoning_tokens", neutral.UsageReasoningTokens},
}

// field is the count of u batchCounts[i] goes to.
func field(u *neutral.Usage, i int) *int {
	return [...]*int{&u.InputTokens, &u.CacheReadTokens, &u.OutputTokens, &u.ReasoningTokens}[i]
}

func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	u := &neutral.Usage{}
	it := jsonscan.Open(raw)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		v := raw[m.Start:m.End]
		for i, c := range batchCounts {
			if !m.Is(c.outer) {
				continue
			}
			if c.inner == "" {
				wire.ReadCount(u, c.name, v, field(u, i), neutral.CountOf(c.f))
				break
			}
			if jsonscan.IsNull(v) {
				break
			}
			det := jsonscan.Open(v)
			for {
				d, ok := det.Next()
				if !ok {
					break
				}
				if d.Is(c.inner) {
					wire.ReadCount(u, c.name, v[d.Start:d.End], field(u, i), neutral.CountOf(c.f))
				}
			}
			if det.Err() != nil {
				u.AddUnread(c.outer, v, neutral.UsageCount{}) // a details object that is none holds no count
			}
			break
		}
	}
	if err := it.Err(); err != nil {
		var probe map[string]json.RawMessage
		if jerr := json.Unmarshal(raw, &probe); jerr != nil {
			return nil, jerr // the decoder's own words for the syntax error
		}
		return nil, err
	}
	u.Extra.Set(Name, "@usage", raw)
	return u, nil
}

// same reports whether two usages hold the same counts (what the wire stated aside).
func same(a, b *neutral.Usage) bool {
	x, y := *a, *b
	x.Extra, y.Extra = nil, nil
	x.Reported, y.Reported = 0, 0
	p, _ := json.Marshal(x)
	q, _ := json.Marshal(y)
	return string(p) == string(q)
}

// requiredUsage are the members of a batch's usage the API's schema requires, as paths
// (https://github.com/openai/openai-openapi, components.schemas.Batch, usage: input_tokens,
// input_tokens_details {cached_tokens}, output_tokens, output_tokens_details {reasoning_tokens} and
// total_tokens, integers and objects; checked 2026-11-22). The usage itself is optional ("only populated on
// batches created after September 7, 2025").
var requiredUsage = [...][]string{{"input_tokens"}, {"input_tokens_details"}, {"input_tokens_details", "cached_tokens"},
	{"output_tokens"}, {"output_tokens_details"}, {"output_tokens_details", "reasoning_tokens"}, {"total_tokens"}}

// encodeUsage writes the usage kept while its counts hold; else the counts it states
// (neutral.Usage.States). A count it does not state is left out: one that came as no count (Unstated) is
// written as it came (from the usage kept), never as 0, and so is a details object that came as no object
// while its count is not stated. The total is their sum only where both are stated and nothing is unread;
// else the one that came, if any. A required member (requiredUsage) it does not write, that the usage
// kept does not leave out, is left out and reported at path (wire.UsageUnstated).
func encodeUsage(u *neutral.Usage, opt wire.ResponseOptions, path string) json.RawMessage {
	kept, hasKept := u.Extra.Of(Name)["@usage"]
	if hasKept {
		if was, err := decodeUsage(kept); err == nil && same(was, u) {
			return kept
		}
	}
	var vals [len(batchCounts)]json.RawMessage
	for i, c := range batchCounts {
		switch n := *field(u, i); {
		case u.States(neutral.CountOf(c.f)):
			vals[i] = mediawire.JSON(n)
		case hasKept && u.Unstated(neutral.CountOf(c.f)):
			vals[i] = keptAt(kept, c.outer, c.inner)
		}
	}
	var b wirejson.Builder
	for i, c := range batchCounts {
		switch {
		case c.inner == "" && vals[i] != nil:
			b.Set(c.outer, vals[i])
		case c.inner != "" && vals[i] != nil:
			b.Set(c.outer, map[string]json.RawMessage{c.inner: vals[i]})
		case c.inner != "" && hasKept && unreadAt(u, c.outer):
			if v := keptAt(kept, c.outer, ""); v != nil {
				b.Set(c.outer, v) // the details object as it came, no object
			}
		}
	}
	switch {
	case u.States(neutral.CountOf(neutral.UsageInputTokens)) && u.States(neutral.CountOf(neutral.UsageOutputTokens)) && len(u.Unread) == 0:
		b.Set("total_tokens", u.InputTokens+u.OutputTokens)
	case hasKept:
		if v := keptAt(kept, "total_tokens", ""); v != nil {
			b.Set("total_tokens", v)
		}
	}
	w := b.Bytes()
	for _, p := range requiredUsage {
		if _, ok := jsonscan.Path(w, p...); ok {
			continue
		}
		if hasKept {
			if _, ok := jsonscan.Path(kept, p...); !ok {
				continue // the usage it was read from left it out
			}
		}
		if len(p) == 1 || has(w, p[0]) { // a member of an object left out is not reported apart
			_ = wire.UsageUnstated(opt, path+strings.Join(p, ".")) // refused from opt.Diag
		}
	}
	return w
}

// has reports whether the object o has the member k.
func has(o []byte, k string) bool {
	_, ok := jsonscan.Find(o, k)
	return ok
}

// keptAt is the value of the member outer (of it, inner where given) of the usage kept; nil where there
// is none.
func keptAt(kept []byte, outer, inner string) json.RawMessage {
	path := []string{outer}
	if inner != "" {
		path = append(path, inner)
	}
	v, ok := jsonscan.Path(kept, path...)
	if !ok || jsonscan.IsNull(v) {
		return nil
	}
	return json.RawMessage(bytes.TrimSpace(v))
}

// unreadAt reports whether the usage names name unread.
func unreadAt(u *neutral.Usage, name string) bool {
	for _, x := range u.Unread {
		if x.Name == name {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- errors

// DecodeError reads {"error": {message, type, param, code}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}

// ReadMeta reads the rate-limit headers OpenAI documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenAI(h)
	return m
}
