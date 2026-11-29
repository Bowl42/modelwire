// Package models is the codec of the Anthropic Models API, anthropic.models: list (GET v1/models) and get
// (GET v1/models/{model_id}, which also resolves an alias), relative to the base URL
// https://api.anthropic.com.
//
// Wire format read from the API reference (checked 2026-11-19):
// https://platform.claude.com/docs/en/api/models/list and
// https://platform.claude.com/docs/en/api/models/retrieve : the list takes after_id, before_id and limit
// (and lifecycle, kept in Extra) and answers {data, first_id, has_more, last_id}; a model is {type:
// "model", id, display_name, created_at (RFC 3339), lifecycle, line, max_input_tokens, max_tokens,
// deprecated_at, retires_at, capabilities}. capabilities, whose shape is Anthropic's own, stays in Extra.
// created_at becomes Created (Unix seconds); a value that does not come back the same from seconds
// (fractions of a second, an offset) is kept in Extra and written back as it came. The request carries
// the anthropic-version header (dialect.WithAPIVersion, else the Messages API's default).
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
	"time"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/modelwire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "anthropic.models"
	Path = "v1/models"
)

// Models is the Anthropic model listings (anthropic.models).
var Models = apis.New[neutral.ModelsRequest, neutral.ModelList, dialect.NoEvent](codec{})

// codec is the anthropic.models codec.
type codec struct{}

var _ wire.ModelsCodec = codec{}

func (codec) Name() string { return Name }

func (codec) RequestIDHeader() string { return "request-id" }

var page = modelwire.Page{Limit: "limit", After: "after_id", Before: "before_id"}

// CheckRequest reports what a models request holds that the Models API has no place for: the API keeps
// one listing, pages by limit, after_id and before_id, and a retrieval takes no query.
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
	v := opt.APIVersion
	if v == "" {
		v = anthropic.Version
	}
	h := http.Header{anthropic.VersionHeader: {v}}
	if r.ID != "" {
		return &wire.Outbound{Method: "GET", Path: Path + "/" + url.PathEscape(r.ID), Headers: h}, nil
	}
	return &wire.Outbound{Method: "GET", Path: Path + modelwire.EncodeQuery(Name, page, r, func(string, string) {}), Headers: h}, nil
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
	if b := modelwire.Bool(o, "has_more"); b != nil {
		l.HasMore = *b
	}
	l.First = modelwire.Str(o, "first_id")
	l.Last = modelwire.Str(o, "last_id")
	modelwire.Keep(&l.Extra, Name, o)
	return l, nil
}

func decodeModel(raw json.RawMessage) (neutral.ModelInfo, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.ModelInfo{}, fmt.Errorf("%s model: %w", Name, err)
	}
	m := neutral.ModelInfo{ID: modelwire.Str(o, "id")}
	if typ := modelwire.Str(o, "type"); typ != "" && typ != "model" {
		o["type"] = mustJSON(typ)
	}
	m.DisplayName = modelwire.Str(o, "display_name")
	if s := modelwire.Str(o, "created_at"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err == nil {
			m.Created = t.Unix()
		}
		if err != nil || formatTime(m.Created) != s {
			o["created_at"] = mustJSON(s)
		}
	}
	m.Lifecycle = modelwire.Str(o, "lifecycle")
	m.Line = modelwire.Str(o, "line")
	m.InputTokenLimit = modelwire.Int(o, "max_input_tokens")
	m.OutputTokenLimit = modelwire.Int(o, "max_tokens")
	m.DeprecatedAt = modelwire.Str(o, "deprecated_at")
	m.RetiresAt = modelwire.Str(o, "retires_at")
	modelwire.Keep(&m.Extra, Name, o)
	return m, nil
}

func formatTime(sec int64) string { return time.Unix(sec, 0).UTC().Format(time.RFC3339) }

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
	if l.Next != "" {
		opt.Lost("listing_shape", "next", "the Models API pages by first_id and last_id; it has no next page token")
	}
	if l.Total != nil {
		opt.Lost("listing_shape", "total", "the Models API has no total")
	}
	data := make([]json.RawMessage, len(l.Models))
	for i, m := range l.Models {
		data[i] = encodeModel(m, opt, fmt.Sprintf("models[%d].", i))
	}
	var b wirejson.Builder
	b.Set("data", data)
	b.Set("has_more", l.HasMore)
	cursor := func(name, v string) {
		if v != "" {
			b.Set(name, v)
		}
	}
	cursor("first_id", l.First)
	cursor("last_id", l.Last)
	x := l.Extra.Of(Name)
	b.Merge(x)
	for _, k := range []string{"first_id", "last_id"} {
		if !b.Has(k) {
			b.Set(k, nil)
		}
	}
	return wire.JSONResponse(b.Bytes()), nil
}

func encodeModel(m neutral.ModelInfo, opt wire.ResponseOptions, path string) json.RawMessage {
	x := m.Extra.Of(Name)
	var b wirejson.Builder
	b.Set("type", "model")
	b.Set("id", m.ID)
	b.Set("display_name", m.DisplayName)
	if raw, ok := x["created_at"]; ok {
		b.Set("created_at", raw)
	} else {
		b.Set("created_at", formatTime(m.Created))
	}
	modelwire.SetStr(&b, "lifecycle", m.Lifecycle)
	modelwire.SetStr(&b, "line", m.Line)
	modelwire.SetInt(&b, "max_input_tokens", m.InputTokenLimit)
	modelwire.SetInt(&b, "max_tokens", m.OutputTokenLimit)
	modelwire.SetStr(&b, "deprecated_at", m.DeprecatedAt)
	modelwire.SetStr(&b, "retires_at", m.RetiresAt)
	b.Merge(x)
	modelwire.Unwritten(m, opt, Name, path, "display_name", "created", "lifecycle", "line", "input_token_limit",
		"output_token_limit", "deprecated_at", "retires_at")
	return b.Bytes()
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func messages() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](anthropic.Name)
	if err != nil {
		panic(err)
	}
	return c
}

// DecodeError reads the Anthropic error body, as the Messages API has it.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	e := messages().DecodeError(w)
	e.Origin = Name
	return e
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	x := *e
	if x.Origin == Name {
		x.Origin = anthropic.Name
	}
	return messages().EncodeError(&x)
}

// ReadMeta reads the rate-limit headers Anthropic documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.Anthropic(h)
	return m
}

// BetaHeader is the list header the API turns on beta features with.
func (codec) BetaHeader() string { return anthropic.BetaHeader }
