// Package asyncbatchembed is the codec of the Gemini API's asynchronous batch embedding
// (google.async_batch_embed_content), a batch job of the Batches kind: create (POST
// v1beta/models/{model}:asyncBatchEmbedContent), get (GET v1beta/batches/{id}), list (GET
// v1beta/batches), cancel (POST v1beta/batches/{id}:cancel), delete (DELETE v1beta/batches/{id}) and
// update (PATCH v1beta/batches/{id}:updateEmbedContentBatch), under
// https://generativelanguage.googleapis.com.
//
// Wire format, from the publisher's pages (read 2026-11-20):
//   - https://aistudio.google.com/api-reference/batch-api/async-batch-embed-content.md (the same page
//     as https://aistudio.google.com/api-reference/embeddings/async-batch-embed-content.md): the request
//     {batch: EmbedContentBatch {model, displayName, inputConfig {fileName | requests {requests:
//     [{request: EmbedContentRequest, metadata}]}}, priority, and the output-only members}}; the answer,
//     an Operation {name, metadata: EmbedContentBatch, done, error: Status | response:
//     AsyncBatchEmbedContentResponse {output}}; EmbedContentBatch's output {responsesFile |
//     inlinedResponses {inlinedResponses: [{response: EmbedContentResponse | error: Status, metadata}]}},
//     createTime, endTime, updateTime, batchStats {requestCount, successfulRequestCount,
//     failedRequestCount, pendingRequestCount} (int64 as strings), state (BATCH_STATE_PENDING, _RUNNING,
//     _SUCCEEDED, _FAILED, _CANCELLED, _EXPIRED), priority;
//   - https://aistudio.google.com/api-reference/batch-api.md (the methods),
//     https://aistudio.google.com/api-reference/batch-api/get-batch.md,
//     .../list-batches.md (filter, pageSize, pageToken, returnPartialSuccess; {operations,
//     nextPageToken, unreachable}), .../cancel-batch.md (an empty answer; a cancelled operation ends with
//     the error code 1, CANCELLED), .../delete-batch.md, .../update-embed-content-batch.md (updateMask;
//     the body and the answer an EmbedContentBatch);
//   - https://aistudio.google.com/docs/batch-mode.md: 50% of the standard price, a 24-hour target
//     turnaround, jobs expiring after 48 hours, inline requests under 20 MB in total, an input file of up
//     to 2 GB, the REST reading of a finished job (.done, .metadata.state, .response.inlinedResponses,
//     .response.responsesFile, downloaded at download/v1beta/{file}:download?alt=media), and states
//     named JOB_STATE_* (the reference's enum says BATCH_STATE_*: both are read, the API's own word is
//     kept as Job.Detail and written back; another source's state is written in the reference's words).
//
// Mapping. Job.ID is the batch's resource name as the API gives it (batches/{id}); a request's ID may
// name it with or without the batches/ prefix. Model is the batch's model, Name its displayName,
// Input.FileID its inputConfig.fileName (a Files API name, files/{id}). Inline requests have no neutral
// field: they stay in Extra's "inputConfig" object as they came; SetInlinedRequests writes an
// EmbeddingRequest there (each input one InlinedEmbedContentRequest, written by the google.embed_content
// codec) and InlinedRequests reads them back. A finished batch's responsesFile is Output.FileID
// (ResultPath is its download path; ReadResultFile reads the file); inline responses stay in Extra and
// InlinedResponses reads them. Counts are batchStats (requestCount, successfulRequestCount,
// failedRequestCount); CreatedAt and CompletedAt are createTime and endTime. What the neutral form does
// not model is kept in the batch's Extra: "metadata" (the EmbedContentBatch's other members, the
// original time strings among them), "response" (the operation's response object, as it came), and
// "operation" (the operation's other members); in a request's Extra, the members of the EmbedContentBatch
// it creates or updates (priority).
//
// Not documented: the maximum number of requests in a batch (the design's open point; only the 20 MB of
// inline requests and the 2 GB input file are stated); the shape of a line of the responses file beyond
// "a single response per line ... EmbedContentResponse messages formatted as JSON ... in the same order
// as the input requests" (the guide shows no embedding line, and says of generateContent batches that a
// failed request's line is a status object and that a line carries its request's key: ReadResultFile
// takes an EmbedContentResponse line, a {key, response} or {key, error} line, and a google.rpc.Status
// line as a failure, and says so in its errors for anything else); whether an update needs model and
// inputConfig in its body (marked required on the EmbedContentBatch) besides the updateMask (the codec
// writes what the request sets, and names it in the mask); whether AsyncBatchEmbedContentResponse puts
// the output under output (the reference) or at its top (the guide's jq reads .response.responsesFile):
// both are read.
package asyncbatchembed

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/google/embedcontent"
	"github.com/Bowl42/modelwire/dialect/google/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/dialect/google/internal/gcpwire"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "google.async_batch_embed_content"

