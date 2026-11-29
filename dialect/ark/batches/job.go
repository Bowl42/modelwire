package batches

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// What both dialects share: the PascalCase job body and object, the model reference, TOS locations, tags,
// times and the ResponseMetadata error. The helpers take the dialect name d their Extra goes under.

// version is a model id's trailing version (doubao-seed-2-1-pro-260915).
var version = regexp.MustCompile(`^(.+)-(\d{6})$`)

// checkCreate reports what keeps a create from being sent as it is: what it requires and lacks, input and
// output that are no TOS objects, and the fields it has no place for.
func checkCreate(d *wire.Diagnosis, dn string, r *neutral.BatchRequest) {
	for _, f := range [...]struct {
		path, what string
		set        bool
	}{{"model", "a model", r.Model != ""}, {"name", "a name", r.Name != ""}, {"input", "the input file", r.Input != nil},
		{"output", "the output folder", r.Output != nil}} {
		if !f.set {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: f.path,
				Message: "a batch job needs " + f.what})
		}
	}
	for _, l := range [...]struct {
		path string
		m    *neutral.Media
	}{{"input", r.Input}, {"output", r.Output}} {
		if l.m != nil && !tos(l.m) {
			d.Add(wire.Issue{Code: "location_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: l.path,
				Message: l.path + " must be a TOS object, tos://bucket/key"})
		}
	}
	if m := mediawire.Mark(r.Extra, dn, "model"); m == "" && r.Model != "" && !version.MatchString(r.Model) {
		d.Note("model_version_missing", "model", "the model id has no version (-YYMMDD); Ark requires ModelVersion")
	}
	if r.Endpoint != "" {
		d.Add(wire.Unrep("field_unrepresentable", "endpoint", wire.ImpactRemovesSetting, "an Ark batch job's requests take the job's model"))
	}
	if r.Page != nil {
		d.Add(wire.Unrep("field_unrepresentable", "page", wire.ImpactRemovesSetting, "a create takes no page"))
	}
	if r.ID != "" {
		d.Add(wire.Unrep("field_unrepresentable", "id", wire.ImpactRemovesMetadata, "a create takes no id"))
	}
}

// encodeCreate writes a create's body: Name, Description, ModelReference, the TOS locations,
// ProjectName, CompletionWindow, Tags and the other Extra fields.
func encodeCreate(d string, r *neutral.BatchRequest) (*wirejson.Builder, error) {
	if r.Model == "" || r.Name == "" || r.Input == nil || r.Output == nil {
		return nil, fmt.Errorf("%s: a batch job needs a model, a name, the input file and the output folder", d)
	}
	in, err := location(d, "input", r.Input)
	if err != nil {
		return nil, err
	}
	out, err := location(d, "output", r.Output)
	if err != nil {
		return nil, err
	}
	b := &wirejson.Builder{}
	b.Set("Name", r.Name)
	if r.Description != "" {
		b.Set("Description", r.Description)
	}
	b.Set("ModelReference", modelRef(d, r.Model, r.Extra))
	b.Set("InputFileTosLocation", in)
	b.Set("OutputDirTosLocation", out)
	extra := mediawire.Wire(r.Extra, d)
	if v, ok := extra["ProjectName"]; ok {
		b.Set("ProjectName", v)
	}
	if r.Window != "" {
		b.Set("CompletionWindow", r.Window)
	}
	if len(r.Metadata) > 0 {
		var order []string
		_ = json.Unmarshal(r.Extra.Of(d)["@tags"], &order)
		b.Set("Tags", tags(r.Metadata, order))
	}
	b.Merge(extra)
	return b, nil
}

// modelRef writes {"FoundationModel": {"Name", "ModelVersion"}} from a model id, or {"CustomModelId"}.
func modelRef(d, model string, x neutral.Extra) json.RawMessage {
	var ref wirejson.Builder
	switch mediawire.Mark(x, d, "model") {
	case "custom":
		ref.Set("CustomModelId", model)
	default:
		var fm wirejson.Builder
		if m := version.FindStringSubmatch(model); m != nil && mediawire.Mark(x, d, "model") != "name" {
			fm.Set("Name", m[1])
			fm.Set("ModelVersion", m[2])
		} else {
			fm.Set("Name", model)
		}
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(x.Of(d)["@foundation_model"], &rest)
		fm.Merge(rest)
		ref.Set("FoundationModel", json.RawMessage(fm.Bytes()))
	}
	return ref.Bytes()
}

// unmodelRef reads a ModelReference into a model id, marking in x how to write it back.
func unmodelRef(d string, raw json.RawMessage, x *neutral.Extra) (string, error) {
	ref, err := wirejson.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%s: ModelReference: %w", d, err)
	}
	var model string
	if id := ref.String("CustomModelId"); id != "" {
		model = id
		mediawire.SetMark(x, d, "model", "custom")
	}
	if raw, ok := ref.TakeRaw("FoundationModel"); ok {
		fm, err := wirejson.Parse(raw)
		if err != nil {
			return "", fmt.Errorf("%s: FoundationModel: %w", d, err)
		}
		name, ver := fm.String("Name"), fm.String("ModelVersion")
		if ver != "" && version.MatchString(name+"-"+ver) {
			model = name + "-" + ver
		} else {
			model = name
			mediawire.SetMark(x, d, "model", "name")
		}
		if rest := fm.Rest(); rest != nil {
			x.Set(d, "@foundation_model", mediawire.JSON(rest))
		}
	}
	return model, nil
}

