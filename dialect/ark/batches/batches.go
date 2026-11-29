// Package batches holds the codecs of Volcano Engine Ark's batch inference job APIs, both in the PascalCase
// shape of Volcano Engine's OpenAPI ({"ResponseMetadata", "Result"}; errors as ResponseMetadata.Error,
// {"Code", "CodeN", "Message"}):
//
//   - ark.batch_jobs (codec): POST batches on the inference base (https://ark.cn-beijing.volces.com/api/v3),
//     authenticated with an API key, creates a job. Read from
//     https://docs.volcengine.com/docs/zh/ark/create-batch-inference-job-api-v3.md and
//     https://docs.volcengine.com/docs/zh/ark/batch-inference.md.
//   - ark.batch_job_actions (actionsCodec): the control-plane OpenAPI Actions CreateBatchInferenceJob,
//     GetBatchInferenceJob, ListBatchInferenceJobs, UpdateBatchInferenceJob, StopBatchInferenceJob,
//     ResumeBatchInferenceJob and DeleteBatchInferenceJob (Version 2024-01-01), POST
//     ?Action=...&Version=... with a JSON body on https://ark.cn-beijing.volcengineapi.com (BytePlus:
//     https://ark.ap-southeast-1.byteplusapi.com, which documents every Action but Resume), signed with an
//     access key (auth.Volcengine, service ark). Read from https://docs.volcengine.com/docs/zh/ark/
//     {create-batch-inference-job-api, get-batch-inference-job-api, list-batch-inference-jobs-api,
//     update-batch-inference-job-api, stop-batch-inference-job-api, resume-batch-inference-job-api,
//     delete-batch-inference-job-api}.md and https://docs.byteplus.com/docs/en/modelark/ (the same pages).
//
// All pages checked 2026-11-18. Errors: https://www.volcengine.com/docs/6369/80336 (structure) and
// https://www.volcengine.com/docs/6369/68677 (common codes).
//
// The neutral form: Model is the foundation model's Name and ModelVersion joined with "-"
// (doubao-seed-2-1-pro-260915, the model id), or a CustomModelId ("@model" "custom"), or a Name sent
// without a version ("@model" "name"); a FoundationModel's ConfigurationId and ModelId stay in
// "@foundation_model". Input, Output and Errors are tos://bucket/key URLs (the form Ark's Files API takes
// TOS objects in). Tags are Metadata, their order in "@tags". A job's Status.Phase is its status (Detail
// the phase), the Message of a failed one its error; times are Unix seconds (an RFC 3339 text that would
// not be written back the same stays in Extra). ProjectName, DryRun and other fields stay in Extra under
// the dialect's name; so does an answer's ResponseMetadata.
package batches

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Paths are relative to the base URL Ark documents for its SDKs, https://ark.cn-beijing.volces.com/api/v3
// (BytePlus: https://ark.ap-southeast.bytepluses.com/api/v3).
const (
	Name = "ark.batch_jobs"
	Path = "batches"
)

// Version is the OpenAPI version the Actions take and answers name.
const Version = "2024-01-01"

// Jobs is the Ark batch jobs API (ark.batch_jobs).
var Jobs = apis.New[neutral.BatchRequest, neutral.BatchResponse, dialect.NoEvent](codec{})

// codec is the ark.batch_jobs codec.
type codec struct{}