// Method is the create method's name in its path.
const Method = "asyncBatchEmbedContent"

type codec struct{}

// AsyncBatchEmbedContent is the Gemini API's asynchronous batch embedding (google.async_batch_embed_content).
var AsyncBatchEmbedContent = apis.New[neutral.BatchRequest, neutral.BatchResponse, dialect.NoEvent](codec{})

var (
	_ wire.BatchCodec                             = codec{}
	_ wire.Jobs                                   = codec{}
	_ wire.Cancels                                = codec{}
	_ wire.ResultFiles[neutral.EmbeddingResponse] = codec{}
)

func (codec) Name() string { return Name }

// DecodeUsage reads a usageMetadata object as the result file reader reads each line's
// (embedwire.ReadUsage; wire.UsageDecoder): the usage of one call of the batch.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := embedwire.ReadUsage(raw, Name)
	return u, "", err
}

// RequestIDHeader is empty: the reference names no request id header.
func (codec) RequestIDHeader() string { return "" }

// batchName is a batch's resource name: batches/{id}.
func batchName(id string) string {
	if strings.HasPrefix(id, "batches/") {
		return id
	}
	return "batches/" + id
}

func batchPath(id string) string { return embedwire.APIVersion + "/" + batchName(id) }

// ResultPath is the path a responses file (Output.FileID, files/{id}) is downloaded from, relative to
// https://generativelanguage.googleapis.com.
func ResultPath(file string) string {
	return "download/" + embedwire.APIVersion + "/" + file + ":download?alt=media"
}

// ---------------------------------------------------------------- requests

// CheckRequest states what each operation takes: create a model, a display name and an input (a Files API
// file, or inline requests in Extra); get, cancel, delete and update a batch id; a list pages forward by
// token only. What an operation has no place for is unrepresentable.
func (codec) CheckRequest(r *neutral.BatchRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	need := func(ok bool, code, path, msg string) {
		if !ok {
			d.Add(wire.Issue{Code: code, Kind: wire.Required, Scope: wire.ScopeDialect, Path: path, Message: msg})
		}
	}
	switch r.Operation {
	case neutral.OpCreate:
		need(r.Model != "", "field_required", "model", "a batch names its model")
		need(r.Name != "", "field_required", "name", "a batch needs its display name")
		_, inline := r.Extra.Of(Name)["inputConfig"]
		switch {
		case r.Input == nil && !inline:
			need(false, "input_file_required", "input", "a batch reads a Files API file or inline requests (SetInlinedRequests)")
		case r.Input != nil && r.Input.FileID == "":
			d.Add(wire.Unrep("media_source_unrepresentable", "input", wire.ImpactRemovesInput, "a batch reads a Files API file (files/...), not bytes or a URL"))
		case r.Input != nil && inline:
			d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "input",
				Message: "a batch reads a file or inline requests, not both"})
		}
		wire.UnsentFields(d, "an asyncBatchEmbedContent create", r, []string{"operation", "model", "name", "input"}, "extra")
	case neutral.OpUpdate:
		need(r.ID != "", "batch_id_required", "id", "update of a batch needs its id")
		wire.UnsentFields(d, "an updateEmbedContentBatch", r, []string{"operation", "id", "model", "name", "input"}, "extra")
	case neutral.OpList:
		if p := r.Page; p != nil {
			if p.Before != "" {
				d.Add(wire.Unrep("field_unrepresentable", "page.before", wire.ImpactRemovesSetting, "a list pages forward by token only"))
			}
			if p.Order != "" {
				d.Add(wire.Unrep("field_unrepresentable", "page.order", wire.ImpactRemovesSetting, "a list takes no order"))
			}
			if p.Number != nil {
				d.Add(wire.Unrep("field_unrepresentable", "page.number", wire.ImpactRemovesSetting, "a list pages by token, not by number"))
			}
		}
		wire.UnsentFields(d, "a batches list", r, []string{"operation", "page"}, "extra")
	case neutral.OpGet, neutral.OpCancel, neutral.OpDelete:
		need(r.ID != "", "batch_id_required", "id", fmt.Sprintf("%s of a batch needs its id", r.Operation))
		wire.UnsentFields(d, "a batch "+string(r.Operation), r, []string{"operation", "id"}, "extra")
		for _, k := range wire.SortedKeys(r.Extra.Of(Name)) {
			if k[0] != '@' {
				d.Add(wire.Unrep("field_unrepresentable", "extra["+Name+"]["+k+"]", wire.ImpactRemovesSetting, "a batch %s takes no parameter %s", r.Operation, k))
			}
		}
	default:
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("the Batch API has no embedding batch operation %q", r.Operation)})
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.BatchRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil {
		return nil, fmt.Errorf("%s: nil request", Name)
	}
	switch r.Operation {
	case neutral.OpCreate:
		if r.Model == "" {
			return nil, fmt.Errorf("%s: a batch names its model", Name)
		}
		var w gc.Writer
		w.S(`{"batch":`)
		if err := writeBatch(&w, r, true); err != nil {
			return nil, err
		}
		w.S("}")
		return &wire.Outbound{Method: "POST", Path: embedwire.APIVersion + "/" + embedwire.ModelName(r.Model) + ":" + Method,
			Headers: wire.JSONHeader(), Body: w.Body()}, nil
	case neutral.OpUpdate:
		if r.ID == "" {
			return nil, fmt.Errorf("%s: update needs a batch id", Name)
		}
		var w gc.Writer
		if err := writeBatch(&w, r, false); err != nil {
			return nil, err
		}
		p := batchPath(r.ID) + ":updateEmbedContentBatch"
		if mask := updateMask(r); mask != "" {
			p += "?updateMask=" + url.QueryEscape(mask)
		}
		return &wire.Outbound{Method: "PATCH", Path: p, Headers: wire.JSONHeader(), Body: w.Body()}, nil
	case neutral.OpList:
		q := url.Values{}
		if p := r.Page; p != nil {
			if p.Limit != nil {
				q.Set("pageSize", strconv.Itoa(*p.Limit))
			}
			if p.After != "" {
				q.Set("pageToken", p.After)
			}
		}
		for k, v := range r.Extra.Of(Name) {
			if k[0] != '@' {
				q.Set(k, formValue(v))
			}
		}
		p := embedwire.APIVersion + "/batches"
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		return &wire.Outbound{Method: "GET", Path: p}, nil
	case neutral.OpGet, neutral.OpCancel, neutral.OpDelete:
		if r.ID == "" {
			return nil, fmt.Errorf("%s: %s needs a batch id", Name, r.Operation)
		}
		switch r.Operation {
		case neutral.OpGet:
			return &wire.Outbound{Method: "GET", Path: batchPath(r.ID)}, nil
		case neutral.OpCancel:
			return &wire.Outbound{Method: "POST", Path: batchPath(r.ID) + ":cancel"}, nil
		}
		return &wire.Outbound{Method: "DELETE", Path: batchPath(r.ID)}, nil
	}
	return nil, fmt.Errorf("%s: no batch operation %q", Name, r.Operation)
}

// writeBatch writes the EmbedContentBatch of a create (model, displayName, inputConfig) or an update
// (what the request sets), then the request's kept members.
func writeBatch(w *gc.Writer, r *neutral.BatchRequest, create bool) error {
	w.S("{")
	built := []string{}
	if r.Model != "" {
		w.Key("model")
		w.Str(embedwire.ModelName(r.Model))
		built = append(built, "model")
	}
	if r.Name != "" || create {
		w.Key("displayName")
		w.Str(r.Name)
		built = append(built, "displayName")
	}
	ex := r.Extra.Of(Name)
	if r.Input != nil {
		if r.Input.FileID == "" {
			return fmt.Errorf("%s: a batch reads a Files API file", Name)
		}
		w.Key("inputConfig")
		w.S(`{"fileName":`)
		w.Str(r.Input.FileID)
		w.S("}")
		built = append(built, "inputConfig")
	} else if raw, ok := ex["inputConfig"]; ok {
		w.Key("inputConfig")
		w.B(raw)
		built = append(built, "inputConfig")
	}
	w.Merge(ex, built...)
	w.S("}")
	return nil
}

// updateMask names the fields an update writes.
func updateMask(r *neutral.BatchRequest) string {
	var fs []string
	if r.Model != "" {
		fs = append(fs, "model")
	}
	if r.Name != "" {
		fs = append(fs, "displayName")
	}
	if r.Input != nil {
		fs = append(fs, "inputConfig")
	}
	for _, k := range wire.SortedKeys(r.Extra.Of(Name)) {
		if k[0] != '@' && k[0] != '$' && !contains(fs, gc.Camel(k)) {
			fs = append(fs, gc.Camel(k))
		}
	}
	return strings.Join(fs, ",")
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func formValue(raw json.RawMessage) string {
	if s, ok := jsonscan.String(raw); ok {
		return s
	}
	return string(raw)
}

// route reads an operation from a request's method and path.
func route(w *wire.Inbound) (op neutral.ResourceOperation, id, model string, q url.Values, err error) {
	p, query, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	q, _ = url.ParseQuery(query)
	p = strings.TrimPrefix(p, embedwire.APIVersion+"/")
	method := strings.ToUpper(w.Method)
	if method == "" {
		method = "GET"
	}
	if m, meth := gc.ParsePath(p); meth == Method {
		if method != "POST" {
			return "", "", "", nil, fmt.Errorf("%s: %s %s", Name, w.Method, w.Path)
		}
		return neutral.OpCreate, "", m, q, nil
	}
	rest, ok := strings.CutPrefix(p, "batches")
	if !ok || (rest != "" && rest[0] != '/') {
		return "", "", "", nil, fmt.Errorf("%s: not a batches path: %s", Name, w.Path)
	}
	rest = strings.TrimPrefix(rest, "/")
	if rest == "" {
		if method == "GET" {
			return neutral.OpList, "", "", q, nil
		}
		return "", "", "", nil, fmt.Errorf("%s: no operation %s %s", Name, w.Method, w.Path)
	}
	raw, verb, _ := strings.Cut(rest, ":")
	if id, err = url.PathUnescape(raw); err != nil || id == "" || strings.Contains(raw, "/") {
		return "", "", "", nil, fmt.Errorf("%s: not a batches path: %s", Name, w.Path)
	}
	id = "batches/" + id
	switch {
	case verb == "" && method == "GET":
		return neutral.OpGet, id, "", q, nil
	case verb == "" && method == "DELETE":
		return neutral.OpDelete, id, "", q, nil
	case verb == "cancel" && method == "POST":
		return neutral.OpCancel, id, "", q, nil
	case verb == "updateEmbedContentBatch" && method == "PATCH":
		return neutral.OpUpdate, id, "", q, nil
	}
	return "", "", "", nil, fmt.Errorf("%s: no operation %s %s", Name, w.Method, w.Path)
}

// DecodeRequest reads a request, strictly (a member named twice is an error).
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.BatchRequest, error) {
	op, id, model, q, err := route(w)
	if err != nil {
		return nil, err
	}
	r := &neutral.BatchRequest{Operation: op, ID: id}
	switch op {
	case neutral.OpCreate:
		o, err := gc.Parse(w.Body, Name+" request")
		if err != nil {
			return nil, err
		}
		braw, ok := o.Take("batch")
		if !ok {
			return nil, fmt.Errorf("%s request has no batch", Name)
		}
		if rest := o.RestNames(); len(rest) > 0 {
			return nil, fmt.Errorf("%s request: %s has no place beside batch", Name, rest[0])
		}
		if err := readBatchRequest(braw, r); err != nil {
			return nil, err
		}
		if r.Model != "" && model != "" && r.Model != model {
			return nil, fmt.Errorf("%s request: the batch names model %s, the path %s", Name, r.Model, model)
		}
		if r.Model == "" {
			r.Model = model
		}
	case neutral.OpUpdate:
		if err := readBatchRequest(w.Body, r); err != nil {
			return nil, err
		}
		if m := q.Get("updateMask"); m != "" && m != updateMask(r) {
			r.Extra.Set(Name, "@updateMask", mustJSON(m))
		}
	case neutral.OpList:
		for _, k := range sortedQuery(q) {
			vs := q[k]
			switch k {
			case "pageSize":
				n, err := strconv.Atoi(vs[0])
				if err != nil {
					return nil, fmt.Errorf("%s: pageSize: %w", Name, err)
				}
				page(r).Limit = &n
			case "pageToken":
				page(r).After = vs[0]
			default:
				r.Extra.Set(Name, k, mustJSON(vs[0]))
			}
		}
	}
	return r, nil
}

