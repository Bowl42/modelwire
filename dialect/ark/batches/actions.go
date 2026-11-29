package batches

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ActionsName is the dialect of the control-plane OpenAPI Actions on batch inference jobs. Paths are
// relative to the OpenAPI host (https://ark.cn-beijing.volcengineapi.com; BytePlus
// https://ark.ap-southeast-1.byteplusapi.com): the path is the query ?Action=...&Version=2024-01-01, and
// every Action is a POST with a JSON body.
const ActionsName = "ark.batch_job_actions"

// Actions is the Ark batch job actions (ark.batch_job_actions).
var Actions = apis.New[neutral.BatchRequest, neutral.BatchResponse, dialect.NoEvent](actionsCodec{})

// actionsCodec is the ark.batch_job_actions codec. Besides the BatchCodec operations it serves the
// generic job contracts: Cancels (StopBatchInferenceJob) and Lists (ListBatchInferenceJobs).
type actionsCodec struct{}

var (
	_ wire.BatchCodec = actionsCodec{}
	_ wire.Cancels    = actionsCodec{}
	_ wire.Lists      = actionsCodec{}
)

func (actionsCodec) RequestIDHeader() string { return "" }

func (actionsCodec) Name() string { return ActionsName }

var actions = map[neutral.ResourceOperation]string{
	neutral.OpCreate: "CreateBatchInferenceJob", neutral.OpGet: "GetBatchInferenceJob",
	neutral.OpList: "ListBatchInferenceJobs", neutral.OpUpdate: "UpdateBatchInferenceJob",
	neutral.OpCancel: "StopBatchInferenceJob", neutral.OpResume: "ResumeBatchInferenceJob",
	neutral.OpDelete: "DeleteBatchInferenceJob",
}

func operationOf(action string) (neutral.ResourceOperation, bool) {
	for op, a := range actions {
		if a == action {
			return op, true
		}
	}
	return "", false
}

func actionPath(action string) string { return "?Action=" + action + "&Version=" + Version }

// actionOf reads the Action of a request path.
func actionOf(path string) (string, error) {
	_, q, ok := strings.Cut(path, "?")
	if !ok {
		return "", fmt.Errorf("%s: no Action in %q", ActionsName, path)
	}
	v, err := url.ParseQuery(q)
	if err != nil {
		return "", fmt.Errorf("%s: %w", ActionsName, err)
	}
	return v.Get("Action"), nil
}

func post(action string, body []byte) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodPost, Path: actionPath(action),
		Headers: wire.JSONHeader(), Body: ibody.Bytes(body)}
}

