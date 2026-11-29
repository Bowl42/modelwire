// Package queue holds what fal's two Queue API codecs (fal.queue_images, fal.queue_videos) share: the
// paths of submit, status, result and cancel, the queue status object, the error bodies, file objects, and
// the choice of an endpoint's input field names.
//
// A job's id is the request's path under the base https://queue.fal.run as the submit answer's
// response_url gives it ({owner}/{app}/requests/{request_id}): fal says not to build the status, result and
// cancel URLs, which use only the owner and the app of a model id that may have an endpoint path after them.
// Sources (checked 2026-11-19): https://fal.ai/docs/api-reference/inference-api/index.md and the queue
// operation pages under https://fal.ai/docs/api-reference/inference-api/queue/ (submit, status, result,
// cancel). Error reasons (checked 2026-11-20): https://fal.ai/docs/documentation/model-apis/errors.md (Model
// Errors: content_policy_violation with categories, moderation; file_download_error, media_fetch;
// unsupported_image_format, unsupported_audio_format and unsupported_video_format, unsupported_input; the
// Request Error Types name none).
package queue

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// BaseURL is the Queue API's base; queue.falrun.com is its backup host.
const BaseURL = "https://queue.fal.run"

// BillableUnitsHeader reports a request's billable units, when the model reports them.
const BillableUnitsHeader = "X-Fal-Billable-Units"

// Meter is the registry meter the billable units count in.
const Meter = "billing_units"

const requests = "/requests/"

// SubmitPath is the path a request for model (an endpoint id, owner/app[/path]) is submitted to.
func SubmitPath(model string) string {
	segs := strings.Split(strings.Trim(model, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// ModelOf reads the endpoint id from a submit path.
func ModelOf(path string) string {
	p, _, _ := strings.Cut(strings.Trim(path, "/"), "?")
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}

// Submit is the request that queues a body for model.
func Submit(model string, body []byte) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodPost, Path: SubmitPath(model),
		Headers: wire.JSONHeader(), Body: ibody.Bytes(body)}
}

// IsSubmit reports whether w submits a request (POST to a model path that is no request path).
func IsSubmit(w *wire.Inbound) bool {
	p, _, _ := strings.Cut(strings.Trim(w.Path, "/"), "?")
	return (w.Method == "" || w.Method == http.MethodPost) && p != "" && !strings.Contains("/"+p+"/", requests)
}

func Poll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: id + "/status"}
}

func Result(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: id}
}

func Cancel(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodPut, Path: id + "/cancel"}
}

// isID reports whether p is a request path: {owner}/{app}[/...]/requests/{request_id}.
func isID(p string) bool {
	head, rid, ok := strings.Cut(p, requests)
	return ok && head != "" && rid != "" && !strings.ContainsAny(rid, "/?") && !strings.Contains(head, "?")
}

// readID reads the job id from w: the path with suffix removed, for the method.
func readID(w *wire.Inbound, method, suffix string) (string, bool) {
	if w.Method != method {
		return "", false
	}
	p := strings.Trim(w.Path, "/")
	if i := strings.IndexByte(p, '?'); i >= 0 {
		if method != http.MethodGet || !onlyLogs(p[i+1:]) {
			return "", false
		}
		p = p[:i]
	}
	id, ok := strings.CutSuffix(p, suffix)
	if !ok || !isID(id) {
		return "", false
	}
	return id, true
}

func onlyLogs(q string) bool {
	v, err := url.ParseQuery(q)
	if err != nil {
		return false
	}
	for k := range v {
		if k != "logs" {
			return false
		}
	}
	return true
}

func DecodePoll(w *wire.Inbound) (string, bool)   { return readID(w, http.MethodGet, "/status") }
func DecodeResult(w *wire.Inbound) (string, bool) { return readID(w, http.MethodGet, "") }
func DecodeCancel(w *wire.Inbound) (string, bool) { return readID(w, http.MethodPut, "/cancel") }

// ---------------------------------------------------------------- status

var statuses = map[string]neutral.JobStatus{"IN_QUEUE": neutral.JobPending, "IN_PROGRESS": neutral.JobRunning,
	"COMPLETED": neutral.JobCompleted}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "IN_QUEUE", neutral.JobRunning: "IN_PROGRESS",
	neutral.JobCompleted: "COMPLETED", neutral.JobFailed: "COMPLETED", neutral.JobCancelled: "COMPLETED",
	neutral.JobExpired: "COMPLETED"}