func sortedQuery(q url.Values) []string {
	ks := make([]string, 0, len(q))
	for k := range q {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func page(r *neutral.BatchRequest) *neutral.Page {
	if r.Page == nil {
		r.Page = &neutral.Page{}
	}
	return r.Page
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// readBatchRequest reads an EmbedContentBatch a request sends.
func readBatchRequest(raw json.RawMessage, r *neutral.BatchRequest) error {
	o, err := gc.Parse(raw, Name+" batch")
	if err != nil {
		return err
	}
	if s, ok, err := o.String("model"); err != nil {
		return fmt.Errorf("%s batch: %w", Name, err)
	} else if ok {
		r.Model = embedwire.ModelID(s)
	}
	if r.Name, _, err = o.String("displayName"); err != nil {
		return fmt.Errorf("%s batch: %w", Name, err)
	}
	if ic, ok := o.Take("inputConfig"); ok {
		io, err := gc.Parse(ic, Name+" batch.inputConfig")
		if err != nil {
			return err
		}
		f, ok, err := io.String("fileName")
		switch {
		case err != nil:
			return fmt.Errorf("%s batch.inputConfig: %w", Name, err)
		case ok && io.Rest() == nil:
			r.Input = &neutral.Media{FileID: f}
		default:
			r.Extra.Set(Name, "inputConfig", ic)
		}
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return nil
}

// Peek reads the model a create names (path, else body); a body naming it twice is an error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	op, _, model, _, err := route(w)
	if err != nil || op != neutral.OpCreate {
		return wire.Peek{}, nil
	}
	b, ok := jsonscan.Find(w.Body, "batch")
	if !ok {
		return wire.Peek{Model: model}, nil
	}
	seen := false
	it := jsonscan.Open(b)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		if m.Is("model") {
			if seen {
				return wire.Peek{}, fmt.Errorf("%s request: model named twice", Name)
			}
			seen = true
			if s, ok := jsonscan.String(b[m.Start:m.End]); ok && model == "" {
				model = embedwire.ModelID(s)
			}
		}
	}
	return wire.Peek{Model: model}, it.Err()
}

// EncodePoll reads a batch.
func (codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: "GET", Path: batchPath(id)}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	op, id, _, _, err := route(w)
	return id, err == nil && op == neutral.OpGet
}

// EncodeCancel cancels a batch (POST batches/{id}:cancel).
func (codec) EncodeCancel(id string) *wire.Outbound {
	return &wire.Outbound{Method: "POST", Path: batchPath(id) + ":cancel"}
}

func (codec) DecodeCancel(w *wire.Inbound) (string, bool) {
	op, id, _, _, err := route(w)
	return id, err == nil && op == neutral.OpCancel
}

// DecodeCancelled reads the answer to a cancel: the reference documents an empty one, which names no
// job; whether it cancelled, a poll tells (the operation ends with error code 1, CANCELLED).
func (codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	c := &neutral.Cancellation{Origin: Name}
	if t := bytes.TrimSpace(w.Body); len(t) > 0 {
		o, err := gc.Parse(t, Name+" cancel answer")
		if err != nil {
			return nil, err
		}
		for k, v := range o.Rest() {
			c.Extra.Set(Name, k, v)
		}
	}
	return c, nil
}

// EncodeCancelled writes the empty answer (and the members kept from this dialect's own).
func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	var w gc.Writer
	w.S("{")
	w.Merge(c.Extra.Of(Name))
	w.S("}")
	return wire.JSONResponse(w.Body().Flat()), nil
}

