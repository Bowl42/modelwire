package wire

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

// JobStarts is implemented by codecs of APIs that run jobs, which read of an answer starting one only
// what the start says of the job (JobStart): its id and status, whatever else the answer holds.
type JobStarts interface {
	JobStart(body []byte) (*neutral.Job, error)
}

// JobStart reads a job's id and status from a JSON object body: the id must be a string, the rest of the
// body is not read, so that a member the start does not need (a status unknown, an output or usage not
// as the poll's decoder reads it) keeps none from the id. The status word is Detail, and Status where
// statuses names it. A member named twice is taken last, as decoders do.
func JobStart(name string, body []byte, statuses map[string]neutral.JobStatus) (*neutral.Job, error) {
	if i := jsonscan.SkipSpace(body, 0); i >= len(body) || body[i] != '{' || !jsonscan.OneValue(body) {
		return nil, fmt.Errorf("%s: the job's start is not a JSON object", name)
	}
	v, ok, sv, sok := jsonscan.Find2(body, "id", "status")
	if !ok {
		return nil, fmt.Errorf("%s: the job's start has no id", name)
	}
	// read as the decoders read a string (encoding/json), so that the id is the one they give
	var id string
	if err := json.Unmarshal(v, &id); err != nil || id == "" {
		return nil, errors.New(name + ": the job's start has an id that is not a string: " + string(v))
	}
	j := &neutral.Job{ID: id}
	var st string
	if sok && json.Unmarshal(sv, &st) == nil {
		j.Status, j.Detail = statuses[st], st
	}
	return j, nil
}
