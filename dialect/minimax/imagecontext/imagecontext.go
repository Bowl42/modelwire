// Package imagecontext is the codec of MiniMax's image prompt enhancement, minimax.image_context_ir:
// POST /v1/h3_image_context_ir (MiniMax-H3-Image) runs the prompt enhancement of image generation on its
// own and answers with the enhanced prompt, the aspect ratio it chose, and the usage: what enhancement
// consumed, counted as input text tokens.
//
// Reference images (1 to 16) make it enhance for an image edit; area is the neutral Resolution (1K, 2K,
// 4K).
//
// Sources (checked 2026-11-18): https://platform.minimax.io/docs/api-reference/image-generation-h3-context-ir.md
// (its OpenAPI document and examples), https://platform.minimax.io/docs/guides/image-generation.md .
package imagecontext

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "minimax.image_context_ir"
	// Path is relative to https://api.minimax.io (https://api.minimax.cn).
	Path = "v1/h3_image_context_ir"
)

// ImageContext is the MiniMax image context API (minimax.image_context_ir).
var ImageContext = apis.New[neutral.ImageRequest, neutral.PromptRevision, dialect.NoEvent](codec{})

// codec is the minimax.image_context_ir codec.
type codec struct{}

// DecodeUsage reads a usage object as the response decoder does (mmwire.ReadTokens; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := mmwire.ReadTokens(raw, Name)
	return u, "", err
}

var _ wire.ImagePromptCodec = codec{}

func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

func (codec) Name() string { return Name }

// CheckRequest reports what the prompt enhancement body has no place for: input names, inputs other than
// images to enhance for (a source image goes as a reference image, the one kind images holds), and the
// fields it has none for; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	for i, in := range r.Inputs {
		if !takesInput(in) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "prompt enhancement takes reference images only"))
			continue
		}
		wire.RoleAs(d, wire.InputPath(i), in, neutral.RoleReference, "images")
	}
	wire.UnsentFields(d, "prompt enhancement", r, takes)
	if d.Checking() {
		wire.CheckImage(Name, r, opt, d)
	}
}

// takes are the request fields the body carries.
var takes = []string{"model", "prompt", "inputs", "size", "aspect_ratio", "resolution", "extra"}

// takesInput reports whether an input goes in images: a reference (or source) image.
func takesInput(in neutral.MediaInput) bool {
	return in.Kind == "image" && (in.Role == neutral.RoleReference || in.Role == neutral.RoleSource)
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("prompt", r.Prompt)
	var images []json.RawMessage
	for _, in := range r.Inputs {
		if !takesInput(in) {
			continue // CheckRequest reports it
		}
		var ib wirejson.Builder
		ib.Set("image_url", mmwire.Media(in.Media))
		ib.Merge(mediawire.Wire(in.Extra, Name))
		images = append(images, ib.Bytes())
	}
	if images != nil {
		b.Set("images", images)
	}
	for _, f := range []struct{ k, v string }{{"size", r.Size}, {"aspect_ratio", r.AspectRatio}, {"area", r.Resolution}} {
		if f.v != "" {
			b.Set(f.k, f.v)
		}
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.ImageRequest{Model: o.String("model"), Prompt: o.String("prompt"), Size: o.String("size"),
		AspectRatio: o.String("aspect_ratio"), Resolution: o.String("area")}
	var images []map[string]json.RawMessage
	if _, err := o.Take("images", &images); err != nil {
		return nil, fmt.Errorf("images: %w", err)
	}
	for _, x := range images {
		xo := wirejson.Object(x)
		in := neutral.MediaInput{Role: neutral.RoleReference, Kind: "image", Media: mmwire.ParseMedia(xo.String("image_url"))}
		mediawire.Keep(&in.Extra, Name, xo.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, false)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

func (c codec) DecodeResponse(w *wire.Response) (*neutral.PromptRevision, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.PromptRevision{Prompt: o.String("revised_prompt"), AspectRatio: o.String("aspect_ratio"), Origin: Name}
	if _, err := o.Take("created", &r.Created); err != nil {
		return nil, err
	}
	if raw, ok := o.TakeRaw("usage"); ok {
		if r.Usage, err = mmwire.ReadTokens(raw, Name); err != nil {
			return nil, err
		}
		if r.Usage != nil {
			r.Usage.Raw = raw
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) EncodeResponse(r *neutral.PromptRevision, opt wire.ResponseOptions) (*wire.Response, error) {
	var b wirejson.Builder
	if r.Created != 0 {
		b.Set("created", r.Created)
	}
	b.Set("revised_prompt", r.Prompt)
	if r.AspectRatio != "" {
		b.Set("aspect_ratio", r.AspectRatio)
	}
	if r.Usage != nil {
		b.Set("usage", mmwire.WriteTokens(r.Usage, Name))
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeTyped(Name, e) }