var _ wire.BatchCodec = codec{}

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// CheckRequest reports what keeps a request from being sent as it is to the batch jobs API: an operation
// other than create, what a create requires and lacks or has no place for, and what other dialects keep in
// Extra.
func (codec) CheckRequest(r *neutral.BatchRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Operation != neutral.OpCreate {
		d.Add(wire.Issue{Code: "operation_unsupported", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("only create is served under the API key (POST %s); %s is an Action of %s", Path, r.Operation, ActionsName)})
		return
	}
	checkCreate(d, Name, r)
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.BatchRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Operation != neutral.OpCreate {
		return nil, fmt.Errorf("%s: only create is served under the API key (POST %s); %s is an Action of %s", Name, Path, r.Operation, ActionsName)
	}
	b, err := encodeCreate(Name, r)
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.BatchRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != "" && p != Path {
		return nil, fmt.Errorf("%s: not a batch job path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	return decodeCreate(Name, o)
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	r, err := codec{}.DecodeRequest(w)
	if err != nil {
		return wire.Peek{}, err
	}
	return wire.Peek{Model: r.Model}, nil
}

// DecodeResponse reads {"ResponseMetadata", "Result": {"Id"}}: the job, created and not yet run.
func (codec) DecodeResponse(w *wire.Response) (*neutral.BatchResponse, error) {
	o, res, err := envelope(Name, w)
	if err != nil {
		return nil, err
	}
	r := &neutral.BatchResponse{Operation: neutral.OpCreate, Origin: Name}
	b := neutral.Batch{Job: neutral.Job{ID: res.String("Id")}}
	mediawire.Keep(&b.Extra, Name, res.Rest())
	r.Batches = []neutral.Batch{b}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) EncodeResponse(r *neutral.BatchResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if len(r.Batches) != 1 {
		return nil, fmt.Errorf("%s: a create answers with one job, not %d", Name, len(r.Batches))
	}
	var res wirejson.Builder
	res.Set("Id", r.Batches[0].ID)
	res.Merge(mediawire.Wire(r.Batches[0].Extra, Name))
	return answer(Name, map[string]string{"Version": "restful", "Service": "ark"}, r.Extra, res.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return decodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return encodeError(Name, e) }

// envelope reads {"ResponseMetadata", "Result"}: an error in the metadata fails the call even with a 200.
func envelope(d string, w *wire.Response) (wirejson.Object, wirejson.Object, error) {
	if w.Status >= 400 {
		return nil, nil, decodeError(d, w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("%s response: %w", d, err)
	}
	if raw, ok := o["ResponseMetadata"]; ok {
		if e := metadataError(d, raw, w.Status); e != nil {
			return nil, nil, e
		}
	}
	raw, ok := o.TakeRaw("Result")
	if !ok {
		return nil, nil, fmt.Errorf("%s response: no Result", d)
	}
	res, err := wirejson.Parse(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: Result: %w", d, err)
	}
	return o, res, nil
}

// answer writes {"ResponseMetadata", "Result"}: the metadata as it came, else md.
func answer(d string, md map[string]string, x neutral.Extra, result []byte) *wire.Response {
	var b wirejson.Builder
	extra := mediawire.Wire(x, d)
	if v, ok := extra["ResponseMetadata"]; ok {
		b.Set("ResponseMetadata", v)
	} else {
		b.Set("ResponseMetadata", md)
	}
	b.Set("Result", json.RawMessage(result))
	b.Merge(extra)
	return wire.JSONResponse(b.Bytes())
}

// metadataError reads ResponseMetadata.Error; nil when there is none.
func metadataError(d string, raw json.RawMessage, status int) *neutral.Error {
	var md struct {
		RequestId string
		Error     *struct {
			Code    string
			CodeN   json.Number
			Message string
		}
	}
	if json.Unmarshal(raw, &md) != nil || md.Error == nil {
		return nil
	}
	e := &neutral.Error{Status: status, Code: md.Error.Code, Message: md.Error.Message, Type: md.Error.CodeN.String(), Origin: d}
	if status != 0 && status < 400 {
		e.Status = 0
	}
	if e.Status != 0 {
		e.Kind = wire.KindOfStatus(e.Status)
	}
	if e.Kind == "" || e.Kind == neutral.ErrOther {
		e.Kind = kindOfCode(e.Code)
	}
	return e
}

// kindOfCode classifies the OpenAPI's common error codes (https://www.volcengine.com/docs/6369/68677)
// where the status does not tell; other codes by their documented prefixes.
func kindOfCode(code string) neutral.ErrorKind {
	if k, ok := common[code]; ok {
		return k
	}
	switch {
	case strings.HasPrefix(code, "MissingParameter"), strings.HasPrefix(code, "InvalidParameter"):
		return neutral.ErrInvalidRequest
	case strings.HasPrefix(code, "AccessDenied"):
		return neutral.ErrPermission
	case strings.HasSuffix(code, ".NotFound"), strings.HasPrefix(code, "NotFound"):
		return neutral.ErrNotFound
	}
	return neutral.ErrOther
}

var common = map[string]neutral.ErrorKind{
	"MissingParameter": neutral.ErrInvalidRequest, "MissingRequestInfo": neutral.ErrInvalidRequest,
	"InvalidTimestamp": neutral.ErrInvalidRequest, "ServiceNotFound": neutral.ErrNotFound,
	"InvalidActionOrVersion": neutral.ErrNotFound, "InvalidAccessKey": neutral.ErrAuthentication,
	"SignatureDoesNotMatch": neutral.ErrAuthentication, "AccessDenied": neutral.ErrPermission,
	"InternalError": neutral.ErrServer, "InternalServiceTimeout": neutral.ErrTimeout,
	"FlowLimitExceeded": neutral.ErrRateLimit, "ServiceUnavailableTemp": neutral.ErrOverloaded,
	"InternalServiceError": neutral.ErrServer, "InvalidAuthorization": neutral.ErrAuthentication,
	"InvalidCredential": neutral.ErrAuthentication, "InvalidSecretToken": neutral.ErrAuthentication,
}

// DecodeError reads ResponseMetadata.Error; CodeN, the numeric code some APIs add, is the error's Type.
// A body of the inference APIs' shape ({"error": {...}}) reads too.
func decodeError(d string, w *wire.Response) *neutral.Error {
	var b struct {
		ResponseMetadata json.RawMessage
	}
	if json.Unmarshal(w.Body, &b) == nil && b.ResponseMetadata != nil {
		if e := metadataError(d, b.ResponseMetadata, w.Status); e != nil {
			return e
		}
	}
	e := &neutral.Error{Status: w.Status, Kind: wire.KindOfStatus(w.Status), Origin: d, Message: string(w.Body)}
	var inference struct {
		Error *struct{ Code, Message, Type string } `json:"error"`
	}
	if json.Unmarshal(w.Body, &inference) == nil && inference.Error != nil {
		e.Code, e.Message, e.Type = inference.Error.Code, inference.Error.Message, inference.Error.Type
	}
	if e.Kind == "" {
		e.Kind = neutral.ErrOther
	}
	return e
}

var codes = map[neutral.ErrorKind]string{
	neutral.ErrInvalidRequest: "InvalidParameter", neutral.ErrAuthentication: "InvalidAccessKey",
	neutral.ErrPermission: "AccessDenied", neutral.ErrNotFound: "ServiceNotFound", neutral.ErrTooLarge: "InvalidParameter",
	neutral.ErrRateLimit: "FlowLimitExceeded", neutral.ErrOverloaded: "ServiceUnavailableTemp",
	neutral.ErrServer: "InternalError", neutral.ErrTimeout: "InternalServiceTimeout", neutral.ErrOther: "InternalError",
}

var statuses = map[neutral.ErrorKind]int{
	neutral.ErrInvalidRequest: 400, neutral.ErrAuthentication: 401, neutral.ErrPermission: 403,
	neutral.ErrNotFound: 404, neutral.ErrTooLarge: 413, neutral.ErrRateLimit: 429, neutral.ErrServer: 500,
	neutral.ErrOverloaded: 503, neutral.ErrTimeout: 504, neutral.ErrOther: 500,
}

// EncodeError writes {"ResponseMetadata": {"Version", "Service", "Error": {"Code", "CodeN", "Message"}}}.
func encodeError(d string, e *neutral.Error) *wire.Response {
	code, status := codes[e.Kind], statuses[e.Kind]
	var errb wirejson.Builder
	if e.Origin == d {
		if e.Code != "" {
			code = e.Code
		}
		if e.Status != 0 {
			status = e.Status
		}
		if _, err := strconv.Atoi(e.Type); err == nil {
			errb.Set("CodeN", json.RawMessage(e.Type))
		}
	}
	if code == "" {
		code, status = "InternalError", 500
	}
	errb.Set("Code", code)
	errb.Set("Message", e.Message)
	var md wirejson.Builder
	if d == ActionsName {
		md.Set("Version", Version)
	} else {
		md.Set("Version", "restful")
	}
	md.Set("Service", "ark")
	md.Set("Error", json.RawMessage(errb.Bytes()))
	return wire.JSONError(status, mediawire.JSON(map[string]json.RawMessage{"ResponseMetadata": md.Bytes()}))
}
