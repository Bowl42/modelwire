// Package tokenizer is the codec of Zhipu's token counter, zhipu.tokenizer: POST /tokenizer counts the
// input of a chat request (model, messages, tools) and answers with its usage: prompt_tokens,
// image_tokens, video_tokens and total_tokens.
//
// The messages and tools are Chat Completions', which the openai.chat_completions codec renders: the
// request's Request is encoded through it, and the fields the tokenizer does not take are issues of the
// check. The counted request's Extra is that codec's.
//
// Sources (checked 2026-11-18): https://docs.bigmodel.cn/api-reference/模型-api/文本分词器 ,
// https://docs.z.ai/api-reference/tools/tokenizer , and the OpenAPI documents behind them
// (https://docs.bigmodel.cn/openapi/openapi.json, https://docs.z.ai/openapi.json).
package tokenizer

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Bowl42/modelwire/catalog"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	_ "github.com/Bowl42/modelwire/dialect/openai/chat" // the messages' codec
	"github.com/Bowl42/modelwire/dialect/zhipu/internal/zpwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "zhipu.tokenizer"
	// Path is relative to https://open.bigmodel.cn/api/paas/v4.
	Path = "tokenizer"
	chat = "openai.chat_completions"
)

// Tokenizer is the Zhipu tokenizer API (zhipu.tokenizer).
var Tokenizer = apis.New[neutral.CountTokensRequest, neutral.CountTokensResponse, dialect.NoEvent](codec{})

// codec is the zhipu.tokenizer codec.
type codec struct{}

var _ wire.CountTokensCodec = codec{}

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

func chatCodec() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](chat)
	if err != nil {
		panic(err)
	}
	return c
}

// takes lists the fields of the tokenizer's body.
var takes = map[string]bool{"model": true, "messages": true, "tools": true, "request_id": true, "user_id": true}

// CheckRequest reports what keeps a request from being sent as it is: the chat request as the Chat
// Completions codec, which renders it, checks it for this dialect (paths under request.), and its fields
// the tokenizer does not take (model, messages and tools are what it counts).
func (codec) CheckRequest(r *neutral.CountTokensRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	if r.Request == nil {
		d.Add(wire.Issue{Code: "request_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "request", Message: "no chat request to count"})
		return
	}
	sub := &wire.Diagnosis{Check: d.Checking()}
	chatCodec().CheckRequest(r.Request, opt.As(Name), sub)
	before := len(sub.Issues)
	wire.UnsentFields(sub, "the tokenizer", r.Request, []string{"model", "messages", "system", "tools"}, "extra", "features")
	keep := sub.Issues[:before]
	for _, is := range sub.Issues[before:] {
		if !reported(sub.Issues[:before], is.Path) {
			keep = append(keep, is)
		}
	}
	sub.Issues = keep
	for i, t := range r.Request.Tools {
		if t.Builtin != "" && t.Raw == nil && !typedEntry(t.Config[chat]) && !modelTyped(opt.Model, t) {
			// Chat Completions sends such a tool as a body field of its own (web_search_options), which the
			// tokenizer's body has no place for; a tool entry of a type the model names goes in tools
			sub.Add(wire.Unrep("builtin_tool_unrepresentable", fmt.Sprintf("tools[%d]", i), wire.ImpactRemovesTool,
				"the tokenizer takes built-in %s only as a tool entry of a type the model names; the catalog names none", t.Builtin))
		}
	}
	d.Merge("request.", sub)
}

// typedEntry reports whether a built-in tool's settings are a tool entry of its own ({"type": ...}).
func typedEntry(cfg json.RawMessage) bool {
	var h struct {
		Type string `json:"type"`
	}
	return cfg != nil && json.Unmarshal(cfg, &h) == nil && h.Type != ""
}

// modelTyped reports whether the model names a tool type for a built-in tool.
func modelTyped(m *catalog.Model, t neutral.Tool) bool {
	if m == nil || m.Tools == nil {
		return false
	}
	bt, ok := m.Tools.BuiltinFor(t.Builtin, t.Client)
	return ok && len(bt.Types) > 0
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

// EncodeRequest renders the chat request to count as it is (CheckRequest says what it must hold): the
// body's fields the tokenizer does not take have no place, except those the request keeps in Extra.
func (codec) EncodeRequest(r *neutral.CountTokensRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Request == nil {
		return nil, errors.New(Name + ": no chat request to count")
	}
	req := *r.Request
	if r.Model != "" {
		req.Model = r.Model
	}
	w, err := chatCodec().EncodeRequest(&req, opt.As(Name))
	if err != nil {
		return nil, err
	}
	o, err := wirejson.Parse(w.Body.Flat())
	if err != nil {
		return nil, err
	}
	kept := req.Extra.Of(chat) // fields that came with a tokenizer request
	for k := range o {
		if _, ok := kept[k]; !takes[k] && !ok {
			delete(o, k)
		}
	}
	if r.User != "" {
		o["user_id"] = mediawire.JSON(r.User)
	}
	for k, v := range mediawire.Wire(r.Extra, Name) {
		o[k] = v
	}
	b, _ := json.Marshal(o)
	return zpwire.JSONRequest(Path, b), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.CountTokensRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.CountTokensRequest{User: o.String("user_id")}
	b, _ := json.Marshal(o)
	if r.Request, err = chatCodec().DecodeRequest(&wire.Inbound{Method: "POST", Body: b}); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r.Model = r.Request.Model
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	m, err := zpwire.Model(w.Body)
	return wire.Peek{Model: m}, err
}

// modalities are the usage fields counting one modality.
var modalities = []struct{ field, modality string }{{"image_tokens", "image"}, {"video_tokens", "video"}}

// DecodeResponse reads the count: total_tokens is the count, image_tokens and video_tokens split it by
// modality; prompt_tokens stays in the count's Extra (the reference does not say whether it is the text
// alone).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.CountTokensResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.CountTokensResponse{Model: o.String("model"), Origin: Name}
	if _, err := o.Take("created", &r.Created); err != nil {
		return nil, err
	}
	n := neutral.TokenCount{}
	if raw, ok := o.TakeRaw("usage"); ok {
		u, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
		var total float64
		if ok, err := u.Take("total_tokens", &total); err != nil {
			return nil, err
		} else if !ok {
			mediawire.SetMark(&n.Extra, Name, "total_tokens", "-")
		}
		n.Tokens = int(total)
		for _, m := range modalities {
			var v float64
			if ok, err := u.Take(m.field, &v); err != nil {
				return nil, err
			} else if ok {
				if n.ByModality == nil {
					n.ByModality = map[string]int{}
				}
				n.ByModality[m.modality] = int(v)
			}
		}
		mediawire.Keep(&n.Extra, Name, u.Rest())
		r.Count = &n
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) EncodeResponse(r *neutral.CountTokensResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var b wirejson.Builder
	if r.Created != 0 {
		b.Set("created", r.Created)
	}
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	if n := r.Count; n != nil {
		var u wirejson.Builder
		for k, v := range n.Extra.Of(Name) {
			if k == "prompt_tokens" {
				u.Set(k, v)
			}
		}
		for _, m := range modalities {
			if v, ok := n.ByModality[m.modality]; ok {
				u.Set(m.field, v)
			}
		}
		if mediawire.Mark(n.Extra, Name, "total_tokens") != "-" {
			u.Set("total_tokens", n.Tokens)
		}
		u.Merge(mediawire.Wire(n.Extra, Name))
		b.Set("usage", json.RawMessage(u.Bytes()))
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return zpwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return zpwire.Encode(Name, e) }
