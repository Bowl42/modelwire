package tasks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/ark/internal/arkerr"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Cancelling and listing tasks: DELETE /contents/generations/tasks/{id} cancels a queued task or deletes
// the record of a finished one (no response body); GET /contents/generations/tasks lists tasks by
// page_num and page_size, filtered by filter.status, filter.task_ids, filter.model (and
// filter.service_tier, kept in the query's Extra), answering {"items", "total"}.
// Sources (checked 2026-11-18): https://docs.byteplus.com/en/docs/ModelArk/list-video-generation-tasks-api ,
// .../cancel-or-delete-video-generation-tasks-api (https://docs.volcengine.com/docs/zh/ark/ the same).

var (
	_ wire.Cancels = codec{}
	_ wire.Lists   = codec{}
)

func (codec) EncodeCancel(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodDelete, Path: Path + "/" + id}
}

func (codec) DecodeCancel(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), Path+"/")
	if !ok || w.Method != http.MethodDelete || id == "" || strings.ContainsAny(id, "/?") {
		return "", false
	}
	return id, true
}

// DecodeCancelled reads a cancel's answer, which has no body: it says neither the task nor whether it was
// cancelled or deleted.
func (c codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return &neutral.Cancellation{Origin: Name}, nil
}

// EncodeCancelled writes a cancel's answer: 200 without a body.
func (codec) EncodeCancelled(*neutral.Cancellation) (*wire.Response, error) {
	return &wire.Response{Status: http.StatusOK, Headers: wire.JSONHeader()}, nil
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
	path := Path
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	return &wire.Outbound{Method: http.MethodGet, Path: path}
}

func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	p, raw, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != Path || w.Method != http.MethodGet {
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

// unix reads a time the API writes as a number or a numeric string, keeping which.
func unix(t wirejson.Object, field string, x *neutral.Extra) (int64, error) {
	raw, ok := t.TakeRaw(field)
	if !ok {
		return 0, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		mediawire.SetMark(x, Name, field, "string")
		raw = json.RawMessage(s)
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", field, err)
	}
	return n, nil
}

func writeUnix(b *wirejson.Builder, field string, n int64, x neutral.Extra) {
	if n == 0 {
		return
	}
	if mediawire.Mark(x, Name, field) == "string" {
		b.Set(field, strconv.FormatInt(n, 10))
	} else {
		b.Set(field, n)
	}
}

// DecodeJobs reads {"items", "total"}.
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
		if raw, ok := t.TakeRaw("error"); ok {
			if string(raw) == "null" {
				mediawire.SetMark(&j.Extra, Name, "error", "null")
			}
			j.Error = arkerr.Job(Name, raw)
		}
		if j.Created, err = unix(t, "created_at", &j.Extra); err != nil {
			return nil, err
		}
		if j.Updated, err = unix(t, "updated_at", &j.Extra); err != nil {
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
		switch {
		case j.Error != nil:
			code := j.Error.Code
			if code == "" || j.Error.Origin != Name {
				code = "InternalServiceError"
			}
			b.Set("error", map[string]string{"code": code, "message": j.Error.Message})
		case mediawire.Mark(j.Extra, Name, "error") == "null":
			b.Set("error", nil)
		}
		writeUnix(&b, "created_at", j.Created, j.Extra)
		writeUnix(&b, "updated_at", j.Updated, j.Extra)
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