// errorKinds classifies a failed request's error_type (Request Error Types).
var errorKinds = map[string]neutral.ErrorKind{
	"request_timeout": neutral.ErrTimeout, "startup_timeout": neutral.ErrTimeout,
	"runner_connection_timeout": neutral.ErrTimeout, "runner_scheduling_failure": neutral.ErrOverloaded,
	"runner_disconnected": neutral.ErrServer, "runner_connection_refused": neutral.ErrServer,
	"runner_connection_error": neutral.ErrServer, "runner_incomplete_response": neutral.ErrServer,
	"runner_server_error": neutral.ErrServer, "internal_error": neutral.ErrServer,
	"bad_request": neutral.ErrInvalidRequest, "client_disconnected": neutral.ErrOther,
	"client_cancelled": neutral.ErrOther,
}

// IsStatus reports whether a body is a queue status object (the submit answer or a status poll's).
func IsStatus(o wirejson.Object) bool {
	var st string
	_ = json.Unmarshal(o["status"], &st)
	_, ok := statuses[st]
	return ok && o["request_id"] != nil
}

// urls are the request's URLs as fal builds them under BaseURL.
func urls(id string) map[string]string {
	u := BaseURL + "/" + id
	return map[string]string{"response_url": u, "status_url": u + "/status", "cancel_url": u + "/cancel"}
}

// ReadStatus reads a queue status object into a job: COMPLETED with an error is failed (cancelled where
// error_type is client_cancelled), without one completed, the outputs read by the result request. The
// URLs that fal would build under BaseURL from the id are not kept; others stay in x.
func ReadStatus(dialectName string, o wirejson.Object, x *neutral.Extra) neutral.Job {
	j := neutral.Job{}
	st := o.String("status")
	j.Status, j.Detail = statuses[st], st
	rid := o.String("request_id")
	j.ID = rid
	got := map[string]json.RawMessage{}
	for _, k := range []string{"response_url", "status_url", "cancel_url"} {
		if raw, ok := o.TakeRaw(k); ok {
			got[k] = raw
		}
	}
	var resp string
	_ = json.Unmarshal(got["response_url"], &resp)
	if u, err := url.Parse(resp); err == nil && resp != "" && isID(strings.Trim(u.Path, "/")) {
		j.ID = strings.Trim(u.Path, "/")
	}
	built := urls(j.ID)
	for k, raw := range got {
		var s string
		if json.Unmarshal(raw, &s) != nil || s != built[k] {
			x.Set(dialectName, k, raw)
		}
	}
	if j.ID != rid {
		if !strings.HasSuffix(j.ID, requests+rid) {
			x.Set(dialectName, "request_id", mediawire.JSON(rid))
		}
	}
	msg, typ := o.String("error"), o.String("error_type")
	if msg != "" || typ != "" {
		j.Error = &neutral.Error{Message: msg, Type: typ, Origin: dialectName, Kind: errorKinds[typ]}
		if j.Error.Kind == "" {
			j.Error.Kind = neutral.ErrOther
		}
		if j.Status == neutral.JobCompleted {
			j.Status = neutral.JobFailed
			if typ == "client_cancelled" {
				j.Status = neutral.JobCancelled
			}
		}
	}
	return j
}

// WriteStatus writes a job as a queue status object.
func WriteStatus(dialectName string, b *wirejson.Builder, j *neutral.Job, origin string, x neutral.Extra) {
	st := j.Detail
	if st == "" || origin != dialectName || statuses[st] == "" {
		st = wireStatuses[j.Status]
		if st == "" {
			st = "IN_QUEUE"
		}
	}
	b.Set("status", st)
	own := x.Of(dialectName)
	rid := j.ID
	if _, after, ok := strings.Cut(j.ID, requests); ok {
		rid = after
	}
	if raw, ok := own["request_id"]; ok {
		_ = json.Unmarshal(raw, &rid)
	}
	b.Set("request_id", rid)
	if isID(j.ID) {
		for _, k := range []string{"response_url", "status_url", "cancel_url"} {
			b.Set(k, urls(j.ID)[k])
		}
	}
	if e := j.Error; e != nil || j.Status == neutral.JobFailed || j.Status == neutral.JobCancelled {
		msg, typ := "", ""
		if e != nil {
			msg = e.Message
			if e.Origin == dialectName {
				typ = e.Type
			}
		}
		if typ == "" {
			typ = map[neutral.JobStatus]string{neutral.JobCancelled: "client_cancelled"}[j.Status]
		}
		if typ == "" && (e == nil || e.Origin != dialectName) {
			typ = "internal_error"
		}
		if msg != "" {
			b.Set("error", msg)
		}
		if typ != "" {
			b.Set("error_type", typ)
		}
	}
}

