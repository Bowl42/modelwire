package bedrock

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// ModelErrorException carries originalStatusCode and resourceName, and ServiceQuotaExceededException is
// the account's quota, as the InvokeModel API reference documents them
// (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked
// 2026-11-19).
func TestErrorMembers(t *testing.T) {
	c := invoke{}
	body := []byte(`{"message":"The model returned an error.","originalStatusCode":400,"resourceName":"arn:aws:bedrock:us-east-1::foundation-model/x"}`)
	w := &wire.Response{Status: 424, Headers: http.Header{"Content-Type": {"application/json"}, "X-Amzn-Errortype": {"ModelErrorException:http://internal.amazon.com/coral/com.amazon.bedrock/"}}, Body: body}
	e := c.DecodeError(w)
	if e.Type != "ModelErrorException" || e.Kind != neutral.ErrServer {
		t.Errorf("%+v", e)
	}
	back := c.EncodeError(e)
	jsontest.Same(t, "error", body, back.Body)
	w = &wire.Response{Status: 400, Headers: http.Header{"X-Amzn-Errortype": {"ServiceQuotaExceededException"}}, Body: []byte(`{"message":"Your request exceeds the service quota for your account."}`)}
	if e := c.DecodeError(w); e.Reason != neutral.ReasonQuotaExhausted {
		t.Errorf("%+v", e)
	}
	// ThrottlingException: "exceeding the account quotas for Amazon Bedrock" (checked 2026-11-20)
	w = &wire.Response{Status: 429, Headers: http.Header{"X-Amzn-Errortype": {"ThrottlingException"}}, Body: []byte(`{"message":"Too many requests, please wait before trying again."}`)}
	if e := c.DecodeError(w); e.Kind != neutral.ErrRateLimit || e.RateLimitSource != neutral.RateLimitAccount {
		t.Errorf("%+v", e)
	}
}

// The exception type is the structured signal (the Runtime API reference's Errors and the user guide's
// error codes, checked 2026-11-22): ModelNotReadyException (429) and ServiceUnavailableException (503)
// are overload, not a rate limit. ValidationException has no structured subtype: an input over the
// context window or an unsupported parameter is a plain invalid request, its message unread, but for the
// content filter message the Amazon Nova user guide documents (image-gen-errors.html,
// video-gen-errors.html), which is moderation, whole or in a stream's exception, and in an async
// invocation's failure.
func TestErrorClassification(t *testing.T) {
	for _, c := range []struct {
		name, typ, msg string
		status         int
		kind           neutral.ErrorKind
		reason         neutral.ErrorReason
	}{
		{"model not ready", "ModelNotReadyException", "Model is not ready for inference.", 429, neutral.ErrOverloaded, ""},
		{"service unavailable", "ServiceUnavailableException", "Service is unavailable.", 503, neutral.ErrOverloaded, ""},
		{"content filter, text", "ValidationException",
			"This request has been blocked by our content filters. Please adjust your text prompt to submit a new request.",
			400, neutral.ErrInvalidRequest, neutral.ReasonModeration},
		{"content filter, image", "ValidationException",
			"This request has been blocked by our content filters. Please adjust your input image to submit a new request.",
			400, neutral.ErrInvalidRequest, neutral.ReasonModeration},
		{"input too long: no documented signal", "ValidationException", "Input is too long for requested model.", 400, neutral.ErrInvalidRequest, ""},
		{"unsupported parameter: no documented signal", "ValidationException", "The model returned the following errors: top_k: Extra inputs are not permitted", 400, neutral.ErrInvalidRequest, ""},
	} {
		for _, name := range []string{ConverseName, AnthropicMessagesName} {
			cd := codec(t, name)
			e := cd.DecodeError(&wire.Response{Status: c.status, Headers: http.Header{"X-Amzn-Errortype": {c.typ + ":http://internal.amazon.com/coral/com.amazon.bedrock/"}},
				Body: runtime.MustJSON(map[string]string{"message": c.msg})})
			if e.Kind != c.kind || e.Reason != c.reason {
				t.Errorf("%s (%s): kind %s reason %q", c.name, name, e.Kind, e.Reason)
			}
			// the same exception in a response stream
			es, _ := drain(cd.NewEventDecoder(bytes.NewReader(exception(t, runtime.StreamName(c.typ), c.msg)), wire.StreamContext{}))
			if n := len(es); n == 0 || es[n-1].Error == nil || es[n-1].Error.Kind != c.kind || es[n-1].Error.Reason != c.reason {
				t.Errorf("%s (%s): stream %+v", c.name, name, es)
			}
		}
	}
	// an async invocation's output blocked once made (video-gen-errors.html); other failures have no reason
	j := runtime.AsyncJob{ARN: "arn", Status: "Failed", FailureMessage: "The generated video has been blocked by our content filters."}.Job("x")
	if j.Error == nil || j.Error.Reason != neutral.ReasonModeration {
		t.Errorf("%+v", j.Error)
	}
	if j := (runtime.AsyncJob{ARN: "arn", Status: "Failed", FailureMessage: "Internal failure"}).Job("x"); j.Error.Reason != "" {
		t.Errorf("%+v", j.Error)
	}
}