// CheckRequest reports what keeps a request from being sent as it is as a batch job Action: an operation
// without an Action, a job's Action without the id, what a create requires and lacks, the fields an Action
// has no place for, and what other dialects keep in Extra.
func (actionsCodec) CheckRequest(r *neutral.BatchRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, ActionsName, opt.Dialect)
	if _, ok := actions[r.Operation]; !ok {
		d.Add(wire.Issue{Code: "operation_unsupported", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("no Action for %q", r.Operation)})
		return
	}
	unsent := func(path, why string) {
		d.Add(wire.Unrep("field_unrepresentable", path, wire.ImpactRemovesSetting, "%s %s", r.Operation, why))
	}
	switch r.Operation {
	case neutral.OpCreate:
		checkCreate(d, ActionsName, r)
		return
	case neutral.OpList:
		// ListBatchInferenceJobs filters by name and model, and pages by number
		for _, f := range [...]struct {
			path string
			set  bool
		}{{"id", r.ID != ""}, {"description", r.Description != ""}, {"input", r.Input != nil}, {"output", r.Output != nil},
			{"endpoint", r.Endpoint != ""}, {"window", r.Window != ""}, {"metadata", len(r.Metadata) > 0}} {
			if f.set {
				unsent(f.path, "does not take it")
			}
		}
		if p := r.Page; p != nil {
			if p.After != "" {
				unsent("page.after", "pages by number, not by cursor")
			}
			if p.Before != "" {
				unsent("page.before", "pages by number, not by cursor")
			}
		}
		return
	}
	if r.ID == "" {
		d.Add(wire.Issue{Code: "id_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "id",
			Message: fmt.Sprintf("%s needs the job's id", r.Operation)})
	}
	if r.Operation != neutral.OpUpdate {
		if r.Name != "" {
			unsent("name", "takes only the job's id")
		}
		if r.Description != "" {
			unsent("description", "takes only the job's id")
		}
	}
	for _, f := range [...]struct {
		path string
		set  bool
	}{{"model", r.Model != ""}, {"input", r.Input != nil}, {"output", r.Output != nil}, {"endpoint", r.Endpoint != ""},
		{"window", r.Window != ""}, {"metadata", len(r.Metadata) > 0}, {"page", r.Page != nil}} {
		if f.set {
			unsent(f.path, "does not take it")
		}
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (actionsCodec) EncodeRequest(r *neutral.BatchRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	action, ok := actions[r.Operation]
	if !ok {
		return nil, fmt.Errorf("%s: no Action for %q", ActionsName, r.Operation)
	}
	switch r.Operation {
	case neutral.OpCreate:
		b, err := encodeCreate(ActionsName, r)
		if err != nil {
			return nil, err
		}
		return post(action, b.Bytes()), nil
	case neutral.OpList:
		return post(action, encodeListBody(r.Name, r.Model, nil, r.Page, r.Extra)), nil
	}
	if r.ID == "" {
		return nil, fmt.Errorf("%s: %s needs the job's id", ActionsName, r.Operation)
	}
	var b wirejson.Builder
	b.Set("Id", r.ID)
	if r.Operation == neutral.OpUpdate {
		if r.Name != "" {
			b.Set("Name", r.Name)
		}
		if r.Description != "" {
			b.Set("Description", r.Description)
		}
	}
	b.Merge(mediawire.Wire(r.Extra, ActionsName))
	return post(action, b.Bytes()), nil
}

// encodeListBody writes ListBatchInferenceJobs's body: Filter (Name, the model as FoundationModels, ids,
// phases, and the Filter fields kept in Extra), PageNumber, PageSize and SortOrder.
func encodeListBody(name, model string, filter map[string]any, p *neutral.Page, x neutral.Extra) []byte {
	extra := mediawire.Wire(x, ActionsName)
	f := map[string]json.RawMessage{}
	_ = json.Unmarshal(extra["Filter"], &f)
	delete(extra, "Filter")
	if name != "" {
		f["Name"] = mediawire.JSON(name)
	}
	if model != "" {
		fm := map[string]any{"Name": model}
		if m := version.FindStringSubmatch(model); m != nil {
			fm = map[string]any{"Name": m[1], "ModelVersions": []string{m[2]}}
		}
		f["FoundationModels"] = mediawire.JSON([]any{fm})
	}
	for k, v := range filter {
		f[k] = mediawire.JSON(v)
	}
	var b wirejson.Builder
	if v, ok := extra["ProjectName"]; ok {
		b.Set("ProjectName", v)
	}
	if p != nil {
		if p.Number != nil {
			b.Set("PageNumber", *p.Number)
		}
		if p.Limit != nil {
			b.Set("PageSize", *p.Limit)
		}
		if p.Order != "" {
			b.Set("SortOrder", strings.ToUpper(p.Order[:1])+p.Order[1:])
		}
	}
	if len(f) > 0 {
		var fb wirejson.Builder
		fb.Merge(f)
		b.Set("Filter", json.RawMessage(fb.Bytes()))
	}
	b.Merge(extra)
	return b.Bytes()
}

// decodeListBody reads ListBatchInferenceJobs's body: the Filter's Name and a single foundation model
// with a single version come out; the rest of the Filter stays in Extra.
func decodeListBody(o wirejson.Object, x *neutral.Extra) (name, model string, f wirejson.Object, p *neutral.Page, err error) {
	if raw, ok := o.TakeRaw("Filter"); ok {
		if f, err = wirejson.Parse(raw); err != nil {
			return "", "", nil, nil, fmt.Errorf("%s: Filter: %w", ActionsName, err)
		}
		name = f.String("Name")
		var fms []struct {
			Name          string
			ModelVersions []string
		}
		if raw, ok := f["FoundationModels"]; ok && json.Unmarshal(raw, &fms) == nil && len(fms) == 1 {
			fm := fms[0]
			var exact []byte
			switch {
			case len(fm.ModelVersions) == 1 && version.MatchString(fm.Name+"-"+fm.ModelVersions[0]):
				model = fm.Name + "-" + fm.ModelVersions[0]
				exact = mediawire.JSON([]any{map[string]any{"Name": fm.Name, "ModelVersions": fm.ModelVersions}})
			case len(fm.ModelVersions) == 0:
				model = fm.Name
				exact = mediawire.JSON([]any{map[string]any{"Name": fm.Name}})
			}
			if exact != nil && wirejson.Equal(exact, raw) {
				delete(f, "FoundationModels")
			} else {
				model = ""
			}
		}
	}
	page := &neutral.Page{}
	for field, dst := range map[string]**int{"PageNumber": &page.Number, "PageSize": &page.Limit} {
		var n int
		if ok, err := o.Take(field, &n); err != nil {
			return "", "", nil, nil, fmt.Errorf("%s: %s: %w", ActionsName, field, err)
		} else if ok {
			*dst = &n
		}
	}
	if s := o.String("SortOrder"); s != "" {
		page.Order = strings.ToLower(s)
		if strings.ToUpper(page.Order[:1])+page.Order[1:] != s {
			o["SortOrder"], page.Order = mediawire.JSON(s), ""
		}
	}
	if *page != (neutral.Page{}) {
		p = page
	}
	return name, model, f, p, nil
}

func (actionsCodec) DecodeRequest(w *wire.Inbound) (*neutral.BatchRequest, error) {
	action, err := actionOf(w.Path)
	if err != nil {
		return nil, err
	}
	op, ok := operationOf(action)
	if !ok {
		return nil, fmt.Errorf("%s: not a batch job Action: %q", ActionsName, action)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", ActionsName, err)
	}
	if op == neutral.OpCreate {
		return decodeCreate(ActionsName, o)
	}
	r := &neutral.BatchRequest{Operation: op}
	if op == neutral.OpList {
		name, model, f, p, err := decodeListBody(o, &r.Extra)
		if err != nil {
			return nil, err
		}
		r.Name, r.Model, r.Page = name, model, p
		if rest := f.Rest(); rest != nil {
			r.Extra.Set(ActionsName, "Filter", mediawire.JSON(rest))
		}
	} else {
		r.ID = o.String("Id")
		if op == neutral.OpUpdate {
			r.Name, r.Description = o.String("Name"), o.String("Description")
		}
	}
	mediawire.Keep(&r.Extra, ActionsName, o.Rest())
	return r, nil
}

func (c actionsCodec) Peek(w *wire.Inbound) (wire.Peek, error) {
	r, err := c.DecodeRequest(w)
	if err != nil {
		return wire.Peek{}, err
	}
	return wire.Peek{Model: r.Model}, nil
}

// DecodeResponse reads an Action's answer; ResponseMetadata.Action says which (failing that, the
// Result's shape): Create and Resume answer {"Id"}, Get the job, List {"TotalCount", "PageNumber",
// "PageSize", "Items"}, Update, Stop and Delete {}.
func (actionsCodec) DecodeResponse(w *wire.Response) (*neutral.BatchResponse, error) {
	o, res, err := envelope(ActionsName, w)
	if err != nil {
		return nil, err
	}
	r := &neutral.BatchResponse{Origin: ActionsName}
	var md struct{ Action string }
	_ = json.Unmarshal(o["ResponseMetadata"], &md)
	op, ok := operationOf(md.Action)
	if !ok {
		switch {
		case res["Items"] != nil:
			op = neutral.OpList
		case len(res) > 1 && res["Id"] != nil:
			op = neutral.OpGet
		case res["Id"] != nil:
			op = neutral.OpCreate
		}
	}
	r.Operation = op
	switch op {
	case neutral.OpList:
		var items []json.RawMessage
		if _, err := res.Take("Items", &items); err != nil {
			return nil, fmt.Errorf("%s: Items: %w", ActionsName, err)
		}
		for _, raw := range items {
			b, err := decodeJob(ActionsName, raw)
			if err != nil {
				return nil, err
			}
			r.Batches = append(r.Batches, b)
		}
		r.HasMore, r.Next = more(res)
		if rest := res.Rest(); rest != nil {
			r.Extra.Set(ActionsName, "@result", mediawire.JSON(rest))
		}
	case neutral.OpGet:
		b, err := decodeJob(ActionsName, mediawire.JSON(map[string]json.RawMessage(res)))
		if err != nil {
			return nil, err
		}
		r.Batches = []neutral.Batch{b}
	default:
		if res["Id"] != nil {
			b := neutral.Batch{Job: neutral.Job{ID: res.String("Id")}}
			mediawire.Keep(&b.Extra, ActionsName, res.Rest())
			r.Batches = []neutral.Batch{b}
		} else if rest := res.Rest(); rest != nil {
			r.Extra.Set(ActionsName, "@result", mediawire.JSON(rest))
		}
	}
	mediawire.Keep(&r.Extra, ActionsName, o.Rest())
	return r, nil
}

// more reads whether pages follow (PageNumber × PageSize < TotalCount), and the next page's number.
func more(res wirejson.Object) (bool, string) {
	var n struct{ TotalCount, PageNumber, PageSize *int }
	_ = json.Unmarshal(mediawire.JSON(map[string]json.RawMessage(res)), &n)
	if n.TotalCount == nil || n.PageNumber == nil || n.PageSize == nil || *n.PageNumber**n.PageSize >= *n.TotalCount {
		return false, ""
	}
	return true, strconv.Itoa(*n.PageNumber + 1)
}

func (actionsCodec) EncodeResponse(r *neutral.BatchResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	op := r.Operation
	if op == "" || r.Origin != ActionsName {
		switch {
		case op != "":
		case r.HasMore || len(r.Batches) > 1:
			op = neutral.OpList
		case len(r.Batches) == 1 && r.Batches[0].Status != "":
			op = neutral.OpGet
		case len(r.Batches) == 1:
			op = neutral.OpCreate
		default:
			op = neutral.OpUpdate
		}
	}
	action, ok := actions[op]
	if !ok {
		return nil, fmt.Errorf("%s: no Action answers %q", ActionsName, op)
	}
	var res []byte
	switch op {
	case neutral.OpList:
		var b wirejson.Builder
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(r.Extra.Of(ActionsName)["@result"], &rest)
		for _, k := range []string{"TotalCount", "PageNumber", "PageSize"} {
			if v, ok := rest[k]; ok {
				b.Set(k, v)
			}
		}
		items := make([]json.RawMessage, len(r.Batches))
		for i, x := range r.Batches {
			items[i] = encodeJob(ActionsName, x)
		}
		b.Set("Items", items)
		b.Merge(rest)
		res = b.Bytes()
	case neutral.OpGet:
		if len(r.Batches) != 1 {
			return nil, fmt.Errorf("%s: a get answers with one job, not %d", ActionsName, len(r.Batches))
		}
		res = encodeJob(ActionsName, r.Batches[0])
	default:
		var b wirejson.Builder
		if (op == neutral.OpCreate || op == neutral.OpResume) && len(r.Batches) == 1 {
			b.Set("Id", r.Batches[0].ID)
			b.Merge(mediawire.Wire(r.Batches[0].Extra, ActionsName))
		}
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(r.Extra.Of(ActionsName)["@result"], &rest)
		b.Merge(rest)
		res = b.Bytes()
	}
	return answer(ActionsName, map[string]string{"Action": action, "Version": Version, "Service": "ark"}, r.Extra, res), nil
}

func (actionsCodec) DecodeError(w *wire.Response) *neutral.Error {
	return decodeError(ActionsName, w)
}

func (actionsCodec) EncodeError(e *neutral.Error) *wire.Response {
	return encodeError(ActionsName, e)
}

// ---------------------------------------------------------------- the generic job contracts

// EncodeCancel stops a job (StopBatchInferenceJob); a stopped job is Terminated, and ResumeBatchInferenceJob
// restarts it.
func (actionsCodec) EncodeCancel(id string) *wire.Outbound {
	return post(actions[neutral.OpCancel], mediawire.JSON(map[string]string{"Id": id}))
}

func (c actionsCodec) DecodeCancel(w *wire.Inbound) (string, bool) {
	if a, err := actionOf(w.Path); err != nil || a != actions[neutral.OpCancel] {
		return "", false
	}
	var b struct{ Id string }
	if json.Unmarshal(w.Body, &b) != nil || b.Id == "" {
		return "", false
	}
	return b.Id, true
}

// DecodeCancelled reads StopBatchInferenceJob's answer ({"ResponseMetadata", "Result": {}}), kept in
// Extra: it names no job.
func (c actionsCodec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	r, err := c.DecodeResponse(w)
	if err != nil {
		return nil, err
	}
	return &neutral.Cancellation{Done: neutral.CancelCancelled, Origin: ActionsName, Extra: r.Extra}, nil
}

// EncodeCancelled writes StopBatchInferenceJob's answer.
func (c actionsCodec) EncodeCancelled(x *neutral.Cancellation) (*wire.Response, error) {
	r := &neutral.BatchResponse{Operation: neutral.OpCancel, Origin: ActionsName}
	if x.Origin == ActionsName {
		r.Extra = x.Extra
	}
	return c.EncodeResponse(r, wire.ResponseOptions{})
}

// statusPhases are the phases a neutral status stands for, in a list filter.
var statusPhases = map[neutral.JobStatus][]string{neutral.JobPending: {"Queued", "Initializing"},
	neutral.JobRunning: {"Running", "Terminating"}, neutral.JobCompleted: {"Completed"},
	neutral.JobCancelled: {"Terminated"}, neutral.JobFailed: {"Failed"}}

func (actionsCodec) EncodeList(q *neutral.JobQuery) *wire.Outbound {
	f := map[string]any{}
	if len(q.IDs) > 0 {
		f["Ids"] = q.IDs
	}
	if q.Status != "" {
		f["Phases"] = statusPhases[q.Status]
	}
	return post(actions[neutral.OpList], encodeListBody("", q.Model, f, q.Page, q.Extra))
}

func (actionsCodec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	if a, err := actionOf(w.Path); err != nil || a != actions[neutral.OpList] {
		return nil, false
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, false
	}
	q := &neutral.JobQuery{}
	name, model, f, p, err := decodeListBody(o, &q.Extra)
	if err != nil {
		return nil, false
	}
	q.Model, q.Page = model, p
	if name != "" {
		f["Name"] = mediawire.JSON(name)
	}
	var ids []string
	if raw, ok := f["Ids"]; ok && json.Unmarshal(raw, &ids) == nil {
		q.IDs = ids
		delete(f, "Ids")
	}
	var ph []string
	if raw, ok := f["Phases"]; ok && json.Unmarshal(raw, &ph) == nil {
		for st, want := range statusPhases {
			if strings.Join(want, ",") == strings.Join(ph, ",") {
				q.Status = st
				delete(f, "Phases")
			}
		}
	}
	if rest := f.Rest(); rest != nil {
		q.Extra.Set(ActionsName, "Filter", mediawire.JSON(rest))
	}
	mediawire.Keep(&q.Extra, ActionsName, o.Rest())
	return q, true
}

// DecodeJobs reads ListBatchInferenceJobs's answer as a page of jobs: each item's id, phase, model and
// times; the rest of each item (locations, counts, tags) stays in its Extra.
func (c actionsCodec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) {
	o, res, err := envelope(ActionsName, w)
	if err != nil {
		return nil, err
	}
	p := &neutral.JobPage{Origin: ActionsName}
	var items []json.RawMessage
	if _, err := res.Take("Items", &items); err != nil {
		return nil, fmt.Errorf("%s: Items: %w", ActionsName, err)
	}
	for _, raw := range items {
		it, err := wirejson.Parse(raw)
		if err != nil {
			return nil, err
		}
		j := neutral.ListedJob{Job: neutral.Job{ID: it.String("Id")}}
		var st struct{ Phase string }
		if raw, ok := it["Status"]; ok && json.Unmarshal(raw, &st) == nil {
			j.Status, j.Detail = phases[st.Phase], st.Phase
		}
		if raw, ok := it["ModelReference"]; ok {
			var x neutral.Extra
			if m, err := unmodelRef(ActionsName, raw, &x); err == nil && len(x) == 0 {
				j.Model = m
			}
		}
		for field, dst := range map[string]*int64{"CreateTime": &j.Created, "UpdateTime": &j.Updated} {
			if s, ok := it[field]; ok {
				var t string
				if json.Unmarshal(s, &t) == nil {
					if u, exact := unixOf(t); exact {
						*dst = u
					}
				}
			}
		}
		mediawire.Keep(&j.Extra, ActionsName, map[string]json.RawMessage{"@item": raw})
		p.Jobs = append(p.Jobs, j)
	}
	var total *int
	if _, err := res.Take("TotalCount", &total); err == nil && total != nil {
		p.Total = total
		res["TotalCount"] = mediawire.JSON(*total)
	}
	p.HasMore, p.Next = more(res)
	delete(res, "TotalCount")
	if rest := res.Rest(); rest != nil {
		p.Extra.Set(ActionsName, "@result", mediawire.JSON(rest))
	}
	mediawire.Keep(&p.Extra, ActionsName, o.Rest())
	return p, nil
}

// EncodeJobs writes a page of jobs: an item as it came where the job is this dialect's, else its id,
// phase, model and times.
func (c actionsCodec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) {
	var b wirejson.Builder
	if p.Total != nil {
		b.Set("TotalCount", *p.Total)
	}
	var rest map[string]json.RawMessage
	_ = json.Unmarshal(p.Extra.Of(ActionsName)["@result"], &rest)
	for _, k := range []string{"PageNumber", "PageSize"} {
		if v, ok := rest[k]; ok {
			b.Set(k, v)
		}
	}
	items := make([]json.RawMessage, len(p.Jobs))
	for i, j := range p.Jobs {
		if raw, ok := j.Extra.Of(ActionsName)["@item"]; ok {
			items[i] = raw
			continue
		}
		items[i] = encodeJob(ActionsName, neutral.Batch{Job: j.Job, Model: j.Model, CreatedAt: j.Created})
	}
	b.Set("Items", items)
	b.Merge(rest)
	return answer(ActionsName, map[string]string{"Action": actions[neutral.OpList], "Version": Version, "Service": "ark"},
		p.Extra, b.Bytes()), nil
}
