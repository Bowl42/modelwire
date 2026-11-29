// Package zpwire holds what the Zhipu codecs share: the error body {"error": {"code", "message"}} with
// Zhipu's business codes, and the asynchronous tasks polled at GET /async-result/{id}.
//
// Sources (checked 2026-11-18): https://docs.bigmodel.cn/cn/api/api-code (error codes and their HTTP
// statuses) and https://docs.bigmodel.cn/api-reference/模型-api/查询异步结果 (task_status), with the
// OpenAPI document behind the reference, https://docs.bigmodel.cn/openapi/openapi.json. The rate-limit
// sources re-checked 2026-11-20 against https://docs.bigmodel.cn/cn/api/api-code; a failed image or video
// task reports only task_status FAIL, without a code, so it has no reason.
package zpwire

import (
	"encoding/json"
	"net/http"
	"strings"

	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/neutral"
)

// PollPrefix is the path of the task poll, before the id; relative to the base URL
// https://open.bigmodel.cn/api/paas/v4 (https://api.z.ai/api/paas/v4).
const PollPrefix = "async-result/"

// kinds maps business codes to kinds where the HTTP status alone misleads (an unpaid account answers
// 429, as a rate limit does).
var kinds = map[string]neutral.ErrorKind{
	"1000": neutral.ErrAuthentication, "1001": neutral.ErrAuthentication, "1003": neutral.ErrAuthentication,
	"1005": neutral.ErrAuthentication, "1113": neutral.ErrPayment, "1200": neutral.ErrServer,
	"1210": neutral.ErrInvalidRequest, "1211": neutral.ErrNotFound, "1212": neutral.ErrInvalidRequest,
	"1213": neutral.ErrInvalidRequest, "1214": neutral.ErrInvalidRequest, "1215": neutral.ErrInvalidRequest,
	"1220": neutral.ErrPermission, "1221": neutral.ErrNotFound, "1222": neutral.ErrNotFound,
	"1230": neutral.ErrServer, "1234": neutral.ErrServer, "1261": neutral.ErrTooLarge,
	"1301": neutral.ErrInvalidRequest, "1302": neutral.ErrRateLimit, "1305": neutral.ErrOverloaded,
	"1308": neutral.ErrRateLimit, "1309": neutral.ErrPermission, "1310": neutral.ErrRateLimit,
	"1311": neutral.ErrPermission, "1313": neutral.ErrRateLimit, "1314": neutral.ErrPermission,
	"1315": neutral.ErrPermission, "1316": neutral.ErrRateLimit, "1317": neutral.ErrRateLimit,
	"1318": neutral.ErrRateLimit, "1319": neutral.ErrRateLimit, "1320": neutral.ErrRateLimit,
	"1321": neutral.ErrRateLimit,
}

// reasons are the business codes whose message gives a cause finer than a kind: the account in arrears
// (1113), the prompt too long (1261), unsafe or sensitive content (1301), and a usage limit reached until
// it resets (1308, 1310, 1316 to 1321).
var reasons = map[string]neutral.ErrorReason{
	"1113": neutral.ReasonInsufficientBalance, "1261": neutral.ReasonContextLength, "1301": neutral.ReasonModeration,
	"1308": neutral.ReasonQuotaExhausted, "1310": neutral.ReasonQuotaExhausted, "1316": neutral.ReasonQuotaExhausted,
	"1317": neutral.ReasonQuotaExhausted, "1318": neutral.ReasonQuotaExhausted, "1319": neutral.ReasonQuotaExhausted,
	"1320": neutral.ReasonQuotaExhausted, "1321": neutral.ReasonQuotaExhausted,
}

// sources are the rate-limit codes the table says are the account's own: 1302 (the account reached its
// rate limit) and 1313 (the account's request rate limited under the fair-use policy).
var sources = map[string]neutral.RateLimitSource{"1302": neutral.RateLimitAccount, "1313": neutral.RateLimitAccount}

