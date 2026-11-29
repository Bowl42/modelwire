// Package tokenizers is the codec of Moonshot's token estimate, moonshot.token_estimate (POST
// /v1/tokenizers/estimate-token-count): a model and the messages of a chat completion request in, the
// tokens they would take out.
//
// Wire format read from https://platform.kimi.ai/docs/api/estimate and the OpenAPI document
// https://platform.kimi.ai/docs/openapi.json (EstimateTokenRequest, EstimateTokenResponse), checked
// 2026-11-18. The messages have the Chat Completions shape ("almost identical to that of chat
// completion"), so the openai.chat_completions codec writes and reads them; the request's other chat
// fields are not taken.
package tokenizers

import (
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "moonshot.token_estimate"
	Path = "v1/tokenizers/estimate-token-count"
)

// TokenEstimate is the Moonshot token estimation API (moonshot.token_estimate).
var TokenEstimate = apis.New[neutral.CountTokensRequest, neutral.CountTokensResponse, dialect.NoEvent](codec{})

// codec is the moonshot.token_estimate codec.
type codec struct{}

var _ wire.CountTokensCodec = codec{}

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

func chatCodec() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](chat.Name)
	if err != nil {
		panic(err)
	}
	return c
}

// CheckRequest reports what keeps a request from being sent as it is: the estimate takes the model and
// the messages of a chat request only (the chat codec's check of those, paths under request.), and no
// user; checking, what the catalog says of the model.
func (codec) CheckRequest(req *neutral.CountTokensRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", req.Extra, Name)
	if req.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "Moonshot's token estimate does not take it"))
	}
	if req.Request == nil {
		d.Add(wire.Issue{Code: "request_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "request", Message: "no chat request to count"})
	} else {
		// the messages are rendered as Chat Completions renders them without a model
		sub := &wire.Diagnosis{}
		chatCodec().CheckRequest(req.Request, wire.EncodeOptions{}, sub)
		before := len(sub.Issues)
		wire.UnsentFields(sub, "Moonshot's token estimate", req.Request, []string{"model", "messages", "system"}, "extra", "features")
		for _, k := range wire.SortedKeys(req.Request.Extra.Of(chat.Name)) {
			if !wirejson.Private(k) {
				p := "extra[" + chat.Name + "][" + k + "]"
				sub.Add(wire.Unrep("field_unrepresentable", p, wire.ImpactRemovesSetting, "Moonshot's token estimate takes the model and the messages only"))
			}
		}
		// what the chat check reported at a path already needs no second issue
		keep := sub.Issues[:before]
		for _, is := range sub.Issues[before:] {
			if !reported(sub.Issues[:before], is.Path) {
				keep = append(keep, is)
			}
		}
		sub.Issues = keep
		d.Merge("request.", sub)
	}
	if d.Checking() {
		wire.CheckCountTokens(chat.Name, req, opt, d)
	}
}

// reported reports whether an issue is at path.
func reported(is []wire.Issue, path string) bool {
	for _, i := range is {
		if i.Path == path {
			return true
		}
	}
	return false
}

// EncodeRequest renders {model, messages} from the request's chat request as it is (CheckRequest says
// what it must hold): the chat request's other fields have no place.
func (codec) EncodeRequest(r *neutral.CountTokensRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Request == nil {
		return nil, fmt.Errorf("%s: no chat request to count", Name)
	}
	model := r.Model
	if model == "" {
		model = r.Request.Model
	}
	cr := *r.Request
	cr.Model = model
	w, err := chatCodec().EncodeRequest(&cr, wire.EncodeOptions{})
	if err != nil {
		return nil, err
	}
	o, err := wirejson.Parse(w.Body.Flat())
	if err != nil {
		return nil, err
	}
	var b wirejson.Builder
	b.Set("model", o["model"])
	b.Set("messages", o["messages"])
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(), Body: ibody.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.CountTokensRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	model, _ := o.TakeRaw("model")
	messages, _ := o.TakeRaw("messages")
	body, _ := json.Marshal(map[string]json.RawMessage{"model": model, "messages": messages})
	cr, err := chatCodec().DecodeRequest(&wire.Inbound{Method: "POST", Path: chat.Path, Body: body})
	if err != nil {
		return nil, fmt.Errorf("%s messages: %w", Name, err)
	}
	r := &neutral.CountTokensRequest{Model: cr.Model, Request: cr}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var p struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(w.Body, &p); err != nil {
		return wire.Peek{}, fmt.Errorf("%s request: %w", Name, err)
	}
	return wire.Peek{Model: p.Model}, nil
}

// DecodeResponse reads {"data": {"total_tokens"}}: one count, for the request.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.CountTokensResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	raw, ok := o.TakeRaw("data")
	if !ok {
		return nil, fmt.Errorf("%s response: no data", Name)
	}
	d, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("data: %w", err)
	}
	count := neutral.TokenCount{}
	if _, err := d.Take("total_tokens", &count.Tokens); err != nil {
		return nil, fmt.Errorf("total_tokens: %w", err)
	}
	mediawire.Keep(&count.Extra, Name, d.Rest())
	r := &neutral.CountTokensResponse{Count: &count, Origin: Name}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) EncodeResponse(r *neutral.CountTokensResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if r.Count == nil {
		return nil, fmt.Errorf("%s answers with a count; the response has none", Name)
	}
	var d wirejson.Builder
	d.Set("total_tokens", r.Count.Tokens)
	d.Merge(r.Count.Extra.Of(Name))
	var b wirejson.Builder
	b.Set("data", json.RawMessage(d.Bytes()))
	b.Merge(r.Extra.Of(Name))
	return wire.JSONResponse(b.Bytes()), nil
}

// DecodeError reads {"error": {message, type, code}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}