// ---------------------------------------------------------------- responses

// states are the batch states, in the reference's words and the guide's.
var states = map[string]neutral.JobStatus{
	"BATCH_STATE_PENDING": neutral.JobPending, "BATCH_STATE_RUNNING": neutral.JobRunning,
	"BATCH_STATE_SUCCEEDED": neutral.JobCompleted, "BATCH_STATE_FAILED": neutral.JobFailed,
	"BATCH_STATE_CANCELLED": neutral.JobCancelled, "BATCH_STATE_EXPIRED": neutral.JobExpired,
	"JOB_STATE_PENDING": neutral.JobPending, "JOB_STATE_RUNNING": neutral.JobRunning,
	"JOB_STATE_SUCCEEDED": neutral.JobCompleted, "JOB_STATE_FAILED": neutral.JobFailed,
	"JOB_STATE_CANCELLED": neutral.JobCancelled, "JOB_STATE_EXPIRED": neutral.JobExpired,
}

// wireState is a job's state word: its own where it says the same, else the reference's.
func wireState(j neutral.Job) string {
	if s, ok := states[j.Detail]; ok && s == j.Status {
		return j.Detail
	}
	switch j.Status {
	case neutral.JobPending:
		return "BATCH_STATE_PENDING"
	case neutral.JobRunning:
		return "BATCH_STATE_RUNNING"
	case neutral.JobCompleted:
		return "BATCH_STATE_SUCCEEDED"
	case neutral.JobFailed:
		return "BATCH_STATE_FAILED"
	case neutral.JobCancelled:
		return "BATCH_STATE_CANCELLED"
	case neutral.JobExpired:
		return "BATCH_STATE_EXPIRED"
	}
	return j.Detail
}

func terminal(s neutral.JobStatus) bool {
	switch s {
	case neutral.JobCompleted, neutral.JobFailed, neutral.JobCancelled, neutral.JobExpired:
		return true
	}
	return false
}

// DecodeResponse reads an Operation (create, get), a list of them, an EmbedContentBatch (update) or the
// empty answer (cancel, delete).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.BatchResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	r := &neutral.BatchResponse{Origin: Name}
	t := bytes.TrimSpace(w.Body)
	if len(t) == 0 {
		return r, nil
	}
	o, err := gc.Parse(t, Name+" response")
	if err != nil {
		return nil, err
	}
	switch {
	case o.Has("operations") || o.Has("nextPageToken") || o.Has("unreachable"):
		raw, _ := o.Take("operations")
		r.Batches = []neutral.Batch{}
		if len(raw) > 0 {
			var perr error
			tr := bytes.TrimSpace(raw)
			if _, err := jsonscan.Elements(tr, 0, func(s, e int) bool {
				b, err := decodeOperation(tr[s:e])
				if err != nil {
					perr = err
					return false
				}
				r.Batches = append(r.Batches, b)
				return true
			}); err != nil {
				return nil, fmt.Errorf("%s response: operations: %w", Name, err)
			}
			if perr != nil {
				return nil, perr
			}
		}
		r.Operation = neutral.OpList
		if s, ok, err := o.String("nextPageToken"); err != nil {
			return nil, err
		} else if ok {
			r.Next, r.HasMore = s, s != ""
		}
		for k, v := range o.Rest() {
			r.Extra.Set(Name, k, v)
		}
	case o.Has("metadata") || o.Has("done") || o.Has("response") || o.Has("error"):
		b, err := decodeOperation(t)
		if err != nil {
			return nil, err
		}
		r.Batches = []neutral.Batch{b}
	case len(o.RestNames()) == 0:
		// google.protobuf.Empty: a cancel or delete done
	default:
		var b neutral.Batch
		if err := decodeBatch(t, &b); err != nil {
			return nil, err
		}
		r.Batches = []neutral.Batch{b}
		r.Operation = neutral.OpUpdate
	}
	return r, nil
}

