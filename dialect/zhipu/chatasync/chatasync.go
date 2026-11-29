// Package chatasync is the codec of Zhipu's asynchronous chat completions, zhipu.chat_async: POST
// /async/chat/completions takes a Chat Completions body and answers with a task ({"model", "id",
// "request_id", "task_status"}); GET /async-result/{id} answers with the task's state and, once it
// succeeded, the chat completion itself (choices, usage) beside task_status.
//
// The request and the finished result are Zhipu's Chat Completions body, which the
// openai.chat_completions codec reads and writes (thinking, reasoning_content, Zhipu's tools and usage):
// this codec hands them to it, so their Extra and Origin are under that dialect's name; only the task
// fields are this dialect's. Streaming is not offered on this endpoint.
//
// Sources (checked 2026-11-18): https://docs.bigmodel.cn/api-reference/模型-api/对话补全异步 ,
// https://docs.bigmodel.cn/api-reference/模型-api/查询异步结果 , and the OpenAPI document behind them,
// https://docs.bigmodel.cn/openapi/openapi.json (AsyncResponse, the async-result oneOf).
package chatasync

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	_ "github.com/Bowl42/modelwire/dialect/openai/chat" // the body's codec
	"github.com/Bowl42/modelwire/dialect/zhipu/internal/zpwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "zhipu.chat_async"
	// Path is relative to https://open.bigmodel.cn/api/paas/v4.
	Path = "async/chat/completions"
	body = "openai.chat_completions"
)

// ChatAsync is the Zhipu asynchronous chat API (zhipu.chat_async).
var ChatAsync = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

// codec is the zhipu.chat_async codec.
type codec struct{}

var (
	_ wire.AsyncChatCodec = codec{}
	_ wire.Jobs           = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

func chat() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](body)
	if err != nil {
		panic(err)
	}
	return c
}

// CheckRequest checks the body as the Chat Completions codec does, for this dialect; the endpoint does
// not stream (a task answers).
func (codec) CheckRequest(req *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	if req.Stream {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactRemovesSetting, "the asynchronous chat endpoint does not stream"))
	}
	chat().CheckRequest(req, opt.As(Name), d)
}

// EncodeRequest renders the request as Chat Completions does, at this endpoint.
func (codec) EncodeRequest(req *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	w, err := chat().EncodeRequest(req, opt.As(Name))
	if err != nil {
		return nil, err
	}
	w.Method, w.Path = "POST", Path
	return w, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not an asynchronous chat path: %s", Name, w.Path)
	}
	return chat().DecodeRequest(w)
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return chat().Peek(w) }

func (codec) EncodePoll(id string) *wire.Outbound { return zpwire.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return zpwire.DecodePoll(w) }

// DecodeResponse reads the task a request started, or a poll's answer: the task's state, and the
// completion once it succeeded (Response.Job is set either way, with the task id in Job.ID).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	st := o.String("task_status")
	if _, ok := o["choices"]; !ok {
		r := &neutral.Response{ID: o.String("id"), Model: o.String("model"), Parts: []neutral.Part{}, Origin: Name}
		r.Job = jobOf(r.ID, st)
		mediawire.Keep(&r.Extra, Name, o.Rest())
		return r, nil
	}
	_, object := o["object"]
	b, _ := json.Marshal(o)
	r, err := chat().DecodeResponse(&wire.Response{Status: w.Status, Headers: w.Headers, Body: b})
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r.Job = jobOf(r.ID, st)
	if r.Job == nil {
		mediawire.SetMark(&r.Extra, Name, "task_status", "-")
		r.Job = &neutral.Job{ID: r.ID, Status: neutral.JobCompleted}
	}
	if !object {
		mediawire.SetMark(&r.Extra, Name, "object", "-")
	}
	return r, nil
}

func jobOf(id, st string) *neutral.Job {
	if st == "" {
		return nil
	}
	return zpwire.JobOf(id, st)
}

// EncodeResponse writes the task, or with the completion once the job completed.
func (codec) EncodeResponse(r *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	job := r.Job
	if job == nil {
		job = &neutral.Job{ID: r.ID, Status: neutral.JobCompleted}
	}
	if job.Status != neutral.JobCompleted {
		var b wirejson.Builder
		if r.Model != "" {
			b.Set("model", r.Model)
		}
		b.Set("id", job.ID)
		b.Set("task_status", zpwire.WireStatus(job))
		if r.Origin == Name {
			b.Merge(mediawire.Wire(r.Extra, Name))
		}
		// a job not done yet is its id, state and model only
		writes := []string{"model", "job.id", "job.status"}
		if r.Origin == Name {
			writes = append(writes, "job.detail")
		}
		if r.ID == job.ID {
			writes = append(writes, "id")
		}
		wire.Unwritten([]string{Name}, r, opt, writes...)
		for i := range r.Parts {
			opt.Lost("job_field", fmt.Sprintf("parts[%d]", i), "a job not done yet has no answer")
		}
		return wire.JSONResponse(b.Bytes()), nil
	}
	resp := *r
	if resp.ID == "" {
		resp.ID = job.ID
	}
	resp.Job = nil // the completion is Chat Completions'; the job is written here, as its id and task_status
	writes := []string{"job.status"}
	if job.ID == resp.ID {
		writes = append(writes, "job.id")
	}
	if job.Detail == "" || zpwire.WireStatus(job) == job.Detail {
		writes = append(writes, "job.detail")
	}
	wire.Unwritten([]string{Name}, &neutral.Response{Job: job, Origin: r.Origin}, opt, writes...)
	w, err := chat().EncodeResponse(&resp, opt)
	if err != nil {
		return nil, err
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	if mediawire.Mark(r.Extra, Name, "object") == "-" {
		delete(o, "object")
	}
	if mediawire.Mark(r.Extra, Name, "task_status") != "-" {
		o["task_status"] = mediawire.JSON(zpwire.WireStatus(job))
	}
	b, _ := json.Marshal(o)
	return wire.JSONResponse(b), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return zpwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return zpwire.Encode(Name, e) }
