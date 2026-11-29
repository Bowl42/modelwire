package runtime

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/neutral"
)

// What the media-body codecs (images, video jobs) share: the neutral form of async invocations.
// Settings the neutral types do not hold (an S3 bucket owner, a KMS key, an idempotency token, tags, an
// invocation's times) travel as private markers in Extra under the codec's dialect.

// ---------------------------------------------------------------- async invocations

// StartRequest renders a StartAsyncInvoke of a model body, writing the outputs under out; the
// invocation's other settings come from the markers of x (kmsKeyId, bucketOwner, clientRequestToken,
// tags).
func StartRequest(origin, model string, input []byte, out *neutral.Media, x neutral.Extra) (*wire.Outbound, error) {
	if out == nil || !strings.HasPrefix(out.URL, "s3://") {
		return nil, fmt.Errorf("%s: an async invocation needs an s3:// output location (Output)", origin)
	}
	s := AsyncStart{Model: model, Input: input, Output: out.URL, KMSKeyID: mediawire.Mark(x, origin, "kmsKeyId"),
		BucketOwner: mediawire.Mark(x, origin, "outputBucketOwner"), Token: mediawire.Mark(x, origin, "clientRequestToken")}
	if t := mediawire.Mark(x, origin, "tags"); t != "" {
		s.Tags = json.RawMessage(t)
	}
	w, err := EncodeAsyncStart(s)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", origin, err)
	}
	return w, nil
}

// ReadStart reads a StartAsyncInvoke: the model, its body, and the output location; the other settings
// go to x as markers.
func ReadStart(origin string, w *wire.Inbound, x *neutral.Extra) (model string, input json.RawMessage, out *neutral.Media, err error) {
	s, err := DecodeAsyncStart(w)
	if err != nil {
		return "", nil, nil, fmt.Errorf("%s: %w", origin, err)
	}
	for k, v := range map[string]string{"kmsKeyId": s.KMSKeyID, "outputBucketOwner": s.BucketOwner,
		"clientRequestToken": s.Token, "tags": string(s.Tags)} {
		if v != "" {
			mediawire.SetMark(x, origin, k, v)
		}
	}
	return s.Model, s.Input, &neutral.Media{URL: s.Output}, nil
}

// JobOf is the neutral state of an async invocation; what the neutral job does not hold goes to x as
// markers.
func JobOf(origin string, j AsyncJob, x *neutral.Extra) neutral.Job {
	job := j.Job(origin)
	if j.Output != "" {
		job.Output = &neutral.Media{URL: j.Output}
	}
	for k, v := range map[string]string{"modelArn": j.ModelARN, "clientRequestToken": j.Token, "kmsKeyId": j.KMSKeyID,
		"outputBucketOwner": j.BucketOwner, "submitTime": j.SubmitTime, "lastModifiedTime": j.LastModifiedTime, "endTime": j.EndTime} {
		if v != "" {
			mediawire.SetMark(x, origin, k, v)
		}
	}
	return job
}

// asyncWire maps job states to GetAsyncInvoke statuses; a pending job is the answer to StartAsyncInvoke.
var asyncWire = map[neutral.JobStatus]string{neutral.JobRunning: "InProgress", neutral.JobCompleted: "Completed",
	neutral.JobFailed: "Failed", neutral.JobCancelled: "Failed", neutral.JobExpired: "Failed"}

// AsyncOf is the invocation a neutral job describes, with the markers of x.
func AsyncOf(origin string, job neutral.Job, x neutral.Extra, jobOrigin string) AsyncJob {
	j := AsyncJob{ARN: job.ID, Status: asyncWire[job.Status]}
	if jobOrigin == origin && job.Detail != "" {
		j.Status = job.Detail
	}
	if job.Error != nil {
		j.FailureMessage = job.Error.Message
	}
	if job.Output != nil {
		j.Output = job.Output.URL
	}
	m := func(k string) string { return mediawire.Mark(x, origin, k) }
	j.ModelARN, j.Token, j.KMSKeyID, j.BucketOwner = m("modelArn"), m("clientRequestToken"), m("kmsKeyId"), m("outputBucketOwner")
	j.SubmitTime, j.LastModifiedTime, j.EndTime = m("submitTime"), m("lastModifiedTime"), m("endTime")
	return j
}

// ModelOf reads the model of a request: the path's for InvokeModel, the body's modelId for
// StartAsyncInvoke.
func ModelOf(w *wire.Inbound) (model string, async bool, err error) {
	if IsAsyncStart(w) {
		var x struct {
			ModelID string `json:"modelId"`
		}
		err := json.Unmarshal(w.Body, &x)
		return x.ModelID, true, err
	}
	model, _, err = ParseInvoke(w.Path)
	return model, false, err
}