// decodeOperation reads an Operation whose metadata is an EmbedContentBatch.
func decodeOperation(raw []byte) (neutral.Batch, error) {
	var b neutral.Batch
	o, err := gc.Parse(raw, Name+" operation")
	if err != nil {
		return b, err
	}
	name, _, err := o.String("name")
	if err != nil {
		return b, err
	}
	if m, ok := o.Take("metadata"); ok {
		if err := decodeBatch(m, &b); err != nil {
			return b, err
		}
	}
	if b.ID == "" {
		b.ID = name
	} else if name != "" && name != b.ID {
		b.Extra.Set(Name, "@name", mustJSON(name))
	}
	var done *bool
	if v, ok := o.Take("done"); ok {
		x := string(bytes.TrimSpace(v)) == "true"
		done = &x
	}
	if e, ok := o.Take("error"); ok {
		if b.Error, err = gcpwire.DecodeStatus(Name, e); err != nil {
			return b, fmt.Errorf("%s operation.error: %w", Name, err)
		}
		if b.Status == "" {
			b.Status = neutral.JobFailed
			if b.Error.Type == "CANCELLED" {
				b.Status = neutral.JobCancelled
			}
		}
	}
	if resp, ok := o.Take("response"); ok {
		b.Extra.Set(Name, "response", resp)
		if b.Output == nil {
			if f := responsesFile(resp); f != "" {
				b.Output = &neutral.Media{FileID: f}
				b.Extra.Set(Name, "@outputIn", mustJSON("response"))
			}
		}
	}
	if done != nil && *done != terminal(b.Status) {
		b.Extra.Set(Name, "@done", mustJSON(*done))
	}
	if rest := o.Rest(); rest != nil {
		bb, _ := json.Marshal(rest)
		b.Extra.Set(Name, "operation", bb)
	}
	return b, nil
}

// responsesFile is the responsesFile of an AsyncBatchEmbedContentResponse: under output (the reference),
// or at its top (the guide's reading).
func responsesFile(resp []byte) string {
	if out, ok := jsonscan.Find(resp, "output"); ok {
		if f, ok := jsonscan.Find(out, "responsesFile"); ok {
			s, _ := jsonscan.String(f)
			return s
		}
	}
	if f, ok := jsonscan.Find(resp, "responsesFile"); ok {
		s, _ := jsonscan.String(f)
		return s
	}
	return ""
}

// decodeBatch reads an EmbedContentBatch.
func decodeBatch(raw []byte, b *neutral.Batch) error {
	o, err := gc.Parse(raw, Name+" batch")
	if err != nil {
		return err
	}
	kept := map[string]json.RawMessage{}
	str := func(name string) (string, error) {
		s, _, err := o.String(name)
		if err != nil {
			return "", fmt.Errorf("%s batch: %w", Name, err)
		}
		return s, nil
	}
	if b.ID, err = str("name"); err != nil {
		return err
	}
	m, err := str("model")
	if err != nil {
		return err
	}
	b.Model = embedwire.ModelID(m)
	if b.Name, err = str("displayName"); err != nil {
		return err
	}
	if v, ok := o.Take("state"); ok {
		s, _ := jsonscan.String(v)
		b.Detail = s
		b.Status = states[s]
	}
	if v, ok := o.Take("inputConfig"); ok {
		f, _ := jsonscan.Find(v, "fileName")
		if s, ok := jsonscan.String(f); ok && s != "" && len(mustMembers(v)) == 1 {
			b.Input = &neutral.Media{FileID: s}
		} else {
			kept["inputConfig"] = v
		}
	}
	if v, ok := o.Take("output"); ok {
		f, _ := jsonscan.Find(v, "responsesFile")
		if s, ok := jsonscan.String(f); ok && s != "" && len(mustMembers(v)) == 1 {
			b.Output = &neutral.Media{FileID: s}
		} else {
			kept["output"] = v
		}
	}
	for _, tm := range [...]struct {
		name string
		at   *int64
	}{{"createTime", &b.CreatedAt}, {"endTime", &b.CompletedAt}} {
		v, ok := o.Take(tm.name)
		if !ok {
			continue
		}
		s, good := jsonscan.String(v)
		t, err := time.Parse(time.RFC3339Nano, s)
		if !good || err != nil {
			kept[tm.name] = v
			continue
		}
		*tm.at = t.Unix()
		if t.UTC().Format(time.RFC3339) != s {
			kept[tm.name] = v // the original string, finer than seconds or in another zone
		}
	}
	if v, ok := o.Take("batchStats"); ok {
		so, err := gc.Parse(v, Name+" batch.batchStats")
		if err != nil {
			return err
		}
		c := &neutral.BatchCounts{}
		for _, f := range [...]struct {
			name string
			n    *int
		}{{"requestCount", &c.Total}, {"successfulRequestCount", &c.Completed}, {"failedRequestCount", &c.Failed}} {
			x, ok := so.Take(f.name)
			if !ok {
				continue
			}
			n, good := int64Text(x)
			if !good {
				return fmt.Errorf("%s batch.batchStats.%s is not an int64", Name, f.name)
			}
			*f.n = n
		}
		b.Counts = c
		if rest := so.Rest(); rest != nil {
			bb, _ := json.Marshal(rest)
			kept["batchStats"] = bb
		}
	}
	for k, v := range o.Rest() {
		kept[k] = v
	}
	if len(kept) > 0 {
		bb, _ := json.Marshal(kept)
		b.Extra.Set(Name, "metadata", bb)
	}
	return nil
}

