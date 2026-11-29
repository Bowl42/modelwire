// Package runtime is the plumbing the Amazon Bedrock Runtime codecs share: model paths, errors (JSON
// bodies with the type in x-amzn-errortype), the AWS event-stream frames of response streams (chunk
// events carrying a model's own stream events, exceptions), and StartAsyncInvoke and GetAsyncInvoke.
//
// Error classification follows the exceptions of the Runtime API reference
// (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html and
// API_runtime_Converse.html, checked 2026-11-22) and the user guide's error codes
// (https://docs.aws.amazon.com/bedrock/latest/userguide/troubleshooting-api-error-codes.html, checked
// 2026-11-22). The exception type (x-amzn-errortype, a body's __type, a stream's :exception-type) is the
// structured signal, and sets the kind: ServiceQuotaExceededException is a quota used up,
// ThrottlingException the account's own rate limit ("exceeding the account quotas"),
// ServiceUnavailableException and ModelNotReadyException overload (the user guide: a 503 is "high
// demand or temporary capacity constraints ... not related to your account-level quotas").
//
// ValidationException ("The input fails to satisfy the constraints") has no structured subtype: an input
// over the context window and an unsupported parameter or input differ only in its message, which no
// AWS page documents, so neither is classified. The one exception read from message text is the
// content filter the Amazon Nova user guide documents word for word (contentFilterMessages): a
// ValidationException with it, and an async invocation that failed with it, is ReasonModeration.
// Guardrails and content filters on a successful answer are a stop, not an error (Converse's stopReason
// guardrail_intervened and content_filtered). Other failure messages of GetAsyncInvoke are free text: a
// failed async job has no reason.
package runtime

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/eventstream"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ModelPath is the path of an operation on a model: model/{modelId}/{op}, the id escaped as one path
// segment (ARNs hold ':' and '/').
func ModelPath(model, op string) string { return "model/" + url.PathEscape(model) + "/" + op }

// ParsePath reads the model id and the operation from a model/{modelId}/{op} path.
func ParsePath(p string) (model, op string, err error) {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	p = strings.TrimPrefix(p, "/")
	rest, ok := strings.CutPrefix(p, "model/")
	if !ok {
		return "", "", fmt.Errorf("path %q is not model/{modelId}/{operation}", p)
	}
	i := strings.LastIndexByte(rest, '/')
	if i < 0 {
		return "", "", fmt.Errorf("path %q names no operation", p)
	}
	model, err = url.PathUnescape(rest[:i])
	return model, rest[i+1:], err
}

// ---------------------------------------------------------------- errors

// Error types, as x-amzn-errortype names them, and their HTTP statuses, from the Bedrock Runtime API
// reference (Converse, ConverseStream, InvokeModel, InvokeModelWithResponseStream).
var ErrorKinds = map[string]neutral.ErrorKind{
	"AccessDeniedException":         neutral.ErrPermission,
	"InternalServerException":       neutral.ErrServer,
	"ModelErrorException":           neutral.ErrServer,
	"ModelNotReadyException":        neutral.ErrOverloaded,
	"ModelStreamErrorException":     neutral.ErrServer,
	"ModelTimeoutException":         neutral.ErrTimeout,
	"ResourceNotFoundException":     neutral.ErrNotFound,
	"ServiceQuotaExceededException": neutral.ErrRateLimit,
	"ServiceUnavailableException":   neutral.ErrOverloaded,
	"ThrottlingException":           neutral.ErrRateLimit,
	"ValidationException":           neutral.ErrInvalidRequest,
	"UnrecognizedClientException":   neutral.ErrAuthentication,
	"ExpiredTokenException":         neutral.ErrAuthentication,
}

var ErrorStatus = map[string]int{
	"AccessDeniedException": 403, "InternalServerException": 500, "ModelErrorException": 424,
	"ModelNotReadyException": 429, "ModelStreamErrorException": 424, "ModelTimeoutException": 408,
	"ResourceNotFoundException": 404, "ServiceQuotaExceededException": 400, "ServiceUnavailableException": 503,
	"ThrottlingException": 429, "ValidationException": 400,
}

