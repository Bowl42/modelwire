package dsapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// The task API's management requests, the same for every kind of asynchronous task: POST
// /api/v1/tasks/{task_id}/cancel cancels a PENDING task (answer {"request_id"}: it was cancelled); GET /api/v1/tasks lists
// the account's tasks of the last 24 hours by default (start_time and end_time, YYYYMMDDhhmmss, at most
// 24 hours apart, kept in the query's Extra; status, model_name, task_id, page_no, page_size), answering
// {"data", "page_no", "page_size", "total_page", "total"}; each item's gmt_create (milliseconds) is the
// job's Created, the rest stays in its Extra. The list takes one task_id: a query of several ids is sent
// without that filter. Source (checked 2026-11-18):
// https://help.aliyun.com/zh/model-studio/manage-asynchronous-tasks .

// EncodeCancel is the request that cancels a task.
func EncodeCancel(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodPost, Path: TasksPrefix + id + "/cancel"}
}

// DecodeCancel reads the task id of a cancel request.
func DecodeCancel(w *wire.Inbound) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), TasksPrefix)
	id, ok2 := strings.CutSuffix(rest, "/cancel")
	if !ok || !ok2 || w.Method != http.MethodPost || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// DecodeCancelled reads a cancel's answer, {"request_id"} (kept in Extra): it names no task.
func DecodeCancelled(origin string, w *wire.Response) (*neutral.Cancellation, error) {
	if w.Status >= 400 {
		return nil, DecodeError(origin, w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s cancel: %w", origin, err)
	}
	if _, ok := o["code"]; ok {
		return nil, DecodeError(origin, w)
	}
	c := &neutral.Cancellation{Origin: origin, Done: neutral.CancelCancelled}
	mediawire.Keep(&c.Extra, origin, o.Rest())
	return c, nil
}

// EncodeCancelled writes a cancel's answer: the request_id kept in Extra, where there is one.
func EncodeCancelled(origin string, c *neutral.Cancellation) (*wire.Response, error) {
	var b wirejson.Builder
	b.Merge(mediawire.Wire(c.Extra, origin))
	return wire.JSONResponse(b.Bytes()), nil
}

const listPath = "api/v1/tasks"

// EncodeList is the request that lists tasks.
func EncodeList(origin string, q *neutral.JobQuery) *wire.Outbound {
	v := url.Values{}
	if q.Status != "" {
		v.Set("status", WireStatuses[q.Status])
	}
	if q.Model != "" {
		v.Set("model_name", q.Model)
	}
	if len(q.IDs) == 1 {
		v.Set("task_id", q.IDs[0])
	}
	if p := q.Page; p != nil {
		if p.Number != nil {
			v.Set("page_no", strconv.Itoa(*p.Number))
		}
		if p.Limit != nil {
			v.Set("page_size", strconv.Itoa(*p.Limit))
		}
	}
	for k, raw := range mediawire.Wire(q.Extra, origin) {
		v.Set(k, mediawire.FormValue(raw))
	}
	path := listPath
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	return &wire.Outbound{Method: http.MethodGet, Path: path}
}

// DecodeList reads a list request.
func DecodeList(origin string, w *wire.Inbound) (*neutral.JobQuery, bool) {
	p, raw, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != listPath || w.Method != http.MethodGet {
		return nil, false
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	q := &neutral.JobQuery{Model: v.Get("model_name")}
	if id := v.Get("task_id"); id != "" {
		q.IDs = []string{id}
	}
	if st := v.Get("status"); st != "" {
		if q.Status = Statuses[st]; q.Status == "" || WireStatuses[q.Status] != st {
			q.Status = ""
			q.Extra.Set(origin, "status", mediawire.JSON(st))
		}
	}
	if n, err := strconv.Atoi(v.Get("page_no")); err == nil {
		q.Page = &neutral.Page{Number: &n}
	}
	if n, err := strconv.Atoi(v.Get("page_size")); err == nil {
		if q.Page == nil {
			q.Page = &neutral.Page{}
		}
		q.Page.Limit = &n
	}
	for k := range v {
		switch k {
		case "status", "model_name", "task_id", "page_no", "page_size":
		default:
			q.Extra.Set(origin, k, mediawire.JSON(v.Get(k)))
		}
	}
	return q, true
}

// DecodeJobs reads a task list.
func DecodeJobs(origin string, w *wire.Response) (*neutral.JobPage, error) {
	if w.Status >= 400 {
		return nil, DecodeError(origin, w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s list: %w", origin, err)
	}
	if _, ok := o["code"]; ok && o["data"] == nil {
		return nil, DecodeError(origin, w)
	}
	p := &neutral.JobPage{Origin: origin, Jobs: []neutral.ListedJob{}}
	var items []json.RawMessage
	if _, err := o.Take("data", &items); err != nil {
		return nil, err
	}
	var total int
	if ok, err := o.Take("total", &total); err != nil {
		return nil, err
	} else if ok {
		p.Total = &total
	}
	var no, pages int
	_ = json.Unmarshal(o["page_no"], &no)
	_ = json.Unmarshal(o["total_page"], &pages)
	p.HasMore = no > 0 && no < pages
	for _, it := range items {
		t, err := wirejson.Parse(it)
		if err != nil {
			return nil, err
		}
		j := neutral.ListedJob{Model: t.String("model_name")}
		j.ID = t.String("task_id")
		if st := t.String("status"); st != "" {
			j.Status, j.Detail = Statuses[st], st
		}
		if _, err := t.Take("gmt_create", &j.Created); err != nil {
			return nil, err
		}
		mediawire.Keep(&j.Extra, origin, t.Rest())
		p.Jobs = append(p.Jobs, j)
	}
	mediawire.Keep(&p.Extra, origin, o.Rest())
	return p, nil
}

// EncodeJobs writes a task list; HasMore is the list's page_no and total_page, kept in Extra.
func EncodeJobs(origin string, p *neutral.JobPage) (*wire.Response, error) {
	items := []json.RawMessage{}
	for _, j := range p.Jobs {
		var b wirejson.Builder
		if j.Created != 0 {
			b.Set("gmt_create", j.Created)
		}
		if j.Model != "" {
			b.Set("model_name", j.Model)
		}
		st := j.Detail
		if Statuses[st] != j.Status {
			st = WireStatuses[j.Status]
		}
		b.Set("status", st)
		b.Set("task_id", j.ID)
		b.Merge(mediawire.Wire(j.Extra, origin))
		items = append(items, b.Bytes())
	}
	var b wirejson.Builder
	if p.Total != nil {
		b.Set("total", *p.Total)
	}
	b.Set("data", items)
	b.Merge(mediawire.Wire(p.Extra, origin))
	return wire.JSONResponse(b.Bytes()), nil
}