// decodeCreate reads a create's body.
func decodeCreate(d string, o wirejson.Object) (*neutral.BatchRequest, error) {
	r := &neutral.BatchRequest{Operation: neutral.OpCreate, Name: o.String("Name"), Description: o.String("Description"),
		Window: o.String("CompletionWindow")}
	if raw, ok := o.TakeRaw("ModelReference"); ok {
		m, err := unmodelRef(d, raw, &r.Extra)
		if err != nil {
			return nil, err
		}
		r.Model = m
	}
	var err error
	for field, dst := range map[string]**neutral.Media{"InputFileTosLocation": &r.Input, "OutputDirTosLocation": &r.Output} {
		if raw, ok := o.TakeRaw(field); ok {
			if *dst, err = unlocation(raw); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", d, field, err)
			}
		}
	}
	md, err := untags(d, o, &r.Extra)
	if err != nil {
		return nil, err
	}
	r.Metadata = md
	mediawire.Keep(&r.Extra, d, o.Rest())
	return r, nil
}

// location writes a tos://bucket/key URL as {"BucketName", "ObjectKey"}.
// tos reports whether a location is a TOS object, tos://bucket/key.
func tos(m *neutral.Media) bool {
	rest, ok := strings.CutPrefix(m.URL, "tos://")
	bucket, key, _ := strings.Cut(rest, "/")
	return ok && bucket != "" && key != ""
}

func location(d, field string, m *neutral.Media) (json.RawMessage, error) {
	if !tos(m) {
		return nil, fmt.Errorf("%s: %s must be a TOS object, tos://bucket/key", d, field)
	}
	rest := strings.TrimPrefix(m.URL, "tos://")
	bucket, key, _ := strings.Cut(rest, "/")
	return mediawire.JSON(map[string]string{"BucketName": bucket, "ObjectKey": key}), nil
}

func unlocation(raw json.RawMessage) (*neutral.Media, error) {
	var l struct {
		BucketName, ObjectKey string
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, err
	}
	return &neutral.Media{URL: "tos://" + l.BucketName + "/" + l.ObjectKey}, nil
}

// tags writes metadata as [{"Key", "Value"}], in the order given, then the other keys in name order.
func tags(md map[string]string, order []string) []map[string]string {
	seen := map[string]bool{}
	var out []map[string]string
	for _, k := range order {
		if v, ok := md[k]; ok && !seen[k] {
			out, seen[k] = append(out, map[string]string{"Key": k, "Value": v}), true
		}
	}
	var rest []string
	for k := range md {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		out = append(out, map[string]string{"Key": k, "Value": md[k]})
	}
	return out
}

// untags reads Tags into metadata, their order into the "@tags" mark.
func untags(d string, o wirejson.Object, x *neutral.Extra) (map[string]string, error) {
	var ts []struct{ Key, Value string }
	if _, err := o.Take("Tags", &ts); err != nil {
		return nil, fmt.Errorf("%s: Tags: %w", d, err)
	}
	if len(ts) == 0 {
		return nil, nil
	}
	md := map[string]string{}
	order := []string{}
	for _, t := range ts {
		md[t.Key] = t.Value
		order = append(order, t.Key)
	}
	x.Set(d, "@tags", mediawire.JSON(order))
	return md, nil
}

// phases maps Status.Phase to the neutral job status: Queued, Initializing, Running, Completed;
// Terminating while a stop takes effect, then Terminated; Failed.
var phases = map[string]neutral.JobStatus{"Queued": neutral.JobPending, "Initializing": neutral.JobPending,
	"Running": neutral.JobRunning, "Completed": neutral.JobCompleted, "Terminating": neutral.JobRunning,
	"Terminated": neutral.JobCancelled, "Failed": neutral.JobFailed}

var wirePhases = map[neutral.JobStatus]string{neutral.JobPending: "Queued", neutral.JobRunning: "Running",
	neutral.JobCompleted: "Completed", neutral.JobCancelled: "Terminated", neutral.JobFailed: "Failed",
	neutral.JobExpired: "Failed"}

const rfc3339 = "2006-01-02T15:04:05Z07:00"

// unixOf reads an RFC 3339 time; ok is false when the text would not be written back the same.
func unixOf(s string) (int64, bool) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, false
	}
	return t.Unix(), t.UTC().Format(rfc3339) == s
}

func timeOf(u int64) string { return time.Unix(u, 0).UTC().Format(rfc3339) }