// StatusCode is the HTTP status an answer had (the status poll's 202 while not complete); 0 for 200.
func StatusCode(w *wire.Response, x *neutral.Extra, dialectName string) {
	if w.Status == http.StatusAccepted {
		mediawire.SetMark(x, dialectName, "http_status", "202")
	}
}

// Respond builds the answer with the status code the decoder kept.
func Respond(body []byte, x neutral.Extra, dialectName string) *wire.Response {
	w := wire.JSONResponse(body)
	if mediawire.Mark(x, dialectName, "http_status") == "202" {
		w.Status = http.StatusAccepted
	}
	return w
}

// ---------------------------------------------------------------- usage

// Usage reads the billable units header into usage; nil without it. A value that is no decimal number
// of 0 or more is left out (never no units, never 0): the usage then holds only its Unread entry, named
// by the header, its value as a JSON string.
func Usage(w *wire.Response) *neutral.Usage {
	v := w.Headers.Get(BillableUnitsHeader)
	if v == "" {
		return nil
	}
	s := strings.TrimSpace(v)
	n, err := neutral.ParseDecimal(s)
	if err != nil || strings.HasPrefix(s, "-") {
		u := &neutral.Usage{}
		q, _ := json.Marshal(v)
		u.AddUnread(BillableUnitsHeader, q, neutral.CountIn(neutral.UsageUnits, Meter))
		return u
	}
	return &neutral.Usage{Units: map[string]neutral.Decimal{Meter: n}}
}

// WriteUsage sets the billable units header from usage; a header that came as no number (Unread) is
// written again as it came.
func WriteUsage(w *wire.Response, u *neutral.Usage) {
	if u == nil {
		return
	}
	if u.States(neutral.CountIn(neutral.UsageUnits, Meter)) {
		if n := u.Units[Meter]; n.Sign() >= 0 { // never a negative number of units
			w.Headers.Set(BillableUnitsHeader, string(n))
		}
		return
	}
	if !u.Unstated(neutral.CountIn(neutral.UsageUnits, Meter)) {
		return
	}
	for _, c := range u.Unread {
		var v string
		if c.Name == BillableUnitsHeader && json.Unmarshal(c.Value, &v) == nil {
			w.Headers.Set(BillableUnitsHeader, v)
		}
	}
}

// ---------------------------------------------------------------- files

// ReadFile reads a fal file object ({url, content_type, file_name, file_size, ...}); what it does not map
// stays in x.
func ReadFile(dialectName string, raw json.RawMessage, x *neutral.Extra) (neutral.Media, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Media{}, err
	}
	m := dataurl.Parse(o.String("url"))
	if ct, ok := o.TakeRaw("content_type"); ok {
		var s string
		if m.Data != nil || json.Unmarshal(ct, &s) != nil || s == "" {
			x.Set(dialectName, "content_type", ct)
		} else {
			m.MIMEType = s
		}
	}
	if fn, ok := o.TakeRaw("file_name"); ok {
		var s string
		if json.Unmarshal(fn, &s) != nil || s == "" {
			x.Set(dialectName, "file_name", fn)
		} else {
			m.Filename = s
		}
	}
	mediawire.Keep(x, dialectName, o.Rest())
	return m, nil
}

// WriteFile writes media as a fal file object.
func WriteFile(dialectName string, m neutral.Media, x neutral.Extra) json.RawMessage {
	var b wirejson.Builder
	b.Set("url", dataurl.Of(m))
	if m.Data == nil && m.MIMEType != "" {
		b.Set("content_type", m.MIMEType)
	}
	if m.Filename != "" {
		b.Set("file_name", m.Filename)
	}
	b.Merge(mediawire.Wire(x, dialectName))
	return b.Bytes()
}

// ---------------------------------------------------------------- errors