// codes is the business code written for an error of another origin, by kind, with its HTTP status.
var codes = map[neutral.ErrorKind]struct {
	code   string
	status int
}{
	neutral.ErrInvalidRequest: {"1210", 400}, neutral.ErrAuthentication: {"1000", 401},
	neutral.ErrPayment: {"1113", 429}, neutral.ErrPermission: {"1220", 403}, neutral.ErrNotFound: {"1211", 400}, neutral.ErrTooLarge: {"1261", 400},
	neutral.ErrRateLimit: {"1302", 429}, neutral.ErrOverloaded: {"1305", 429}, neutral.ErrServer: {"1200", 500},
	neutral.ErrTimeout: {"1234", 500}, neutral.ErrOther: {"1200", 500},
}

// Decode reads an error response, {"error": {"code", "message"}}; some endpoints (the assistant API)
// put code and message at the top level. Anything else becomes the message.
func Decode(origin string, status int, body []byte) *neutral.Error {
	e := &neutral.Error{Status: status, Origin: origin}
	var w struct {
		Error *struct {
			Code    json.RawMessage `json:"code"`
			Message string          `json:"message"`
		} `json:"error"`
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
	}
	switch {
	case json.Unmarshal(body, &w) != nil:
		e.Message = string(body)
	case w.Error != nil:
		e.Code, e.Message = code(w.Error.Code), w.Error.Message
		var raw struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(body, &raw)
		wire.KeepMembers(e, raw.Error, "", "code", "message")
		wire.KeepMembers(e, body, wire.BodyMember, "error")
	case w.Message != "" || len(w.Code) > 0:
		e.Code, e.Message = code(w.Code), w.Message
	default:
		e.Message = string(body)
	}
	e.Kind = KindOf(status, e.Code)
	e.Reason, e.RateLimitSource = reasons[e.Code], sources[e.Code]
	return e
}

// KindOf classifies an error by its business code, else its HTTP status.
func KindOf(status int, code string) neutral.ErrorKind {
	if k, ok := kinds[code]; ok {
		return k
	}
	return wire.KindOfStatus(status)
}

func code(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// Encode writes {"error": {"code", "message"}} with the error's own code and status when it came from
// origin, else its kind's.
func Encode(origin string, e *neutral.Error) *wire.Response {
	c := codes[e.Kind]
	if c.code == "" {
		c = codes[neutral.ErrOther]
	}
	if e.Origin == origin {
		if e.Code != "" {
			c.code = e.Code
		}
		if e.Status != 0 {
			c.status = e.Status
		}
	}
	obj := wire.Merge(map[string]any{"code": c.code, "message": e.Message}, wire.KeptMembers(e, origin, ""))
	b, _ := json.Marshal(wire.Merge(map[string]any{"error": obj}, wire.KeptMembers(e, origin, wire.BodyMember)))
	return wire.JSONError(c.status, b)
}

// Statuses maps task_status to job states.
var Statuses = map[string]neutral.JobStatus{"PROCESSING": neutral.JobRunning, "SUCCESS": neutral.JobCompleted,
	"FAIL": neutral.JobFailed}

// WireStatus is the task_status of a job: its own word when that is a task_status of the same state,
// else its state's.
func WireStatus(j *neutral.Job) string {
	if st, ok := Statuses[j.Detail]; ok && st == j.Status {
		return j.Detail
	}
	switch j.Status {
	case neutral.JobCompleted:
		return "SUCCESS"
	case neutral.JobFailed, neutral.JobCancelled, neutral.JobExpired:
		return "FAIL"
	}
	return "PROCESSING"
}

// JobOf reads a task's id and task_status; nil when the body has no task_status.
func JobOf(id, status string) *neutral.Job {
	if status == "" {
		return nil
	}
	return &neutral.Job{ID: id, Status: Statuses[status], Detail: status}
}

// EncodePoll is the poll of a task.
func EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: PollPrefix + id}
}

// DecodePoll reads the task id of a poll.
func DecodePoll(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), PollPrefix)
	if !ok || w.Method != http.MethodGet || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// JSONRequest is a POST of a JSON body.
func JSONRequest(path string, body []byte) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodPost, Path: path,
		Headers: wire.JSONHeader(), Body: ibody.Bytes(body)}
}

// Model reads the model a JSON request names, for Peek.
func Model(body []byte) (string, error) {
	var x struct {
		Model string `json:"model"`
	}
	err := json.Unmarshal(body, &x)
	return x.Model, err
}