// int64Text reads an int64 written as a JSON string (the proto3 JSON mapping) or a number.
func int64Text(v json.RawMessage) (int, bool) {
	t := bytes.TrimSpace(v)
	if s, ok := jsonscan.String(t); ok {
		n, err := strconv.Atoi(s)
		return n, err == nil
	}
	return jsonscan.Int(t)
}

func mustMembers(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m
}

// EncodeResponse writes a list as {operations, nextPageToken}, an update's answer as an
// EmbedContentBatch, one batch as an Operation, and no batch as the empty answer.
func (c codec) EncodeResponse(r *neutral.BatchResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var w gc.Writer
	switch {
	case r.Operation == neutral.OpList:
		w.S(`{"operations":[`)
		for i := range r.Batches {
			if i > 0 {
				w.S(",")
			}
			writeOperation(&w, &r.Batches[i])
		}
		w.S("]")
		if r.Next != "" {
			w.Key("nextPageToken")
			w.Str(r.Next)
		}
		w.Merge(r.Extra.Of(Name), "operations", "nextPageToken")
		w.S("}")
	case len(r.Batches) == 0:
		w.S("{")
		w.Merge(r.Extra.Of(Name))
		w.S("}")
	case r.Operation == neutral.OpUpdate:
		writeEmbedBatch(&w, &r.Batches[0])
	default:
		writeOperation(&w, &r.Batches[0])
	}
	resp := wire.JSONResponse(w.Body().Flat())
	src := *r
	src.Origin = Name
	if len(src.Batches) > 1 && src.Operation != neutral.OpList {
		opt.Lost("not_read_back", "batches", "%s answers one batch, or a list", Name)
	}
	wire.Unread(Name, &src, resp, c.DecodeResponse, opt)
	return resp, nil
}

// writeOperation writes a batch as an Operation.
func writeOperation(w *gc.Writer, b *neutral.Batch) {
	ex := b.Extra.Of(Name)
	w.S("{")
	name := b.ID
	if v, ok := ex["@name"]; ok {
		name, _ = jsonscan.String(v)
	}
	if name != "" {
		w.Key("name")
		w.Str(name)
	}
	w.Key("metadata")
	writeEmbedBatch(w, b)
	done := terminal(b.Status)
	if v, ok := ex["@done"]; ok {
		done = string(v) == "true"
	}
	w.Key("done")
	w.S(strconv.FormatBool(done))
	if b.Error != nil {
		w.Key("error")
		w.B(gcpwire.EncodeStatus(Name, b.Error))
	}
	if v, ok := ex["response"]; ok {
		w.Key("response")
		w.B(v)
	} else if b.Output != nil && b.Output.FileID != "" {
		w.Key("response")
		w.S(`{"output":{"responsesFile":`)
		w.Str(b.Output.FileID)
		w.S("}}")
	}
	if v, ok := ex["operation"]; ok {
		w.Merge(mustMembers(v), "name", "metadata", "done", "error", "response")
	}
	w.S("}")
}

