// Package models is the codec of the OpenAI Models API, openai.models: list (GET models) and retrieve
// (GET models/{model}), relative to the base URL https://api.openai.com/v1. OpenAI-compatible APIs serve
// the same shape at the same path under their own base URL.
//
// Wire format read from the API reference (checked 2026-11-19):
// https://developers.openai.com/api/reference/resources/models/methods/list and
// https://developers.openai.com/api/reference/resources/models/methods/retrieve : a list is {"object":
// "list", "data": [model]}, a model {"id", "object": "model", "created", "owned_by", "shutdown_date"}
// (a date, or null when none is announced). The list takes no page parameters.
//
// Fields the neutral form does not model stay in Extra under this dialect's name, null fields as they
// came, so a decoded answer encodes back the same.
package models

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/modelwire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "openai.models"
	Path = "models"
)

// Models is the OpenAI model listings (openai.models).
var Models = apis.New[neutral.ModelsRequest, neutral.ModelList, dialect.NoEvent](codec{})

// codec is the openai.models codec.
type codec struct{}

var _ wire.ModelsCodec = codec{}

func (codec) Name() string { return Name }

func (codec) RequestIDHeader() string { return "x-request-id" }

var page = modelwire.Page{} // the list is not paged

// CheckRequest reports what a models request holds that the Models API has no place for: the API keeps
// one listing, takes no page parameters, and a retrieval takes no query.
func (codec) CheckRequest(r *neutral.ModelsRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	if r.Task != "" {
		d.Add(wire.Unrep("field_unrepresentable", "task", wire.ImpactRemovesSetting, "the Models API keeps one listing"))
	}
	wire.ForeignExtra(d, "", r.Extra, Name)
	if r.ID != "" {
		checkRetrieve(d, r)
		return
	}
	if r.Page != nil {
		modelwire.EncodeQuery(Name, page, r, func(path, msg string) {
			d.Add(wire.Unrep("field_unrepresentable", path, wire.ImpactRemovesSetting, "%s", strings.TrimSuffix(msg, "; removed")))
		})
	}
}

// checkRetrieve reports the listing's parameters on a retrieval, whose path takes no query.
func checkRetrieve(d *wire.Diagnosis, r *neutral.ModelsRequest) {
	if r.Page != nil {
		d.Add(wire.Unrep("field_unrepresentable", "page", wire.ImpactRemovesSetting, "retrieving one model takes no page"))
	}
	if q := r.Extra.Of(Name); len(q) > 0 {
		for _, k := range wire.SortedKeys(q) {
			d.Add(wire.Unrep("field_unrepresentable", "extra["+Name+"]["+k+"]", wire.ImpactRemovesSetting, "retrieving one model takes no query parameter %s", k))
		}
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ModelsRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil {
		return nil, fmt.Errorf("%s: nil request", Name)
	}
	if r.ID != "" {
		return &wire.Outbound{Method: "GET", Path: Path + "/" + url.PathEscape(r.ID)}, nil
	}
	return &wire.Outbound{Method: "GET", Path: Path + modelwire.EncodeQuery(Name, page, r, func(string, string) {})}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ModelsRequest, error) {
	p, q, err := modelwire.Split(w)
	if err != nil {
		return nil, err
	}
	if w.Method != "GET" {
		return nil, fmt.Errorf("%s: no operation %s %s", Name, w.Method, w.Path)
	}
	r := &neutral.ModelsRequest{}
	switch {
	case p == Path:
		return r, modelwire.DecodeQuery(Name, page, q, r)
	case strings.HasPrefix(p, Path+"/") && !strings.Contains(p[len(Path)+1:], "/"):
		r.ID = p[len(Path)+1:]
		return r, nil
	}
	return nil, fmt.Errorf("%s: no operation %s %s", Name, w.Method, w.Path)
}

func (codec) Peek(*wire.Inbound) (wire.Peek, error) { return wire.Peek{}, nil }

func (c codec) DecodeResponse(w *wire.Response) (*neutral.ModelList, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	l := &neutral.ModelList{Origin: Name}
	raw, isList := o["data"]
	if !isList {
		m, err := decodeModel(w.Body)
		if err != nil {
			return nil, err
		}
		l.Models, l.One = []neutral.ModelInfo{m}, true
		return l, nil
	}
	delete(o, "data")
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("%s response: data: %w", Name, err)
	}
	l.Models = []neutral.ModelInfo{}
	for _, it := range items {
		m, err := decodeModel(it)
		if err != nil {
			return nil, err
		}
		l.Models = append(l.Models, m)
	}
	if modelwire.Str(o, "object") != "list" {
		return nil, fmt.Errorf("%s response: not a list", Name)
	}
	modelwire.Keep(&l.Extra, Name, o)
	return l, nil
}

func decodeModel(raw json.RawMessage) (neutral.ModelInfo, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.ModelInfo{}, fmt.Errorf("%s model: %w", Name, err)
	}
	m := neutral.ModelInfo{ID: modelwire.Str(o, "id")}
	if obj := modelwire.Str(o, "object"); obj != "" && obj != "model" {
		o["object"] = mustJSON(obj)
	}
	m.Created = modelwire.Int64(o, "created")
	m.OwnedBy = modelwire.Str(o, "owned_by")
	m.RetiresAt = modelwire.Str(o, "shutdown_date")
	modelwire.Keep(&m.Extra, Name, o)
	return m, nil
}

func (codec) EncodeResponse(l *neutral.ModelList, opt wire.ResponseOptions) (*wire.Response, error) {
	if l == nil {
		return nil, fmt.Errorf("%s: nil response", Name)
	}
	if l.One {
		if len(l.Models) != 1 {
			return nil, fmt.Errorf("%s: a model answer holds one model, not %d", Name, len(l.Models))
		}
		return wire.JSONResponse(encodeModel(l.Models[0], opt, "")), nil
	}
	if l.HasMore || l.Next != "" || l.First != "" || l.Last != "" {
		opt.Lost("listing_shape", "has_more", "the Models API returns the whole list; it has no paging")
	}
	if l.Total != nil {
		opt.Lost("listing_shape", "total", "the Models API has no total")
	}
	data := make([]json.RawMessage, len(l.Models))
	for i, m := range l.Models {
		data[i] = encodeModel(m, opt, fmt.Sprintf("models[%d].", i))
	}
	var b wirejson.Builder
	b.Set("object", "list")
	b.Set("data", data)
	b.Merge(l.Extra.Of(Name))
	return wire.JSONResponse(b.Bytes()), nil
}

func encodeModel(m neutral.ModelInfo, opt wire.ResponseOptions, path string) json.RawMessage {
	var b wirejson.Builder
	b.Set("id", m.ID)
	b.Set("object", "model")
	b.Set("created", m.Created)
	b.Set("owned_by", m.OwnedBy)
	modelwire.SetStr(&b, "shutdown_date", m.RetiresAt)
	b.Merge(m.Extra.Of(Name))
	modelwire.Unwritten(m, opt, Name, path, "id", "created", "owned_by", "retires_at")
	return b.Bytes()
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	status, body := apierror.Encode(Name, e)
	return wire.JSONError(status, body)
}

// ReadMeta reads the rate-limit headers OpenAI documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenAI(h)
	return m
}