// DecodeError reads an error answer: {"detail": "...", "error_type"} (the X-Fal-Error-Type header the
// same), {"detail": [{"loc", "msg", "type"}]} (an input error, 422), {"detail", "type"}, {"status":
// "NOT_FOUND"} or {"error": "..."} (a submit's query parameter). An input error's first type is the Code,
// and names the reason where the Model Errors page documents one (modelReasons; a
// content_policy_violation's categories are the Category).
func DecodeError(dialectName string, w *wire.Response) *neutral.Error {
	e := &neutral.Error{Status: w.Status, Origin: dialectName, Kind: wire.KindOfStatus(w.Status)}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		e.Message = string(w.Body)
		return e
	}
	if raw, ok := o.TakeRaw("detail"); ok {
		var s string
		var items []struct {
			Loc        []any    `json:"loc"`
			Msg        string   `json:"msg"`
			Type       string   `json:"type"`
			Categories []string `json:"categories"`
		}
		switch {
		case json.Unmarshal(raw, &s) == nil:
			e.Message = s
		case json.Unmarshal(raw, &items) == nil && len(items) > 0:
			e.Message, e.Code = items[0].Msg, items[0].Type
			if e.Reason = modelReasons[e.Code]; e.Reason == neutral.ReasonModeration {
				e.Category = strings.Join(items[0].Categories, ",")
			}
			var loc []string
			for _, l := range items[0].Loc {
				if s := fmt.Sprint(l); s != "body" {
					loc = append(loc, s)
				}
			}
			e.Param = strings.Join(loc, ".")
			e.Extra.Set(dialectName, "detail", raw)
		default:
			e.Extra.Set(dialectName, "detail", raw)
		}
	}
	switch {
	case o["error_type"] != nil:
		e.Type = o.String("error_type")
	case o["type"] != nil:
		e.Type = o.String("type")
		mediawire.SetMark(&e.Extra, dialectName, "type", "type")
	default:
		e.Type = w.Headers.Get("X-Fal-Error-Type")
		if e.Type != "" {
			mediawire.SetMark(&e.Extra, dialectName, "type", "header")
		}
	}
	if st := o.String("status"); st != "" {
		e.Code = st
		if e.Message == "" {
			e.Message = st
		}
		mediawire.SetMark(&e.Extra, dialectName, "shape", "status")
	}
	if msg := o.String("error"); msg != "" {
		e.Message = msg
		mediawire.SetMark(&e.Extra, dialectName, "shape", "error")
	}
	if k, ok := errorKinds[e.Type]; ok && (e.Kind == neutral.ErrOther || e.Kind == "") {
		e.Kind = k
	}
	if e.Kind == "" {
		e.Kind = neutral.ErrOther
	}
	mediawire.Keep(&e.Extra, dialectName, o.Rest())
	return e
}

// modelReasons are the Model Error types (an input error's detail[].type) that name a reason.
var modelReasons = map[string]neutral.ErrorReason{
	"content_policy_violation": neutral.ReasonModeration,
	"file_download_error":      neutral.ReasonMediaFetch,
	"unsupported_image_format": neutral.ReasonUnsupportedInput,
	"unsupported_audio_format": neutral.ReasonUnsupportedInput,
	"unsupported_video_format": neutral.ReasonUnsupportedInput,
}

var errorStatuses = map[neutral.ErrorKind]int{
	neutral.ErrInvalidRequest: 422, neutral.ErrAuthentication: 401, neutral.ErrPermission: 403,
	neutral.ErrNotFound: 404, neutral.ErrTooLarge: 413, neutral.ErrRateLimit: 429, neutral.ErrServer: 500,
	neutral.ErrOverloaded: 503, neutral.ErrTimeout: 504, neutral.ErrPayment: 403,
}

// EncodeError writes an error in the shape it came in, else {"detail": message}.
func EncodeError(dialectName string, e *neutral.Error) *wire.Response {
	status := e.Status
	if status == 0 || e.Origin != dialectName {
		if status = errorStatuses[e.Kind]; status == 0 {
			status = 500
		}
	}
	var b wirejson.Builder
	own := e.Origin == dialectName
	var x neutral.Extra
	if own {
		x = e.Extra
	}
	switch mediawire.Mark(x, dialectName, "shape") {
	case "status":
		b.Set("status", e.Code)
	case "error":
		b.Set("request_id", nil)
		b.Set("error", e.Message)
	default:
		if _, ok := x.Of(dialectName)["detail"]; !ok {
			b.Set("detail", e.Message)
		}
		if own && e.Type != "" {
			switch mediawire.Mark(x, dialectName, "type") {
			case "type":
				b.Set("type", e.Type)
			case "header":
			default:
				b.Set("error_type", e.Type)
			}
		}
	}
	b.Merge(mediawire.Wire(x, dialectName))
	w := wire.JSONError(status, b.Bytes())
	if own && e.Type != "" && mediawire.Mark(x, dialectName, "type") == "header" {
		w.Headers.Set("X-Fal-Error-Type", e.Type)
	}
	return w
}

