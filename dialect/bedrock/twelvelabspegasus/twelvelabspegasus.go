// Package twelvelabspegasus is the codec of TwelveLabs Pegasus bodies on Amazon Bedrock InvokeModel
// (bedrock.twelvelabs_pegasus), read from
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-pegasus.html (checked
// 2026-11-18): a body {inputPrompt, mediaSource: {base64String | s3Location: {uri, bucketOwner}},
// temperature, responseFormat: {jsonSchema}, maxOutputTokens}, a response {message, finishReason}. A
// request is one user message: its text the prompt, its one video the media source (bytes, or an s3://
// URL). The page names InvokeModelWithResponseStream but documents no chunk format, so the dialect has
// no stream here: its API does not stream (Streams is false).
package twelvelabspegasus

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "bedrock.twelvelabs_pegasus"

// Pegasus is TwelveLabs Pegasus bodies on Bedrock (bedrock.twelvelabs_pegasus).
var Pegasus = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

// codec is the bedrock.twelvelabs_pegasus codec.
type codec struct{}

var _ wire.Endpoint[neutral.Request, neutral.Response] = codec{}

func (codec) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (codec) Name() string { return Name }

type s3Location struct {
	URI         string `json:"uri"`
	BucketOwner string `json:"bucketOwner,omitempty"`
}

// CheckRequest reports what keeps a request from being a Pegasus body: a model id for the path, no
// stream, one user message of texts (joined into the prompt) and one video (bytes or an s3:// URL), the
// fields the body has no place for; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	runtime.NoStream(d, Name, r.Stream)
	runtime.CheckFields(d, Name, r, opt, "temperature", "max_output_tokens", "output", "stream")
	if runtime.CheckOneTurn(d, r) {
		ps := r.Messages[0].Parts
		at := func(j int) string { return fmt.Sprintf("messages[0].parts[%d]", j) }
		var texts []int
		video := false
		for j := range ps {
			p := &ps[j]
			if wire.ForeignPart(*p, Name, opt.Dialect) {
				continue // the whole part goes (Foreign)
			}
			pat := func() string { return at(j) }
			switch {
			case p.Type == neutral.PartText:
				texts = append(texts, j)
			case p.Type == neutral.PartVideo && !video:
				video = true
				if m := p.Media; m == nil || m.Data == nil && !strings.HasPrefix(m.URL, "s3://") {
					d.Add(wire.Issue{Code: "media_source_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(j),
						Message: "the video goes as bytes or an s3:// URL"})
					continue
				}
				sent := []string{"data", "mime_type"}
				if p.Media.Data == nil {
					sent = []string{"url", "mime_type"}
				}
				wire.UnsentMedia(d, pat, "a Pegasus media source", p.Media, sent...)
			default:
				d.Add(wire.Unrep("part_"+string(p.Type), at(j), wire.ImpactRemovesInput, "the body takes a prompt and one video; it has no place for this %s part", p.Type))
				continue
			}
			runtime.Cache(d, pat, p)
		}
		wire.JoinTexts(d, at, ps, texts, "", "the prompt")
		if !video {
			d.Add(wire.Issue{Code: "video_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "messages[0].parts",
				Message: "the body requires a video (mediaSource)"})
		}
	}
	if o := r.Output; o != nil {
		switch {
		case o.Type == "json_schema" && o.Schema != nil:
			if o.Name != "" {
				d.Add(wire.Unrep("field_unrepresentable", "output.name", wire.ImpactRemovesMetadata, "the body's response format has no name"))
			}
			if o.Strict != nil {
				d.Add(wire.Unrep("field_unrepresentable", "output.strict", wire.ImpactRemovesSetting, "the body's response format has no strict setting"))
			}
		case o.Type != "text":
			d.Add(wire.Unrep("output_format_unrepresentable", "output", wire.ImpactChangesGenerationControl, "the body takes a JSON schema only"))
		}
	}
	if d.Checking() {
		wire.CheckChat(Name, r, opt, d)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil || r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", Name)
	}
	if r.Stream {
		return nil, fmt.Errorf("%s: AWS documents no stream format for these bodies; send the request without stream", Name)
	}
	m, err := runtime.OneTurn(Name, r)
	if err != nil {
		return nil, err
	}
	var prompt string
	var source json.RawMessage
	for i, p := range m.Parts {
		switch {
		case p.Type == neutral.PartText:
			prompt += p.Text
		case p.Type == neutral.PartVideo && source == nil && p.Media != nil && p.Media.Data != nil:
			source = runtime.MustJSON(map[string]string{"base64String": base64.StdEncoding.EncodeToString(p.Media.Data)})
		case p.Type == neutral.PartVideo && source == nil && p.Media != nil && strings.HasPrefix(p.Media.URL, "s3://"):
			loc := s3Location{URI: p.Media.URL}
			if raw := p.Extra.Of(Name)["bucketOwner"]; raw != nil {
				_ = json.Unmarshal(raw, &loc.BucketOwner)
			}
			source = runtime.MustJSON(map[string]s3Location{"s3Location": loc})
		case p.Type == neutral.PartVideo && source == nil:
			return nil, fmt.Errorf("%s: messages[0].parts[%d]: the video goes as bytes or an s3:// URL", Name, i)
		}
	}
	if source == nil {
		return nil, fmt.Errorf("%s: the request has no video (mediaSource is required)", Name)
	}
	var b wirejson.Builder
	b.Set("inputPrompt", prompt)
	b.Set("mediaSource", source)
	if r.Temperature != nil {
		b.Set("temperature", *r.Temperature)
	}
	if r.MaxOutputTokens != nil {
		b.Set("maxOutputTokens", *r.MaxOutputTokens)
	}
	if o := r.Output; o != nil && o.Type == "json_schema" && o.Schema != nil {
		b.Set("responseFormat", map[string]json.RawMessage{"jsonSchema": o.Schema})
	}
	b.Merge(r.Extra.Of(Name))
	// the body's thinking fields, where the registry lists any for the dialect
	thinking, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	for _, f := range thinking {
		b.SetPath(f.Path, f.Value)
	}
	return wire.WithHeaders(runtime.InvokeRequest(r.Model, false, b.Bytes()), wire.FeatureHeaders(Name, r, opt, nil)), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	if err != nil {
		return nil, err
	}
	if stream {
		return nil, fmt.Errorf("%s: AWS documents no stream format for these bodies", Name)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.Request{Model: model}
	parts := []neutral.Part{{Type: neutral.PartText, Text: o.String("inputPrompt")}}
	if raw, ok := o.TakeRaw("mediaSource"); ok {
		var src struct {
			Base64 *string     `json:"base64String"`
			S3     *s3Location `json:"s3Location"`
		}
		if err := json.Unmarshal(raw, &src); err != nil {
			return nil, fmt.Errorf("mediaSource: %w", err)
		}
		v := neutral.Part{Type: neutral.PartVideo}
		switch {
		case src.Base64 != nil:
			data, err := base64.StdEncoding.DecodeString(*src.Base64)
			if err != nil {
				return nil, fmt.Errorf("mediaSource.base64String: %w", err)
			}
			v.Media = &neutral.Media{MIMEType: http.DetectContentType(data), Data: data}
		case src.S3 != nil:
			v.Media = &neutral.Media{URL: src.S3.URI}
			if src.S3.BucketOwner != "" {
				v.Extra.Set(Name, "bucketOwner", runtime.MustJSON(src.S3.BucketOwner))
			}
		default:
			return nil, fmt.Errorf("mediaSource: neither base64String nor s3Location")
		}
		parts = append(parts, v)
	}
	r.Messages = []neutral.Message{{Role: neutral.RoleUser, Parts: parts}}
	var f float64
	if ok, _ := o.Take("temperature", &f); ok {
		v := f
		r.Temperature = &v
	}
	var n int
	if ok, _ := o.Take("maxOutputTokens", &n); ok {
		r.MaxOutputTokens = &n
	}
	if raw, ok := o["responseFormat"]; ok {
		var rf map[string]json.RawMessage
		if json.Unmarshal(raw, &rf) == nil && len(rf) == 1 && rf["jsonSchema"] != nil {
			delete(o, "responseFormat")
			r.Output = &neutral.OutputFormat{Type: "json_schema", Schema: rf["jsonSchema"]}
		}
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	return wire.Peek{Model: model, Stream: stream}, err
}

func stopReason(s string) neutral.StopReason {
	switch s {
	case "stop":
		return neutral.StopEnd
	case "length":
		return neutral.StopMaxTokens
	case "":
		return ""
	}
	return neutral.StopOther
}

func (codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	if _, ok := o["message"]; !ok {
		return nil, fmt.Errorf("%s: the body is not a Pegasus response: %s", Name, w.Body)
	}
	r := &neutral.Response{Origin: Name, Parts: []neutral.Part{{Type: neutral.PartText, Text: o.String("message")}}}
	fr := o.String("finishReason")
	r.StopReason, r.StopDetail = stopReason(fr), fr
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	var text string
	for _, p := range resp.Parts {
		if p.Type == neutral.PartText {
			text += p.Text
		}
	}
	fr := resp.StopDetail
	if fr == "" || stopReason(fr) != resp.StopReason {
		fr = "stop"
		if resp.StopReason == neutral.StopMaxTokens || resp.StopReason == neutral.StopContextFull {
			fr = "length"
		}
	}
	var b wirejson.Builder
	b.Set("message", text)
	b.Set("finishReason", fr)
	b.Merge(resp.Extra.Of(Name))
	wire.UnwrittenText(resp, opt, "the message")
	writes := wire.StopDetailWrites(resp, fr)
	if stopReason(fr) == resp.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "finishReason has no value for stop reason %s", resp.StopReason)
	}
	wire.Unwritten([]string{Name}, resp, opt, writes...)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return runtime.DecodeError(Name, w) }
func (codec) EncodeError(e *neutral.Error) *wire.Response { return runtime.EncodeError(Name, e) }
