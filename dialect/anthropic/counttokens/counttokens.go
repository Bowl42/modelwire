// Package counttokens is the codec of Anthropic's token count, anthropic.count_tokens (POST
// /v1/messages/count_tokens): a Messages request without its generation settings in, the tokens of its
// input out.
//
// Wire format read from https://platform.claude.com/docs/en/api/messages-count-tokens, checked 2026-11-25.
// The body is a Messages request's model, messages, system, tools, tool_choice, thinking, cache_control,
// output_config and speed, so the anthropic.messages codec writes and reads it; the answer is
// {"input_tokens": n}; errors are the Messages API's.
package counttokens

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "anthropic.count_tokens"
	// Path is relative to https://api.anthropic.com.
	Path = "v1/messages/count_tokens"
)

// CountTokens is the Anthropic token count API (anthropic.count_tokens).
var CountTokens = apis.New[neutral.CountTokensRequest, neutral.CountTokensResponse, dialect.NoEvent](codec{})

// codec is the anthropic.count_tokens codec.
type codec struct{}

var _ wire.CountTokensCodec = codec{}

func (codec) RequestIDHeader() string { return "request-id" }

// ReadMeta reads the rate-limit headers Anthropic documents (internal/ratelimit), as the Messages API's.
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.Anthropic(h)
	return m
}

// BetaHeader is the list header the API turns on beta features with.
func (codec) BetaHeader() string { return anthropic.BetaHeader }

func (codec) Name() string { return Name }

// takes are the members of a Messages body the count takes (the reference's request body).
var takes = []string{"model", "messages", "system", "tools", "tool_choice", "thinking", "cache_control", "output_config", "speed"}

// fields are the neutral request's fields the count carries: the conversation and its tools, what
// changes how the input is read (thinking, an output format, the fast mode), and what goes as headers
// (features) or in its Extra.
var fields = []string{"model", "system", "messages", "tools", "tool_choice", "parallel_tool_calls", "thinking", "output", "features", "extra"}

func messages() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](anthropic.Name)
	if err != nil {
		panic(err)
	}
	return c
}

// CheckRequest reports what keeps a request from being sent as it is: its chat request as the Messages
// API takes it (anthropic.messages' check, paths under request.), without the generation settings the
// count has no place for (max_output_tokens, sampling, stop sequences, stream, metadata), nor a member of
// the Messages dialect's Extra the count does not take; no user of the count itself; checking, what the
// catalog says of the model.
func (codec) CheckRequest(req *neutral.CountTokensRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", req.Extra, Name)
	if req.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "Anthropic's token count does not take it"))
	}
	if req.Request == nil {
		d.Add(wire.Issue{Code: "request_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "request", Message: "no chat request to count"})
	} else {
		sub := &wire.Diagnosis{}
		cr := countable(req)
		messages().CheckRequest(&cr, opt, sub)
		wire.UnsentFields(sub, "Anthropic's token count", req.Request, fields, "service_mode")
		if m := req.Request.ServiceMode; m != "" && m != "fast" {
			// the fast mode is the count's speed; another mode (a service tier) has no place in it
			sub.Add(wire.Unrep("field_unrepresentable", "service_mode", wire.ImpactRemovesSetting,
				"Anthropic's token count takes the fast mode (speed) only"))
		}
		for _, k := range wire.SortedKeys(req.Request.Extra.Of(anthropic.Name)) {
			if !wirejson.Private(k) && !took(k) {
				sub.Add(wire.Unrep("field_unrepresentable", "extra["+anthropic.Name+"]["+k+"]", wire.ImpactRemovesSetting,
					"Anthropic's token count takes %v only", takes))
			}
		}
		d.Merge("request.", sub)
	}
	if d.Checking() && req.Request != nil {
		// the catalog's facts of what is sent: the chat request as the count renders it
		cr := countable(req)
		cr.MaxOutputTokens = nil
		if cr.ServiceMode != "fast" {
			cr.ServiceMode = ""
		}
		c := *req
		c.Request = &cr
		wire.CheckCountTokens(anthropic.Name, &c, opt, d)
	} else if d.Checking() {
		wire.CheckCountTokens(anthropic.Name, req, opt, d)
	}
}

func took(k string) bool {
	for _, t := range takes {
		if t == k {
			return true
		}
	}
	return false
}

// countable is the request's chat request as the Messages codec renders it for the count: its model the
// count's where it names one, and a max_tokens (which the Messages body requires and the count has no
// place for; it is not sent).
func countable(req *neutral.CountTokensRequest) neutral.Request {
	cr := *req.Request
	if req.Model != "" {
		cr.Model = req.Model
	}
	one := 1
	cr.MaxOutputTokens, cr.Temperature, cr.TopP, cr.TopK, cr.Stop, cr.Stream = &one, nil, nil, nil, nil, false
	cr.User, cr.Metadata, cr.InferenceGeo = "", nil, ""
	if cr.ServiceMode != "fast" {
		cr.ServiceMode = "" // a service tier is no member of the count (CheckRequest reports it)
	}
	return cr
}

// EncodeRequest renders the count's body from its chat request as the Messages codec renders it, the
// members the count takes only, with the Messages API's headers (its version, the betas its features
// need).
func (codec) EncodeRequest(r *neutral.CountTokensRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Request == nil {
		return nil, fmt.Errorf("%s: no chat request to count", Name)
	}
	cr := countable(r)
	w, err := messages().EncodeRequest(&cr, opt)
	if err != nil {
		return nil, err
	}
	o, err := wirejson.Parse(w.Body.Flat())
	if err != nil {
		return nil, err
	}
	var b wirejson.Builder
	for _, k := range takes {
		if v, ok := o[k]; ok {
			b.Set(k, v)
		}
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	w.Path, w.Body = Path, ibody.Bytes(b.Bytes())
	return w, nil
}

// DecodeRequest reads a count's body as the Messages codec reads a request (its generation settings,
// which the body does not carry, unset); members of the body the count does not take are kept in the
// count's Extra.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.CountTokensRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	body := map[string]json.RawMessage{}
	for _, k := range takes {
		if v, ok := o.TakeRaw(k); ok {
			body[k] = v
		}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	cr, err := messages().DecodeRequest(&wire.Inbound{Method: "POST", Path: "v1/messages", Headers: w.Headers, Body: b})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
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

// DecodeResponse reads {"input_tokens": n}: one count, of the request's input.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.CountTokensResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	count := neutral.TokenCount{}
	ok, err := o.Take("input_tokens", &count.Tokens)
	if err != nil {
		return nil, fmt.Errorf("input_tokens: %w", err)
	}
	if !ok {
		return nil, fmt.Errorf("%s response: no input_tokens", Name)
	}
	r := &neutral.CountTokensResponse{Count: &count, Origin: Name}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) EncodeResponse(r *neutral.CountTokensResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if r.Count == nil {
		return nil, fmt.Errorf("%s answers with a count; the response has none", Name)
	}
	var b wirejson.Builder
	b.Set("input_tokens", r.Count.Tokens)
	b.Merge(r.Count.Extra.Of(Name))
	b.Merge(r.Extra.Of(Name))
	return wire.JSONResponse(b.Bytes()), nil
}

// DecodeError reads the Messages API's errors ({"type": "error", "error": {type, message}}), as
// anthropic.messages reads them (Origin and Extra that dialect's).
func (codec) DecodeError(w *wire.Response) *neutral.Error { return messages().DecodeError(w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return messages().EncodeError(e)
}