// ---------------------------------------------------------------- cancel

// DecodeCancelled reads {"status": "OK"} (removed from the queue: cancelled) or
// {"status": "CANCELLATION_REQUESTED"} (202: the runner was signalled; the app decides how it stops).
func DecodeCancelled(dialectName string, w *wire.Response) (*neutral.Cancellation, error) {
	if w.Status >= 400 {
		return nil, DecodeError(dialectName, w)
	}
	c := &neutral.Cancellation{Origin: dialectName}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s cancel: %w", dialectName, err)
	}
	st := o.String("status")
	if st == "OK" {
		c.Done = neutral.CancelCancelled
	} else if st != "" {
		c.Extra.Set(dialectName, "status", mediawire.JSON(st))
	}
	mediawire.Keep(&c.Extra, dialectName, o.Rest())
	return c, nil
}

func EncodeCancelled(dialectName string, c *neutral.Cancellation) *wire.Response {
	var b wirejson.Builder
	var x map[string]json.RawMessage
	if c.Origin == dialectName {
		x = mediawire.Wire(c.Extra, dialectName)
	}
	if _, ok := x["status"]; !ok {
		b.Set("status", "OK")
	}
	b.Merge(x)
	w := wire.JSONResponse(b.Bytes())
	var st string
	_ = json.Unmarshal(x["status"], &st)
	if st == "CANCELLATION_REQUESTED" {
		w.Status = http.StatusAccepted
	}
	return w
}

// ---------------------------------------------------------------- input fields

// Field picks the input field a value goes in: the field it came in (kept in the input's Extra by the
// decoder), else among the candidates the first the catalog model's parameters name, else, where the
// model states parameters but none of the candidates, none (the endpoint does not take it), else the
// first candidate (the commonest spelling in fal's endpoint schemas).
func Field(dialectName string, m *catalog.Model, x neutral.Extra, candidates ...string) string {
	if _, ok := x.Of(dialectName)["@field"]; ok {
		if f := mediawire.Mark(x, dialectName, "field"); f != "" {
			return f
		}
	}
	if m == nil || len(m.Parameters) == 0 {
		return candidates[0]
	}
	for _, c := range candidates {
		if Param(m, c) != nil {
			return c
		}
	}
	return ""
}

// Param returns the model's parameter of that name; nil when it has none.
func Param(m *catalog.Model, name string) *catalog.Parameter {
	if m == nil {
		return nil
	}
	for i := range m.Parameters {
		if m.Parameters[i].Name == name {
			return &m.Parameters[i]
		}
	}
	return nil
}

// IsList reports whether a field takes a list of URLs.
func IsList(field string) bool { return strings.HasSuffix(field, "_urls") }

// TakeURLs removes a URL field (a string or a list of strings) and returns its URLs.
func TakeURLs(o wirejson.Object, field string) ([]string, error) {
	raw, ok := o.TakeRaw(field)
	if !ok || string(raw) == "null" {
		return nil, nil
	}
	if IsList(field) {
		var l []string
		if err := json.Unmarshal(raw, &l); err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		return l, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", field, err)
	}
	return []string{s}, nil
}

// Input is a media input decoded from field, which its Extra remembers.
func Input(dialectName, field string, role neutral.MediaRole, kind, u string) neutral.MediaInput {
	in := neutral.MediaInput{Role: role, Kind: kind, Media: dataurl.Parse(u)}
	mediawire.SetMark(&in.Extra, dialectName, "field", field)
	return in
}

// URLs collects inputs by field: a list field gathers every input sent to it, a single one the first (the
// codecs' checks report the rest).
type URLs struct {
	order  []string
	values map[string][]string
}

func (u *URLs) Add(field string, in neutral.MediaInput) {
	if u.values == nil {
		u.values = map[string][]string{}
	}
	if _, ok := u.values[field]; !ok {
		u.order = append(u.order, field)
	}
	u.values[field] = append(u.values[field], dataurl.Of(in.Media))
}

// Has reports whether a single field already holds a value.
func (u *URLs) Has(field string) bool { return !IsList(field) && len(u.values[field]) > 0 }

// Write sets the fields on b.
func (u *URLs) Write(b *wirejson.Builder) {
	for _, f := range u.order {
		if IsList(f) {
			b.Set(f, u.values[f])
		} else {
			b.Set(f, u.values[f][0])
		}
	}
}