// typeOfKind is the error type an encoder sends for a neutral kind.
var typeOfKind = map[neutral.ErrorKind]string{
	neutral.ErrInvalidRequest: "ValidationException", neutral.ErrAuthentication: "AccessDeniedException",
	neutral.ErrPermission: "AccessDeniedException", neutral.ErrNotFound: "ResourceNotFoundException",
	neutral.ErrTooLarge: "ValidationException", neutral.ErrRateLimit: "ThrottlingException",
	neutral.ErrOverloaded: "ServiceUnavailableException", neutral.ErrServer: "InternalServerException",
	neutral.ErrTimeout: "ModelTimeoutException", neutral.ErrOther: "InternalServerException",
}

// errorType trims an error type to its name: x-amzn-errortype may add ":<namespace URL>", and a body's
// __type a "<namespace>#" prefix.
func errorType(s string) string {
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, '#'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// ErrorTypeHeader is the response header Bedrock names an error's type in (x-amzn-errortype), in
// canonical form.
const ErrorTypeHeader = "X-Amzn-Errortype"

// DecodeError reads a Bedrock error: a JSON body with message (the type is in the x-amzn-errortype
// header, or __type in some bodies). Exception events in a stream use the stream form of the type
// (throttlingException); both are accepted.
func DecodeError(origin string, wr *wire.Response) *neutral.Error {
	status, typ, body := wr.Status, wr.Headers.Get(ErrorTypeHeader), wr.Body
	var w struct {
		Message  string `json:"message"`
		MessageU string `json:"Message"`
		Type     string `json:"__type"`
	}
	e := &neutral.Error{Status: status, Origin: origin}
	if json.Unmarshal(body, &w) == nil {
		e.Message = w.Message
		if e.Message == "" {
			e.Message = w.MessageU
		}
		if typ == "" {
			typ = w.Type
		}
		// the exception's other members (ModelErrorException's originalStatusCode and resourceName)
		wire.KeepMembers(e, body, "", "message", "Message", "__type")
	} else {
		e.Message = string(body)
	}
	if typ = errorType(typ); typ != "" {
		e.Type = ExceptionName(typ)
		e.Kind = ErrorKinds[e.Type]
	}
	if e.Kind == "" {
		e.Kind = wire.KindOfStatus(status)
	}
	classify(e)
	return e
}

// classify sets what an error's type (and for a content filter, its documented message) says beyond its
// kind.
func classify(e *neutral.Error) {
	switch e.Type {
	case "ValidationException":
		if blockedByContentFilter(e.Message) {
			e.Reason = neutral.ReasonModeration
		}
	case "ServiceQuotaExceededException":
		e.Reason = neutral.ReasonQuotaExhausted // "Your request exceeds the service quota for your account"
	case "ThrottlingException":
		e.RateLimitSource = neutral.RateLimitAccount // "exceeding the account quotas for Amazon Bedrock"
	}
}

// contentFilterMessages are the messages the Amazon Nova user guide documents for a request or output
// its content filters (Responsible AI deflection) blocked, read as written (the only error message text
// read): a ValidationException's for the input text or image
// (https://docs.aws.amazon.com/nova/latest/userguide/image-gen-errors.html and video-gen-errors.html,
// checked 2026-11-22: "This request has been blocked by our content filters. Please adjust your text
// prompt ..." and "... your input image ..."), and a failed async invocation's failureMessage for a
// video blocked once made ("The generated video has been blocked by our content filters.").
var contentFilterMessages = []string{
	"This request has been blocked by our content filters.",
	"The generated video has been blocked by our content filters.",
}

// blockedByContentFilter reports whether a message is one of contentFilterMessages (each its sentence,
// what follows it naming the input to adjust).
func blockedByContentFilter(msg string) bool {
	for _, m := range contentFilterMessages {
		if strings.HasPrefix(msg, m) {
			return true
		}
	}
	return false
}

// ExceptionName is an error type in the HTTP form (ThrottlingException) from either form.
func ExceptionName(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// StreamName is an error type in the stream form (throttlingException).
func StreamName(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// EncodeError renders a neutral error as Bedrock's: the type in the x-amzn-errortype header (the
// error's Type for an error of this API), the message in the body.
func EncodeError(origin string, e *neutral.Error) *wire.Response {
	typ := wireErrorType(origin, e)
	status := e.Status
	if status == 0 || e.Origin != origin {
		status = ErrorStatus[typ]
		if status == 0 {
			status = 500
		}
	}
	b, _ := json.Marshal(wire.Merge(map[string]any{"message": e.Message}, wire.KeptMembers(e, origin, "")))
	w := wire.JSONError(status, b)
	w.Headers.Set(ErrorTypeHeader, typ)
	return w
}

func wireErrorType(origin string, e *neutral.Error) string {
	if strings.HasPrefix(e.Origin, "bedrock.") && e.Type != "" { // an error of a Bedrock API keeps its type
		return ExceptionName(e.Type)
	}
	if t := typeOfKind[e.Kind]; t != "" {
		return t
	}
	return "InternalServerException"
}

// ---------------------------------------------------------------- event streams

// FrameError reads an exception or error message of an event stream; ok is false for an event.
func FrameError(origin string, m eventstream.Message) (*neutral.Error, bool) {
	switch m.Header(":message-type") {
	case "exception":
		typ := m.Header(":exception-type")
		return DecodeError(origin, &wire.Response{Status: ErrorStatus[ExceptionName(typ)],
			Headers: http.Header{ErrorTypeHeader: {typ}}, Body: m.Payload}), true
	case "error":
		typ := m.Header(":error-code")
		e := &neutral.Error{Origin: origin, Type: ExceptionName(typ), Message: m.Header(":error-message")}
		e.Kind = ErrorKinds[e.Type]
		if e.Kind == "" {
			e.Kind = neutral.ErrOther
		}
		classify(e)
		return e, true
	}
	return nil, false
}

// ExceptionFrame renders an error as an exception message.
func ExceptionFrame(origin string, e *neutral.Error) eventstream.Message {
	b, _ := json.Marshal(wire.Merge(map[string]any{"message": e.Message}, wire.KeptMembers(e, origin, "")))
	return eventstream.Message{Headers: []eventstream.Header{
		{Name: ":exception-type", Value: eventstream.StringValue(StreamName(wireErrorType(origin, e)))},
		{Name: ":content-type", Value: eventstream.StringValue("application/json")},
		{Name: ":message-type", Value: eventstream.StringValue("exception")},
	}, Payload: b}
}

// EventFrame renders an event message.
func EventFrame(typ string, payload []byte) eventstream.Message {
	return eventstream.Message{Headers: []eventstream.Header{
		{Name: ":event-type", Value: eventstream.StringValue(typ)},
		{Name: ":content-type", Value: eventstream.StringValue("application/json")},
		{Name: ":message-type", Value: eventstream.StringValue("event")},
	}, Payload: payload}
}

func MustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// The plumbing the model-body dialects share: the InvokeModel and InvokeModelWithResponseStream paths,
// the chunk events of a response stream, and StartAsyncInvoke and GetAsyncInvoke, read from the Bedrock
// Runtime API reference (API_runtime_InvokeModel, API_runtime_InvokeModelWithResponseStream,
// API_runtime_StartAsyncInvoke, API_runtime_GetAsyncInvoke, API_runtime_AsyncInvokeS3OutputDataConfig;
// checked 2026-11-18).

// Operations on a model's path.
const (
	OpInvoke = "invoke"
	OpStream = "invoke-with-response-stream"
)

// InvokePath is the path of InvokeModel, or of InvokeModelWithResponseStream when stream.
func InvokePath(model string, stream bool) string {
	if stream {
		return ModelPath(model, OpStream)
	}
	return ModelPath(model, OpInvoke)
}

// ParseInvoke reads the model and whether the request streams from an InvokeModel or
// InvokeModelWithResponseStream path.
func ParseInvoke(p string) (model string, stream bool, err error) {
	model, op, err := ParsePath(p)
	if err != nil {
		return "", false, err
	}
	switch op {
	case OpInvoke:
		return model, false, nil
	case OpStream:
		return model, true, nil
	}
	return "", false, fmt.Errorf("operation %q is not %s or %s", op, OpInvoke, OpStream)
}

// InvokeRequest is an InvokeModel request with a JSON body.
func InvokeRequest(model string, stream bool, body []byte) *wire.Outbound {
	accept := "application/json"
	if stream {
		accept = "application/vnd.amazon.eventstream"
	}
	return &wire.Outbound{Method: http.MethodPost, Path: InvokePath(model, stream),
		Headers: http.Header{wire.HeaderContentType: {"application/json"}, wire.HeaderAccept: {accept}}, Body: ibody.Bytes(body)}
}

// ---------------------------------------------------------------- response streams

// ChunkReader reads the chunk events of an InvokeModelWithResponseStream body: each carries one of the
// model's own stream events, base64 in a "bytes" field (payloads may add a "p" padding field).
type ChunkReader struct {
	origin string
	r      *eventstream.Decoder
	cur    wire.RawEvent
	reuse  bool       // a chunk's bytes are valid until the next call
	data   wire.Lease // the buffer they are decoded into, where reused
	b64    []byte     // the base64 text of a chunk that escapes its slashes
	// held is a message Ready read ahead (complete in the buffer) for Next to take
	held    eventstream.Message
	holding bool
}

// NewChunkReader reads chunk events of at most b.MaxEvent bytes each (0: the format's maximum; past it,
// an error wrapping wire.ErrEventTooLarge), in buffers b gives.
func NewChunkReader(origin string, r io.Reader, b wire.Buffers) *ChunkReader {
	d := eventstream.NewDecoder(r)
	d.Max, d.Buffers = b.MaxEvent, b
	return &ChunkReader{origin: origin, r: d}
}

// Next returns the next chunk's bytes, or the error an exception or error message reports (exc); io.EOF
// at the end of input between messages, an error wrapping io.ErrUnexpectedEOF for a message cut short.
// Events of other types are skipped. Raw then gives Name chunk, Data the chunk's bytes and Frame the
// message, or the exception's type and payload.
func (c *ChunkReader) Next() (data []byte, exc *neutral.Error, err error) {
	for {
		var m eventstream.Message
		if c.holding {
			m, c.holding = c.held, false
		} else if m, err = c.r.Next(); err != nil {
			return nil, nil, err
		}
		if e, ok := FrameError(c.origin, m); ok {
			c.cur = wire.RawEvent{Name: e.Type, Data: m.Payload, Frame: c.r.Last()}
			return nil, e, nil
		}
		if m.Header(":event-type") != "chunk" {
			continue
		}
		raw, ok := jsonscan.Find(m.Payload, "bytes")
		raw = bytes.TrimSpace(raw)
		if !ok || len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
			return nil, nil, fmt.Errorf("%s: chunk without bytes: %s", c.origin, m.Payload)
		}
		b64 := raw[1 : len(raw)-1]
		if bytes.IndexByte(b64, '\\') >= 0 { // a JSON encoder that escapes slashes (\/)
			c.b64 = c.b64[:0]
			for i := 0; i < len(b64); i++ {
				if b64[i] == '\\' && i+1 < len(b64) {
					i++
				}
				c.b64 = append(c.b64, b64[i])
			}
			b64 = c.b64
		}
		var data []byte
		switch size := base64.StdEncoding.DecodedLen(len(b64)); {
		case !c.reuse:
			data = make([]byte, size)
		case cap(c.data.B) >= size:
			data = c.data.B[:size]
		default:
			size = max(size, 2*cap(c.data.B), 1024) // a buffer grown once for most streams
			c.data.Return()
			c.data = c.r.Buffers.Lend(size)
			data = c.data.B
		}
		n, err := base64.StdEncoding.Decode(data, b64)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: chunk: %w", c.origin, err)
		}
		c.cur = wire.RawEvent{Name: "chunk", Data: data[:n:n], Frame: c.r.Last()}
		return data[:n:n], nil, nil
	}
}

// Buffered is the number of bytes read from the input and not yet consumed.
func (c *ChunkReader) Buffered() int {
	if c.holding {
		return c.r.Buffered() + len(c.r.Last())
	}
	return c.r.Buffered()
}

// Ready reports whether Next returns without reading: the messages Next would skip that are buffered are
// skipped, and one it would return is held for it.
func (c *ChunkReader) Ready() bool {
	for !c.holding {
		if !c.r.Ready() {
			return false
		}
		m, err := c.r.Next()
		if err != nil {
			return true // the decoder keeps the error for Next
		}
		if t := m.Header(":message-type"); t == "exception" || t == "error" || m.Header(":event-type") == "chunk" {
			c.held, c.holding = m, true
		}
	}
	return true
}

// Close gives up the reader's buffers.
// LeaveWaits has Next leave a read with nothing buffered to its caller, who calls Park (wire.Parker).
func (c *ChunkReader) LeaveWaits() { c.r.LeaveWaits() }

// Park gives back the buffer chunks are decoded into and reads with nothing buffered, holding no buffer
// while it waits.
func (c *ChunkReader) Park() {
	c.data.Return()
	c.b64 = nil
	c.r.Park()
}

func (c *ChunkReader) Close() {
	c.r.Close()
	c.data.Return()
	c.b64 = nil
}

// Raw is the message Next read last.
func (c *ChunkReader) Raw() wire.RawEvent { return c.cur }

// WriteChunk writes one chunk event carrying a model stream event.
func WriteChunk(w io.Writer, event []byte) error {
	payload := make([]byte, 0, base64.StdEncoding.EncodedLen(len(event))+12)
	payload = append(payload, `{"bytes":"`...)
	payload = base64.StdEncoding.AppendEncode(payload, event)
	payload = append(payload, `"}`...)
	return eventstream.Write(w, EventFrame("chunk", payload))
}

// WriteException writes an error as an exception message.
func WriteException(w io.Writer, origin string, e *neutral.Error) error {
	return eventstream.Write(w, ExceptionFrame(origin, e))
}

// ---------------------------------------------------------------- async invocations

// AsyncPath is the path of StartAsyncInvoke; GetAsyncInvoke adds the invocation ARN.
const AsyncPath = "async-invoke"

// AsyncStart is a StartAsyncInvoke request: the model's own body (modelInput) and where the output goes.
type AsyncStart struct {
	Model string
	Input json.RawMessage
	// Output is the S3 location (s3://bucket/prefix) the outputs are written under; KMSKeyID and
	// BucketOwner are its other settings.
	Output      string
	KMSKeyID    string
	BucketOwner string
	// Token is the idempotency token (clientRequestToken).
	Token string
	// Tags are the invocation's tags, as the API takes them ([{"key","value"}]).
	Tags json.RawMessage
}

// EncodeAsyncStart renders a StartAsyncInvoke request.
func EncodeAsyncStart(s AsyncStart) (*wire.Outbound, error) {
	if s.Model == "" || s.Output == "" {
		return nil, fmt.Errorf("an async invocation needs a model and an S3 output location")
	}
	var b wirejson.Builder
	if s.Token != "" {
		b.Set("clientRequestToken", s.Token)
	}
	b.Set("modelId", s.Model)
	b.Set("modelInput", s.Input)
	b.Set("outputDataConfig", outputConfig(s.Output, s.KMSKeyID, s.BucketOwner))
	if s.Tags != nil {
		b.Set("tags", s.Tags)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: AsyncPath,
		Headers: wire.JSONHeader(), Body: ibody.Bytes(b.Bytes())}, nil
}

func outputConfig(uri, kms, owner string) json.RawMessage {
	var s3 wirejson.Builder
	s3.Set("s3Uri", uri)
	if kms != "" {
		s3.Set("kmsKeyId", kms)
	}
	if owner != "" {
		s3.Set("bucketOwner", owner)
	}
	var b wirejson.Builder
	b.Set("s3OutputDataConfig", &s3)
	return b.Bytes()
}

// IsAsyncStart reports whether a request is a StartAsyncInvoke.
func IsAsyncStart(w *wire.Inbound) bool {
	return strings.Trim(w.Path, "/") == AsyncPath && (w.Method == "" || w.Method == http.MethodPost)
}

// DecodeAsyncStart reads a StartAsyncInvoke request.
func DecodeAsyncStart(w *wire.Inbound) (AsyncStart, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return AsyncStart{}, err
	}
	s := AsyncStart{Model: o.String("modelId"), Token: o.String("clientRequestToken")}
	s.Input, _ = o.TakeRaw("modelInput")
	s.Tags, _ = o.TakeRaw("tags")
	if raw, ok := o.TakeRaw("outputDataConfig"); ok {
		var c struct {
			S3 struct {
				URI         string `json:"s3Uri"`
				KMSKeyID    string `json:"kmsKeyId"`
				BucketOwner string `json:"bucketOwner"`
			} `json:"s3OutputDataConfig"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return AsyncStart{}, fmt.Errorf("outputDataConfig: %w", err)
		}
		s.Output, s.KMSKeyID, s.BucketOwner = c.S3.URI, c.S3.KMSKeyID, c.S3.BucketOwner
	}
	if s.Model == "" || s.Input == nil {
		return AsyncStart{}, fmt.Errorf("a StartAsyncInvoke body needs modelId and modelInput")
	}
	if rest := o.Rest(); rest != nil {
		return AsyncStart{}, fmt.Errorf("a StartAsyncInvoke body takes no %v", keys(rest))
	}
	return s, nil
}

// AsyncPoll is the GetAsyncInvoke request of an invocation.
func AsyncPoll(arn string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: AsyncPath + "/" + url.PathEscape(arn)}
}

// DecodeAsyncPoll reads the invocation ARN of a GetAsyncInvoke request.
func DecodeAsyncPoll(w *wire.Inbound) (string, bool) {
	if w.Method != http.MethodGet {
		return "", false
	}
	p, _, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	raw, ok := strings.CutPrefix(p, AsyncPath+"/")
	if !ok || raw == "" || strings.Contains(raw, "/") {
		return "", false
	}
	arn, err := url.PathUnescape(raw)
	return arn, err == nil
}

// AsyncJob is an async invocation as StartAsyncInvoke (the ARN alone) and GetAsyncInvoke report it.
type AsyncJob struct {
	ARN            string
	ModelARN       string
	Status         string // InProgress, Completed, Failed
	FailureMessage string
	Token          string
	// Output is the S3 location the outputs are written under.
	Output      string
	KMSKeyID    string
	BucketOwner string
	// Times as the API writes them (ISO 8601).
	SubmitTime, LastModifiedTime, EndTime string
}

// asyncStatuses maps GetAsyncInvoke statuses to job states.
var asyncStatuses = map[string]neutral.JobStatus{
	"InProgress": neutral.JobRunning, "Completed": neutral.JobCompleted, "Failed": neutral.JobFailed,
}

// Job is the neutral state of the invocation; a failed one carries its failure message as the error.
func (j AsyncJob) Job(origin string) neutral.Job {
	out := neutral.Job{ID: j.ARN, Detail: j.Status, Status: asyncStatuses[j.Status]}
	if j.Status == "" {
		out.Status = neutral.JobPending // the answer to StartAsyncInvoke names no status
	}
	if j.Status == "Failed" {
		out.Error = &neutral.Error{Kind: neutral.ErrOther, Message: j.FailureMessage, Origin: origin}
		if blockedByContentFilter(j.FailureMessage) {
			out.Error.Kind, out.Error.Reason = neutral.ErrInvalidRequest, neutral.ReasonModeration
		}
	}
	return out
}

// DecodeAsyncJob reads a StartAsyncInvoke or GetAsyncInvoke response.
func DecodeAsyncJob(body []byte) (AsyncJob, error) {
	var w struct {
		ARN              string `json:"invocationArn"`
		ModelARN         string `json:"modelArn"`
		Status           string `json:"status"`
		FailureMessage   string `json:"failureMessage"`
		Token            string `json:"clientRequestToken"`
		SubmitTime       string `json:"submitTime"`
		LastModifiedTime string `json:"lastModifiedTime"`
		EndTime          string `json:"endTime"`
		Output           *struct {
			S3 struct {
				URI         string `json:"s3Uri"`
				KMSKeyID    string `json:"kmsKeyId"`
				BucketOwner string `json:"bucketOwner"`
			} `json:"s3OutputDataConfig"`
		} `json:"outputDataConfig"`
	}
	if err := json.Unmarshal(body, &w); err != nil {
		return AsyncJob{}, err
	}
	if w.ARN == "" {
		return AsyncJob{}, fmt.Errorf("the body names no invocationArn: %s", body)
	}
	j := AsyncJob{ARN: w.ARN, ModelARN: w.ModelARN, Status: w.Status, FailureMessage: w.FailureMessage,
		Token: w.Token, SubmitTime: w.SubmitTime, LastModifiedTime: w.LastModifiedTime, EndTime: w.EndTime}
	if w.Output != nil {
		j.Output, j.KMSKeyID, j.BucketOwner = w.Output.S3.URI, w.Output.S3.KMSKeyID, w.Output.S3.BucketOwner
	}
	return j, nil
}

// EncodeAsyncJob renders a StartAsyncInvoke response (a job with only its ARN) or a GetAsyncInvoke one.
func EncodeAsyncJob(j AsyncJob) []byte {
	var b wirejson.Builder
	if j.Token != "" {
		b.Set("clientRequestToken", j.Token)
	}
	if j.EndTime != "" {
		b.Set("endTime", j.EndTime)
	}
	if j.FailureMessage != "" {
		b.Set("failureMessage", j.FailureMessage)
	}
	b.Set("invocationArn", j.ARN)
	if j.LastModifiedTime != "" {
		b.Set("lastModifiedTime", j.LastModifiedTime)
	}
	if j.ModelARN != "" {
		b.Set("modelArn", j.ModelARN)
	}
	if j.Output != "" {
		b.Set("outputDataConfig", outputConfig(j.Output, j.KMSKeyID, j.BucketOwner))
	}
	if j.Status != "" {
		b.Set("status", j.Status)
	}
	if j.SubmitTime != "" {
		b.Set("submitTime", j.SubmitTime)
	}
	return b.Bytes()
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
