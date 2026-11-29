package videov2

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Cancelling and listing tasks: DELETE /v2/video_generation/{task_id} cancels a queued task or deletes a
// finished one (its answer, {"task_id", "action", "status"}, action and status cancelled or deleted, decodes
// with DecodeCancelled); GET
// /v2/query/video_generation lists the last seven days' tasks, by page_num and page_size, filtered by
// filter.status, filter.task_ids, filter.model and filter.task_type (kept in the query's Extra).
// Sources: https://platform.minimax.io/docs/api-reference/video-generation-v2-delete.md ,
// .../video-generation-v2-list.md .

const listPath = "v2/query/video_generation"

var (
	_ wire.Cancels = codec{}
	_ wire.Lists   = codec{}
)

func (codec) EncodeCancel(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodDelete, Path: GenerationPath + "/" + id}
}

func (codec) DecodeCancel(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), GenerationPath+"/")
	if !ok || w.Method != http.MethodDelete || id == "" || strings.ContainsAny(id, "/?") {
		return "", false
	}
	return id, true
}

// DecodeCancelled reads a cancel's answer, {"task_id", "action", "status"}: action is what was done,
// cancelled (a queued task) or deleted (a finished task's record).
func (c codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s cancel: %w", Name, err)
	}
	if e := mmwire.Failed(Name, w.Status, o["base_resp"]); e != nil {
		return nil, e
	}
	r := &neutral.Cancellation{ID: o.String("task_id"), Origin: Name}
	var action, status string
	_ = json.Unmarshal(o["action"], &action)
	_ = json.Unmarshal(o["status"], &status)
	if action == "cancelled" || action == "deleted" {
		r.Done = neutral.CancelOutcome(action)
		delete(o, "action")
		if status == action {
			delete(o, "status")
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// EncodeCancelled writes a cancel's answer; status repeats the action, as the API's does.
func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	var b wirejson.Builder
	b.Set("task_id", c.ID)
	if c.Done != "" {
		b.Set("action", string(c.Done))
		b.Set("status", string(c.Done))
	}
	b.Merge(mediawire.Wire(c.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) EncodeList(q *neutral.JobQuery) *wire.Outbound {
	v := url.Values{}
	if p := q.Page; p != nil {
		if p.Number != nil {
			v.Set("page_num", strconv.Itoa(*p.Number))
		}
		if p.Limit != nil {
			v.Set("page_size", strconv.Itoa(*p.Limit))
		}
	}
	if q.Status != "" {
		v.Set("filter.status", wireStatuses[q.Status])
	}
	for _, id := range q.IDs {
		v.Add("filter.task_ids", id)
	}
	if q.Model != "" {
		v.Set("filter.model", q.Model)
	}
	for k, raw := range mediawire.Wire(q.Extra, Name) {
		v.Set(k, mediawire.FormValue(raw))
	}
	path := listPath
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	return &wire.Outbound{Method: http.MethodGet, Path: path}
}

func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	p, raw, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != listPath || w.Method != http.MethodGet {
		return nil, false
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	q := &neutral.JobQuery{Model: v.Get("filter.model"), IDs: v["filter.task_ids"]}
	if st := v.Get("filter.status"); st != "" {
		if q.Status = statuses[st]; q.Status == "" {
			q.Extra.Set(Name, "filter.status", mediawire.JSON(st))
		}
	}
	if n, err := strconv.Atoi(v.Get("page_num")); err == nil {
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
		case "page_num", "page_size", "filter.status", "filter.task_ids", "filter.model":
		default:
			q.Extra.Set(Name, k, mediawire.JSON(v.Get(k)))
		}
	}
	return q, true
}

// DecodeJobs reads {"items", "total"}: each item is a task as a query shows it.
func (c codec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s list: %w", Name, err)
	}
	p := &neutral.JobPage{Origin: Name, Jobs: []neutral.ListedJob{}}
	var items []json.RawMessage
	if _, err := o.Take("items", &items); err != nil {
		return nil, err
	}
	var total int
	if ok, err := o.Take("total", &total); err != nil {
		return nil, err
	} else if ok {
		p.Total = &total
	}
	for _, it := range items {
		t, err := wirejson.Parse(it)
		if err != nil {
			return nil, err
		}
		j := neutral.ListedJob{Model: t.String("model")}
		j.ID = t.String("id")
		if st := t.String("status"); st != "" {
			j.Status, j.Detail = statuses[st], st
		}
		if raw, ok := t.TakeRaw("error"); ok && string(raw) != "null" {
			var e struct{ Code, Message string }
			if err := json.Unmarshal(raw, &e); err != nil {
				return nil, fmt.Errorf("error: %w", err)
			}
			n, _ := strconv.Atoi(e.Code)
			j.Error = mmwire.FromCode(Name, 0, n, e.Message)
			j.Error.Code = e.Code
		}
		if _, err := t.Take("created_at", &j.Created); err != nil {
			return nil, err
		}
		if _, err := t.Take("updated_at", &j.Updated); err != nil {
			return nil, err
		}
		mediawire.Keep(&j.Extra, Name, t.Rest())
		p.Jobs = append(p.Jobs, j)
	}
	mediawire.Keep(&p.Extra, Name, o.Rest())
	return p, nil
}

func (codec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) {
	items := []json.RawMessage{}
	for _, j := range p.Jobs {
		var b wirejson.Builder
		b.Set("id", j.ID)
		if j.Model != "" {
			b.Set("model", j.Model)
		}
		st := j.Detail
		if statuses[st] != j.Status {
			st = wireStatuses[j.Status]
		}
		b.Set("status", st)
		if j.Error != nil {
			code := j.Error.Code
			if j.Error.Origin != Name || code == "" {
				code = strconv.Itoa(mmwire.Code(Name, j.Error))
			}
			b.Set("error", map[string]string{"code": code, "message": j.Error.Message})
		}
		if j.Created != 0 {
			b.Set("created_at", j.Created)
		}
		if j.Updated != 0 {
			b.Set("updated_at", j.Updated)
		}
		b.Merge(mediawire.Wire(j.Extra, Name))
		items = append(items, b.Bytes())
	}
	var b wirejson.Builder
	b.Set("items", items)
	if p.Total != nil {
		b.Set("total", *p.Total)
	}
	b.Merge(mediawire.Wire(p.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}
