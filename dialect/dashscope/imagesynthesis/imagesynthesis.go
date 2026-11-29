// Package imagesynthesis is the codec of DashScope's asynchronous text-to-image task API,
// dashscope.image_synthesis: POST /api/v1/services/aigc/text2image/image-synthesis with
// X-DashScope-Async: enable starts a task; GET /api/v1/tasks/{task_id} polls it. Models: wan2.5-t2i-preview,
// wan2.2-t2i-flash, wan2.2-t2i-plus, wanx2.1-t2i-turbo, wanx2.1-t2i-plus, wanx2.0-t2i-turbo.
//
// Read from https://help.aliyun.com/zh/model-studio/text-to-image-v2-api-reference (checked 2026-11-18):
// request (input.prompt, input.negative_prompt; parameters size as W*H, n, prompt_extend, watermark,
// seed), start, poll (succeeded, failed, partly failed, expired) and error bodies.
//
// The request takes text only; negative_prompt, prompt_extend and watermark stay in Extra. The answer is
// the results form of package dsimage: each result's actual_prompt (the rewritten prompt) is the image's
// RevisedPrompt, a failed result an image without media whose code and message stay in its Extra.
package imagesynthesis

import (
	"fmt"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsimage"
	"github.com/Bowl42/modelwire/neutral"
)

// Path is relative to the host, the base URL of DashScope's native APIs.
const (
	Name = "dashscope.image_synthesis"
	Path = "api/v1/services/aigc/text2image/image-synthesis"
)

// ImageSynthesis is the DashScope image synthesis API (dashscope.image_synthesis).
var ImageSynthesis = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the dashscope.image_synthesis codec.
type codec struct{}

// DecodeUsage reads a usage object as the answer decoder does (dsimage.DecodeUsage; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := dsimage.DecodeUsage(Name, raw)
	return u, "", err
}

var (
	_ wire.ImageCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// CheckRequest reports the inputs text-to-image cannot take (any), that it requires a prompt, and what
// package dsimage reports.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	gone := dsimage.Check(Name, r, opt, d)
	wire.UnnamedInputs(d, r.Inputs)
	for i, in := range r.Inputs {
		if !gone[i] {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "DashScope text-to-image takes no %s %s input", in.Kind, in.Role))
		}
	}
	if r.Prompt == "" {
		d.Add(wire.Issue{Code: "prompt_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "prompt", Message: "DashScope text-to-image requires a prompt"})
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Prompt == "" {
		return nil, fmt.Errorf("%s: no prompt", Name)
	}
	var b dsapi.EnvelopeBuilder
	b.Input.Set("prompt", r.Prompt)
	dsimage.EncodeParameters(r, &b.Parameters)
	return &wire.Outbound{Method: "POST", Path: Path, Headers: dsimage.Headers(),
		Body: body.Bytes(b.Bytes(r.Model, r.Extra, Name))}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	if err := dsimage.CheckPath(Name, Path, w); err != nil {
		return nil, err
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.ImageRequest{Model: e.Model, Prompt: e.Input.String("prompt")}
	if err := dsimage.DecodeParameters(Name, e, r); err != nil {
		return nil, err
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return dsimage.Peek(w) }

func (codec) EncodePoll(id string) *wire.Outbound { return dsapi.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return dsapi.DecodePoll(w) }

// DecodeResponse reads a task's start or a poll's answer.
func (codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	return dsimage.DecodeResponse(Name, w)
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r, opt)
	if err == nil {
		wire.Unread(c.Name(), r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	return dsimage.EncodeResponse(Name, dsimage.FormResults, r)
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }
