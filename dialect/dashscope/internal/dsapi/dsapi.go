// Package dsapi holds what the DashScope codecs share: the error body, the headers that turn on server-sent
// events and asynchronous tasks, the server-sent event framing, and the task API (GET /api/v1/tasks/{id}).
//
// The base URL of the native APIs is the host alone, as Model Studio documents it for HTTP calls
// (https://dashscope.aliyuncs.com, https://dashscope-intl.aliyuncs.com, or a workspace host such as
// https://{workspace}.cn-beijing.maas.aliyuncs.com); the codecs' paths carry the API's own prefix (api/v1/...,
// api-ws/v1/..., compatible-api/v1/...).
//
// Read from Alibaba Cloud Model Studio's pages (checked 2026-11-18):
//   - https://help.aliyun.com/zh/model-studio/error-code (error body {"request_id", "code", "message"};
//     codes and HTTP statuses; the reasons and rate-limit sources of codes checked 2026-11-20)
//   - https://help.aliyun.com/zh/model-studio/rate-limit (checked 2026-11-20: rate limits count per main
//     account)
//   - https://help.aliyun.com/zh/model-studio/qwen-api-via-dashscope (X-DashScope-SSE: enable; the stream's
//     id, event and :HTTP_STATUS lines)
//   - https://help.aliyun.com/zh/model-studio/video-generation (X-DashScope-Async: enable; task_id and
//     task_status: PENDING, RUNNING, SUCCEEDED, FAILED, CANCELED, UNKNOWN)
//   - https://help.aliyun.com/zh/model-studio/videoretalk-api (task_status PRE-PROCESSING and
//     POST-PROCESSING, both running)
package dsapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Headers that switch DashScope endpoints into their streaming and asynchronous forms.
const (
	SSEHeader   = "X-Dashscope-Sse"
	AsyncHeader = "X-Dashscope-Async"
	Enable      = "enable"
)

// TasksPrefix is the path of the task API; a task is polled with GET TasksPrefix + id.
const TasksPrefix = "api/v1/tasks/"

// EncodePoll is the request that reads a task.
func EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: TasksPrefix + id}
}

// DecodePoll reads the task id of a poll request; ok is false when w is not one.
func DecodePoll(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), TasksPrefix)
	if !ok || w.Method != http.MethodGet || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// Statuses maps task_status to the neutral job status.
var Statuses = map[string]neutral.JobStatus{"PENDING": neutral.JobPending, "RUNNING": neutral.JobRunning,
	"SUCCEEDED": neutral.JobCompleted, "FAILED": neutral.JobFailed, "CANCELED": neutral.JobCancelled,
	"UNKNOWN": neutral.JobExpired, "PRE-PROCESSING": neutral.JobRunning, "POST-PROCESSING": neutral.JobRunning}

// WireStatuses maps a neutral job status to task_status.
var WireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "PENDING", neutral.JobRunning: "RUNNING",
	neutral.JobCompleted: "SUCCEEDED", neutral.JobFailed: "FAILED", neutral.JobCancelled: "CANCELED",
	neutral.JobExpired: "UNKNOWN"}

// kinds classifies DashScope error codes where the status does not tell.
var kinds = map[string]neutral.ErrorKind{
	"InvalidParameter": neutral.ErrInvalidRequest, "InvalidApiKey": neutral.ErrAuthentication,
	"AccessDenied": neutral.ErrPermission, "ModelNotFound": neutral.ErrNotFound, "NotFound": neutral.ErrNotFound,
	"Throttling": neutral.ErrRateLimit, "Throttling.RateQuota": neutral.ErrRateLimit,
	"Throttling.AllocationQuota": neutral.ErrRateLimit, "Throttling.BurstRate": neutral.ErrRateLimit,
	"InternalError": neutral.ErrServer, "ServiceUnavailable": neutral.ErrOverloaded,
	"RequestTimeOut": neutral.ErrTimeout, "DataInspectionFailed": neutral.ErrInvalidRequest,
	"Arrearage": neutral.ErrPayment,
}

