package embed

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- polling

// EncodePoll is GET embed-v2/tasks/{task_id}; its answer decodes with DecodeResponse (a ready task
// carries its vectors).
func (codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: PathTasks + "/" + url.PathEscape(id)}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	if w.Method != http.MethodGet && w.Method != "" {
		return "", false
	}
	p, _, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	id, ok := strings.CutPrefix(p, PathTasks+"/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	id, err := url.PathUnescape(id)
	return id, err == nil
}

// ---------------------------------------------------------------- listing

// Query parameters of the list.
const (
	queryStatus = "status"
	queryPage   = "page"
	queryLimit  = "page_limit"
)

// EncodeList is GET embed-v2/tasks: the state as status, the page's number and limit as page and
// page_limit; started_at, ended_at and other parameters from the query's Extra. The API filters by
// neither model nor id: a query's Model and IDs are not sent.
func (codec) EncodeList(q *neutral.JobQuery) *wire.Outbound {
	v := url.Values{}
	if q.Status != "" {
		v.Set(queryStatus, statusWord(&neutral.Job{Status: q.Status}))
	}
	if p := q.Page; p != nil {
		if p.Number != nil {
			v.Set(queryPage, strconv.Itoa(*p.Number))
		}
		if p.Limit != nil {
			v.Set(queryLimit, strconv.Itoa(*p.Limit))
		}
	}
	for k, raw := range mediawire.Wire(q.Extra, Name) {
		v.Set(k, mediawire.FormValue(raw))
	}
	path := PathTasks
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	return &wire.Outbound{Method: http.MethodGet, Path: path}
}

// DecodeList reads a list request; a status the API does not name, and other parameters, stay in Extra.
func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	p, raw, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != PathTasks || w.Method != http.MethodGet {
		return nil, false
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	q := &neutral.JobQuery{}
	for _, k := range wire.SortedKeys(v) {
		val := v.Get(k)
		switch k {
		case queryStatus:
			if s := jobStatus(val); s != "" {
				q.Status = s
				continue
			}
		case queryPage, queryLimit:
			if n, err := strconv.Atoi(val); err == nil {
				if q.Page == nil {
					q.Page = &neutral.Page{}
				}
				if k == queryPage {
					q.Page.Number = &n
				} else {
					q.Page.Limit = &n
				}
				continue
			}
		}
		q.Extra.Set(Name, k, mediawire.JSON(val))
	}
	return q, true
}

// DecodeJobs reads a page of tasks: each task's _id, status, model_name and created_at and updated_at (RFC
// 3339, as Unix seconds; the strings kept in its Extra), its *_embedding metadata in its Extra;
// page_info's total_results is Total and a page before total_page HasMore (Next the next page's number).
func (c codec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := strictObject("response", w.Body)
	if err != nil {
		return nil, err
	}
	pg := &neutral.JobPage{Jobs: []neutral.ListedJob{}, Origin: Name}
	if raw, ok := o.TakeRaw(memberData); ok && string(raw) != "null" {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("%s response: data: %w", Name, err)
		}
		for _, it := range items {
			j, err := listedTask(it)
			if err != nil {
				return nil, err
			}
			pg.Jobs = append(pg.Jobs, j)
		}
	}
	if raw, ok := o["page_info"]; ok {
		var info struct {
			Page         *int `json:"page"`
			TotalPage    *int `json:"total_page"`
			TotalResults *int `json:"total_results"`
		}
		if err := json.Unmarshal(raw, &info); err != nil {
			return nil, fmt.Errorf("%s response: page_info: %w", Name, err)
		}
		pg.Total = info.TotalResults
		if info.Page != nil && info.TotalPage != nil && *info.Page < *info.TotalPage {
			pg.HasMore, pg.Next = true, strconv.Itoa(*info.Page+1)
		}
	}
	mediawire.Keep(&pg.Extra, Name, o.Rest())
	return pg, nil
}

func listedTask(raw []byte) (neutral.ListedJob, error) {
	var j neutral.ListedJob
	o, err := strictObject("task", raw)
	if err != nil {
		return j, err
	}
	var status string
	if _, err := take(o, memberID, &j.ID); err != nil {
		return j, err
	}
	if _, err := take(o, memberModel, &j.Model); err != nil {
		return j, err
	}
	if _, err := take(o, memberStatus, &status); err != nil {
		return j, err
	}
	j.Status, j.Detail = jobStatus(status), status
	for _, k := range [...]string{memberCreated, memberUpdated} {
		var s string
		if raw, ok := o[k]; ok && json.Unmarshal(raw, &s) == nil {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				if k == memberCreated {
					j.Created = t.Unix()
				} else {
					j.Updated = t.Unix()
				}
			}
		}
	}
	mediawire.Keep(&j.Extra, Name, o.Rest())
	return j, nil
}

// EncodeJobs writes a page of tasks: data, then page_info as it came (or total_results from Total).
func (codec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) {
	x := p.Extra.Of(Name)
	var w writer
	w.open('{')
	w.key(memberData)
	w.open('[')
	for i := range p.Jobs {
		j := &p.Jobs[i]
		jx := j.Extra.Of(Name)
		w.elem()
		w.open('{')
		if j.ID != "" {
			w.member(memberID, j.ID)
		}
		if j.Model != "" {
			w.member(memberModel, j.Model)
		}
		if j.Status != "" || j.Detail != "" {
			w.member(memberStatus, statusWord(&j.Job))
		}
		for _, k := range [...]string{memberCreated, memberUpdated} {
			unix := j.Created
			if k == memberUpdated {
				unix = j.Updated
			}
			if raw, ok := jx[k]; ok {
				w.member(k, raw)
			} else if unix != 0 {
				w.member(k, time.Unix(unix, 0).UTC().Format(time.RFC3339))
			}
		}
		w.ordered(jx, nil, memberCreated, memberUpdated)
		w.close('}')
	}
	w.close(']')
	if raw, ok := x["page_info"]; ok {
		w.member("page_info", raw)
	} else if p.Total != nil {
		w.key("page_info")
		w.open('{')
		w.member("total_results", *p.Total)
		w.close('}')
	}
	w.ordered(x, nil, "page_info")
	w.close('}')
	return wire.JSONResponse(w.body().Flat()), nil
}