// writeEmbedBatch writes a batch as an EmbedContentBatch.
func writeEmbedBatch(w *gc.Writer, b *neutral.Batch) {
	var kept map[string]json.RawMessage
	if v, ok := b.Extra.Of(Name)["metadata"]; ok {
		kept = mustMembers(v)
	}
	w.S("{")
	built := []string{}
	put := func(k string) { built = append(built, k) }
	if b.ID != "" {
		w.Key("name")
		w.Str(b.ID)
		put("name")
	}
	if b.Model != "" {
		w.Key("model")
		w.Str(embedwire.ModelName(b.Model))
		put("model")
	}
	if b.Name != "" {
		w.Key("displayName")
		w.Str(b.Name)
		put("displayName")
	}
	if b.Input != nil && b.Input.FileID != "" {
		w.Key("inputConfig")
		w.S(`{"fileName":`)
		w.Str(b.Input.FileID)
		w.S("}")
		put("inputConfig")
	}
	if _, inResponse := b.Extra.Of(Name)["@outputIn"]; b.Output != nil && b.Output.FileID != "" && !inResponse {
		w.Key("output")
		w.S(`{"responsesFile":`)
		w.Str(b.Output.FileID)
		w.S("}")
		put("output")
	}
	for _, tm := range [...]struct {
		name string
		at   int64
	}{{"createTime", b.CreatedAt}, {"endTime", b.CompletedAt}} {
		if tm.at == 0 {
			continue
		}
		w.Key(tm.name)
		if v, ok := kept[tm.name]; ok {
			if s, good := jsonscan.String(v); good {
				if t, err := time.Parse(time.RFC3339Nano, s); err == nil && t.Unix() == tm.at {
					w.B(v)
					put(tm.name)
					continue
				}
			}
		}
		w.Str(time.Unix(tm.at, 0).UTC().Format(time.RFC3339))
		put(tm.name)
	}
	if c := b.Counts; c != nil {
		w.Key("batchStats")
		w.S(`{"requestCount":`)
		w.Str(strconv.Itoa(c.Total))
		w.S(`,"successfulRequestCount":`)
		w.Str(strconv.Itoa(c.Completed))
		w.S(`,"failedRequestCount":`)
		w.Str(strconv.Itoa(c.Failed))
		if v, ok := kept["batchStats"]; ok {
			w.Merge(mustMembers(v), "requestCount", "successfulRequestCount", "failedRequestCount")
		}
		w.S("}")
		put("batchStats")
	}
	if s := wireState(b.Job); s != "" {
		w.Key("state")
		w.Str(s)
		put("state")
	}
	w.Merge(kept, built...)
	w.S("}")
}

// ---------------------------------------------------------------- errors

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return gc.DecodeError(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(gc.EncodeError(Name, e))
}

// ---------------------------------------------------------------- inline requests

// SetInlinedRequests writes an embedding request as a create's inline requests (Extra "inputConfig"):
// each input one InlinedEmbedContentRequest {request: EmbedContentRequest} (written by the
// google.embed_content codec, which states their rules: check the request with it first), with the
// members its input keeps under this dialect's name (metadata) beside request. The batch's model is
// the request's.
func SetInlinedRequests(b *neutral.BatchRequest, r *neutral.EmbeddingRequest, opt wire.EncodeOptions) error {
	var w gc.Writer
	w.S(`{"requests":{"requests":[`)
	for i := range r.Inputs {
		if i > 0 {
			w.S(",")
		}
		w.S(`{"request":`)
		if err := embedcontent.WriteOne(&w, r, i, opt, embedcontent.Name); err != nil {
			return err
		}
		w.Merge(r.Inputs[i].Extra.Of(Name), "request")
		w.S("}")
	}
	w.S("]}}")
	b.Extra.Set(Name, "inputConfig", w.Body().Flat())
	if b.Model == "" {
		b.Model = r.Model
	}
	return nil
}

// InlinedRequests reads a create's inline requests (Extra "inputConfig") as one embedding request, read
// as the google.embed_content codec reads a batch (each InlinedEmbedContentRequest's members beside
// request kept in its input's Extra under this dialect's name); nil where the batch has none.
func InlinedRequests(b *neutral.BatchRequest) (*neutral.EmbeddingRequest, error) {
	raw, ok := b.Extra.Of(Name)["inputConfig"]
	if !ok {
		return nil, nil
	}
	list, ok := jsonscan.Path(raw, "requests", "requests")
	if !ok {
		return nil, fmt.Errorf("%s: inputConfig holds no inline requests", Name)
	}
	t := bytes.TrimSpace(list)
	var qs []*embedwire.Request
	var wrappers []map[string]json.RawMessage
	var qerr error
	_, err := jsonscan.Elements(t, 0, func(s, e int) bool {
		where := fmt.Sprintf("%s: inputConfig.requests.requests[%d]", Name, len(qs))
		o, err := gc.Parse(t[s:e], where)
		if err != nil {
			qerr = err
			return false
		}
		rq, ok := o.Take("request")
		if !ok {
			qerr = fmt.Errorf("%s has no request", where)
			return false
		}
		q, err := embedwire.ReadRequest(rq, embedcontent.Name, where+".request")
		if err != nil {
			qerr = err
			return false
		}
		qs = append(qs, q)
		wrappers = append(wrappers, o.Rest())
		return true
	})
	if qerr != nil {
		return nil, qerr
	}
	if err != nil {
		return nil, fmt.Errorf("%s: inputConfig.requests.requests: %w", Name, err)
	}
	r := &neutral.EmbeddingRequest{Model: b.Model}
	if err := embedcontent.Assemble(r, qs, embedcontent.Name); err != nil {
		return nil, err
	}
	for i, m := range wrappers {
		for k, v := range m {
			r.Inputs[i].Extra.Set(Name, k, v)
		}
	}
	return r, nil
}