// reasons are the codes the error-code page gives a cause finer than a kind: an account in arrears or a
// bill overdue (Arrearage, AccountOverdue, PrepaidBillOverdue, PostpaidBillOverdue), content the
// inspection or a custom rule refused (DataInspectionFailed, data_inspection_failed, IPInfringementSuspect,
// CustomRoleBlocked), media the API could not download (InvalidFile.DownloadFailed,
// BadRequest.InputDownloadFailed, InvalidURL.ConnectionRefused, InvalidURL.Timeout, FileDownloadFailed,
// FileDownloadTimeout, GatewayTimeout.InputDownload, and InvalidParameter.DataInspection: the media timed
// out downloading for the inspection), a file or image format the model does not take (InvalidFile.Format,
// InvalidImageFormat, InvalidImage.FileFormat, BadRequest.UnsupportedFileFormat), and a quota used up
// (BudgetLimitExceeded; AllocationQuota.FreeTierOnly, the free tier used up). Throttling.AllocationQuota
// and insufficient_quota have none: the page lists them for a token rate limit, batch capacity, a used-up
// free quota and a voice count alike.
var reasons = map[string]neutral.ErrorReason{
	"Arrearage": neutral.ReasonInsufficientBalance, "AccountOverdue": neutral.ReasonInsufficientBalance,
	"PrepaidBillOverdue": neutral.ReasonInsufficientBalance, "PostpaidBillOverdue": neutral.ReasonInsufficientBalance,
	"DataInspectionFailed": neutral.ReasonModeration, "data_inspection_failed": neutral.ReasonModeration,
	"IPInfringementSuspect": neutral.ReasonModeration, "CustomRoleBlocked": neutral.ReasonModeration,
	"InvalidFile.DownloadFailed": neutral.ReasonMediaFetch, "BadRequest.InputDownloadFailed": neutral.ReasonMediaFetch,
	"InvalidURL.ConnectionRefused": neutral.ReasonMediaFetch, "InvalidURL.Timeout": neutral.ReasonMediaFetch,
	"FileDownloadFailed": neutral.ReasonMediaFetch, "FileDownloadTimeout": neutral.ReasonMediaFetch,
	"GatewayTimeout.InputDownload": neutral.ReasonMediaFetch, "InvalidParameter.DataInspection": neutral.ReasonMediaFetch,
	"InvalidFile.Format": neutral.ReasonUnsupportedInput, "InvalidImageFormat": neutral.ReasonUnsupportedInput,
	"InvalidImage.FileFormat": neutral.ReasonUnsupportedInput, "BadRequest.UnsupportedFileFormat": neutral.ReasonUnsupportedInput,
	"BudgetLimitExceeded": neutral.ReasonQuotaExhausted, "AllocationQuota.FreeTierOnly": neutral.ReasonQuotaExhausted,
}

// sources are the rate-limit codes that say whose limit ran out: Throttling.RateQuota and its listed
// aliases (LimitRequests, limit_requests, ResourceExhausted) are a request rate, which
// https://help.aliyun.com/zh/model-studio/rate-limit counts per main account.
var sources = map[string]neutral.RateLimitSource{
	"Throttling.RateQuota": neutral.RateLimitAccount, "LimitRequests": neutral.RateLimitAccount,
	"limit_requests": neutral.RateLimitAccount, "ResourceExhausted": neutral.RateLimitAccount,
}

// byCode sets the reason and rate-limit source a code names; false when it names neither.
func byCode(e *neutral.Error, code string) bool {
	r, ok := reasons[code]
	if ok {
		e.Reason = r
		if r == neutral.ReasonInsufficientBalance {
			e.Kind = neutral.ErrPayment
		}
		if r == neutral.ReasonModeration && (code == "IPInfringementSuspect" || code == "CustomRoleBlocked") {
			e.Category = code
		}
	}
	s, found := sources[code]
	if found {
		e.RateLimitSource = s
	}
	return ok || found
}

// Classify sets an error's kind from its status, else its code (InternalError.Timeout counts by its
// first segment).
func Classify(e *neutral.Error) *neutral.Error {
	if e.Status != 0 {
		e.Kind = wire.KindOfStatus(e.Status)
	}
	if e.Kind == "" || e.Kind == neutral.ErrOther {
		k, ok := kinds[e.Code]
		if !ok {
			first, _, _ := strings.Cut(e.Code, ".")
			k, ok = kinds[first]
		}
		if ok {
			e.Kind = k
		}
	}
	if e.Kind == "" {
		e.Kind = neutral.ErrOther
	}
	byCode(e, e.Code)
	return e
}