// decodeJob reads a job object (GetBatchInferenceJob's Result, a ListBatchInferenceJobs item): Status
// Phase is the job's status, its Message the error of a failed job; RequestCounts are the counts;
// CreateTime and ExpireTime the creation and expiry; the error file is Errors.
func decodeJob(d string, raw json.RawMessage) (neutral.Batch, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Batch{}, fmt.Errorf("%s: job: %w", d, err)
	}
	b := neutral.Batch{Job: neutral.Job{ID: o.String("Id")}, Name: o.String("Name"), Description: o.String("Description"),
		Window: o.String("CompletionWindow")}
	if raw, ok := o.TakeRaw("Status"); ok {
		so, err := wirejson.Parse(raw)
		if err != nil {
			return b, fmt.Errorf("%s: Status: %w", d, err)
		}
		phase, msg := so.String("Phase"), so.String("Message")
		b.Status, b.Detail = phases[phase], phase
		if b.Status == neutral.JobFailed && msg != "" {
			b.Error = &neutral.Error{Kind: neutral.ErrOther, Message: msg, Origin: d}
		} else if msg != "" {
			so["Message"] = mediawire.JSON(msg)
		}
		if rest := so.Rest(); rest != nil {
			b.Extra.Set(d, "@status", mediawire.JSON(rest))
		}
	}
	if raw, ok := o.TakeRaw("ModelReference"); ok {
		if b.Model, err = unmodelRef(d, raw, &b.Extra); err != nil {
			return b, err
		}
	}
	for field, dst := range map[string]**neutral.Media{"InputFileTosLocation": &b.Input, "OutputDirTosLocation": &b.Output,
		"ErrorFileTosLocation": &b.Errors} {
		if raw, ok := o.TakeRaw(field); ok {
			if *dst, err = unlocation(raw); err != nil {
				return b, fmt.Errorf("%s: %s: %w", d, field, err)
			}
		}
	}
	if raw, ok := o["RequestCounts"]; ok {
		var c struct{ Total, Completed, Failed *int }
		if json.Unmarshal(raw, &c) == nil && c.Total != nil && c.Completed != nil && c.Failed != nil {
			b.Counts = &neutral.BatchCounts{Total: *c.Total, Completed: *c.Completed, Failed: *c.Failed}
			delete(o, "RequestCounts")
		}
	}
	for field, dst := range map[string]*int64{"CreateTime": &b.CreatedAt, "ExpireTime": &b.ExpiresAt} {
		if s := o.String(field); s != "" {
			u, exact := unixOf(s)
			*dst = u
			if !exact {
				b.Extra.Set(d, field, mediawire.JSON(s))
			}
		}
	}
	if b.Metadata, err = untags(d, o, &b.Extra); err != nil {
		return b, err
	}
	mediawire.Keep(&b.Extra, d, o.Rest())
	return b, nil
}

// encodeJob writes a job object back.
func encodeJob(d string, b neutral.Batch) json.RawMessage {
	var o wirejson.Builder
	o.Set("Id", b.ID)
	if b.Name != "" {
		o.Set("Name", b.Name)
	}
	if b.Description != "" {
		o.Set("Description", b.Description)
	}
	for _, l := range []struct {
		field string
		m     *neutral.Media
	}{{"InputFileTosLocation", b.Input}, {"OutputDirTosLocation", b.Output}, {"ErrorFileTosLocation", b.Errors}} {
		if l.m != nil {
			if raw, err := location(d, l.field, l.m); err == nil {
				o.Set(l.field, raw)
			}
		}
	}
	if b.Window != "" {
		o.Set("CompletionWindow", b.Window)
	}
	if b.Status != "" {
		var s wirejson.Builder
		phase := b.Detail
		if _, ok := phases[phase]; !ok || phases[phase] != b.Status {
			phase = wirePhases[b.Status]
		}
		s.Set("Phase", phase)
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(b.Extra.Of(d)["@status"], &rest)
		if _, ok := rest["PhaseTime"]; ok {
			s.Set("PhaseTime", rest["PhaseTime"])
		}
		if b.Error != nil {
			s.Set("Message", b.Error.Message)
		}
		s.Merge(rest)
		o.Set("Status", json.RawMessage(s.Bytes()))
	}
	if b.Model != "" {
		o.Set("ModelReference", modelRef(d, b.Model, b.Extra))
	}
	if c := b.Counts; c != nil {
		o.Set("RequestCounts", map[string]int{"Total": c.Total, "Completed": c.Completed, "Failed": c.Failed})
	}
	if len(b.Metadata) > 0 {
		var order []string
		_ = json.Unmarshal(b.Extra.Of(d)["@tags"], &order)
		o.Set("Tags", tags(b.Metadata, order))
	}
	extra := mediawire.Wire(b.Extra, d)
	if v, ok := extra["ProjectName"]; ok {
		o.Set("ProjectName", v)
	}
	for _, t := range []struct {
		field string
		u     int64
	}{{"CreateTime", b.CreatedAt}, {"UpdateTime", 0}, {"ExpireTime", b.ExpiresAt}} {
		if v, ok := extra[t.field]; ok {
			o.Set(t.field, v)
		} else if t.u != 0 {
			o.Set(t.field, timeOf(t.u))
		}
	}
	o.Merge(extra)
	return o.Bytes()
}