// DecodeError reads {"request_id", "code", "message"}; a body of the OpenAI shape (the compatible
// endpoints) reads too. The request id is the error's Type: DashScope has no error types, and the id is
// what support asks for.
func DecodeError(origin string, w *wire.Response) *neutral.Error {
	var b struct {
		RequestID string          `json:"request_id"`
		Code      json.RawMessage `json:"code"`
		Message   string          `json:"message"`
		Error     json.RawMessage `json:"error"`
	}
	if json.Unmarshal(w.Body, &b) != nil || len(b.Error) > 0 {
		e := apierror.DecodeResponse(origin, w)
		if e.Reason == "" && e.RateLimitSource == "" {
			// the compatible endpoints send DashScope's codes in the OpenAI shape (code Arrearage, ...)
			if !byCode(e, e.Code) {
				byCode(e, e.Type)
			}
		}
		return e
	}
	e := &neutral.Error{Status: w.Status, Message: b.Message, Code: codeString(b.Code), Origin: origin}
	if b.RequestID != "" {
		e.Type = b.RequestID
	}
	if e.Message == "" && e.Code == "" {
		e.Message = string(w.Body)
	} else {
		wire.KeepMembers(e, w.Body, "", "request_id", "code", "message")
	}
	e = Classify(e)
	e.RetryAfter = wire.RetryAfter(w.Headers)
	return e
}

func codeString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.Trim(string(raw), `"`)
}

// codes are the codes written for errors of other dialects.
var codes = map[neutral.ErrorKind]string{
	neutral.ErrInvalidRequest: "InvalidParameter", neutral.ErrAuthentication: "InvalidApiKey",
	neutral.ErrPermission: "AccessDenied", neutral.ErrNotFound: "NotFound", neutral.ErrTooLarge: "InvalidParameter",
	neutral.ErrRateLimit: "Throttling", neutral.ErrOverloaded: "ServiceUnavailable", neutral.ErrServer: "InternalError",
	neutral.ErrTimeout: "RequestTimeOut", neutral.ErrOther: "InternalError",
	neutral.ErrPayment: "Arrearage",
}

// CodeOf is the error code written for an error of a kind from another dialect.
func CodeOf(k neutral.ErrorKind) string {
	if c := codes[k]; c != "" {
		return c
	}
	return "InternalError"
}

// EncodeError writes {"request_id", "code", "message"}: the error's own code and request id when it came
// from origin, else the code of its kind.
func EncodeError(origin string, e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Status(origin, e), ErrorBody(origin, e))
}

// ErrorBody is the error object EncodeError writes (and a failed stream's error event carries).
func ErrorBody(origin string, e *neutral.Error) []byte {
	var b wirejson.Builder
	code := codes[e.Kind]
	if e.Origin == origin {
		if e.Type != "" {
			b.Set("request_id", e.Type)
		}
		if e.Code != "" {
			code = e.Code
		}
	}
	if code == "" {
		code = "InternalError"
	}
	b.Set("code", code)
	b.Set("message", e.Message)
	b.Merge(wire.KeptMembers(e, origin, ""))
	return b.Bytes()
}

// JobError reads a failed task's output code and message; nil when there is neither.
func JobError(origin string, code, message string) *neutral.Error {
	if code == "" && message == "" {
		return nil
	}
	return Classify(&neutral.Error{Code: code, Message: message, Origin: origin})
}

// ---------------------------------------------------------------- server-sent events

// Writer writes DashScope's events: "id:N", "event:result" (or error), ":HTTP_STATUS/200" and the data,
// as the API frames them.
type Writer struct {
	w  io.Writer
	id int
}

func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// Write writes one event with the HTTP status it reports.
func (s *Writer) Write(event string, status int, data []byte) error {
	s.id++
	var b strings.Builder
	fmt.Fprintf(&b, "id:%d\nevent:%s\n:HTTP_STATUS/%d\n", s.id, event, status)
	for _, l := range strings.Split(string(data), "\n") {
		b.WriteString("data:" + l + "\n")
	}
	b.WriteString("\n")
	_, err := io.WriteString(s.w, b.String())
	return err
}

// Comment writes a comment line (a heartbeat).
func (s *Writer) Comment(text string) error {
	_, err := io.WriteString(s.w, ":"+text+"\n\n")
	return err
}

// ErrorEvent is the name of a failed stream's last event.
const ErrorEvent = "error"

// StreamError reads an error event's data.
func StreamError(origin string, data []byte) *neutral.Error {
	return DecodeError(origin, &wire.Response{Body: data})
}
