// Package models is the codec of the Gemini API's models methods, google.models: list (GET
// v1beta/models) and get (GET v1beta/models/{model}), relative to the base URL
// https://generativelanguage.googleapis.com.
//
// Wire format read from the API reference (checked 2026-11-19):
// https://aistudio.google.com/api-reference/models (the Model resource),
// https://aistudio.google.com/api-reference/models/list-models : the list takes pageSize and pageToken and
// answers {models, nextPageToken} (the token omitted on the last page); a Model is {name ("models/{model}"),
// baseModelId, version, displayName, description, inputTokenLimit, outputTokenLimit,
// supportedGenerationMethods, temperature, maxTemperature, topP, topK, thinking}. temperature, topP and
// topK are the backend's defaults, kept in Defaults under those names. A name without the "models/" prefix
// is kept as it came.
//
// Fields the neutral form does not model stay in Extra under this dialect's name, so a decoded answer
// encodes back the same.
package models

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/google/generatecontent"
	"github.com/Bowl42/modelwire/internal/modelwire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "google.models"
	Path = generatecontent.APIVersion + "/models"
	// prefix is what a model's resource name starts with.
	prefix = "models/"
)

// Models is the Gemini model listings (google.models).
var Models = apis.New[neutral.ModelsRequest, neutral.ModelList, dialect.NoEvent](codec{})

// codec is the google.models codec.
type codec struct{}

var _ wire.ModelsCodec = codec{}

func (codec) Name() string { return Name }

// RequestIDHeader: the Gemini API documents no request id header.
func (codec) RequestIDHeader() string { return "" }

var page = modelwire.Page{Limit: "pageSize", After: "pageToken"}

// defaults are the Model fields that hold the backend's default for a generationConfig field.
var defaults = []string{"temperature", "topP", "topK"}

// CheckRequest reports what the models methods have no place for: a task (they keep one listing), the
// page settings other than pageSize and pageToken, and a get's page and query fields.
func (codec) CheckRequest(r *neutral.ModelsRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	if r == nil {
		return
	}
	if r.Task != "" {
		d.Add(wire.Unrep("field_unrepresentable", "task", wire.ImpactRemovesSetting, "the models methods keep one listing"))
	}
	if r.ID != "" {
		if r.Page != nil {
			d.Add(wire.Unrep("field_unrepresentable", "page", wire.ImpactRemovesSetting, "a get of one model takes no page"))
		}
		for _, k := range wire.SortedKeys(r.Extra.Of(Name)) {
			d.Add(wire.Unrep("field_unrepresentable", "extra["+Name+"]["+k+"]", wire.ImpactRemovesSetting, "a get of one model takes no query"))
		}
		return
	}
	if pg := r.Page; pg != nil {
		if pg.Before != "" {
			d.Add(wire.Unrep("field_unrepresentable", "page.before", wire.ImpactRemovesSetting, "the listing takes no such page parameter"))
		}
		if pg.Number != nil {
			d.Add(wire.Unrep("field_unrepresentable", "page.number", wire.ImpactRemovesSetting, "the listing does not page by number"))
		}
		if pg.Order != "" {
			d.Add(wire.Unrep("field_unrepresentable", "page.order", wire.ImpactRemovesSetting, "the listing has no order parameter"))
		}
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ModelsRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil {
		return nil, fmt.Errorf("%s: nil request", Name)
	}
	if r.ID != "" {
		return &wire.Outbound{Method: "GET", Path: Path + "/" + url.PathEscape(strings.TrimPrefix(r.ID, prefix))}, nil
	}
	// what the query has no parameter for CheckRequest reports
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
	case strings.HasPrefix(p, Path+"/") && !strings.ContainsAny(p[len(Path)+1:], "/:"):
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
	if _, isModel := o["name"]; isModel {
		m, err := decodeModel(w.Body)
		if err != nil {
			return nil, err
		}
		l.Models, l.One = []neutral.ModelInfo{m}, true
		return l, nil
	}
	l.Models = []neutral.ModelInfo{}
	if raw, ok := o["models"]; ok {
		delete(o, "models")
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("%s response: models: %w", Name, err)
		}
		for _, it := range items {
			m, err := decodeModel(it)
			if err != nil {
				return nil, err
			}
			l.Models = append(l.Models, m)
		}
	}
	l.Next = modelwire.Str(o, "nextPageToken")
	l.HasMore = l.Next != ""
	modelwire.Keep(&l.Extra, Name, o)
	return l, nil
}

func decodeModel(raw json.RawMessage) (neutral.ModelInfo, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.ModelInfo{}, fmt.Errorf("%s model: %w", Name, err)
	}
	var m neutral.ModelInfo
	if name := modelwire.Str(o, "name"); strings.HasPrefix(name, prefix) {
		m.ID = strings.TrimPrefix(name, prefix)
	} else if name != "" {
		m.ID = name
		o["@name"] = json.RawMessage(`true`) // the name came without the prefix
	}
	m.BaseModel = modelwire.Str(o, "baseModelId")
	m.Version = modelwire.Str(o, "version")
	m.DisplayName = modelwire.Str(o, "displayName")
	m.Description = modelwire.Str(o, "description")
	m.InputTokenLimit = modelwire.Int(o, "inputTokenLimit")
	m.OutputTokenLimit = modelwire.Int(o, "outputTokenLimit")
	m.Methods = modelwire.Strings(o, "supportedGenerationMethods")
	m.MaxTemperature = modelwire.Float(o, "maxTemperature")
	m.Thinking = modelwire.Bool(o, "thinking")
	for _, k := range defaults {
		if raw, ok := o[k]; ok && string(raw) != "null" {
			if m.Defaults == nil {
				m.Defaults = map[string]json.RawMessage{}
			}
			m.Defaults[k] = raw
			delete(o, k)
		}
	}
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
	if l.First != "" || l.Last != "" {
		opt.Lost("listing_shape", "first", "the models list pages by nextPageToken; it has no first and last cursors")
	}
	if l.HasMore && l.Next == "" {
		opt.Lost("listing_shape", "has_more", "the models list says more pages follow only by a nextPageToken; there was none")
	}
	if l.Total != nil {
		opt.Lost("listing_shape", "total", "the models list has no total")
	}
	data := make([]json.RawMessage, len(l.Models))
	for i, m := range l.Models {
		data[i] = encodeModel(m, opt, fmt.Sprintf("models[%d].", i))
	}
	var b wirejson.Builder
	b.Set("models", data)
	modelwire.SetStr(&b, "nextPageToken", l.Next)
	b.Merge(l.Extra.Of(Name))
	return wire.JSONResponse(b.Bytes()), nil
}

func encodeModel(m neutral.ModelInfo, opt wire.ResponseOptions, path string) json.RawMessage {
	var b wirejson.Builder
	if _, bare := m.Extra.Of(Name)["@name"]; bare {
		b.Set("name", m.ID)
	} else {
		b.Set("name", prefix+m.ID)
	}
	b.Set("baseModelId", m.BaseModel)
	b.Set("version", m.Version)
	modelwire.SetStr(&b, "displayName", m.DisplayName)
	modelwire.SetStr(&b, "description", m.Description)
	modelwire.SetInt(&b, "inputTokenLimit", m.InputTokenLimit)
	modelwire.SetInt(&b, "outputTokenLimit", m.OutputTokenLimit)
	modelwire.SetList(&b, "supportedGenerationMethods", m.Methods)
	for _, k := range defaults {
		if raw, ok := m.Defaults[k]; ok {
			b.Set(k, raw)
		}
	}
	modelwire.SetFloat(&b, "maxTemperature", m.MaxTemperature)
	modelwire.SetBool(&b, "thinking", m.Thinking)
	b.Merge(m.Extra.Of(Name))
	for k := range m.Defaults {
		if !b.Has(k) {
			opt.Lost("response_field", path+"defaults."+k, "a Gemini model states no default for %s", k)
		}
	}
	modelwire.Unwritten(m, opt, Name, path, "base_model", "version", "display_name", "description", "input_token_limit",
		"output_token_limit", "methods", "defaults", "max_temperature", "thinking")
	return b.Bytes()
}

func content() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](generatecontent.Name)
	if err != nil {
		panic(err)
	}
	return c
}

// DecodeError reads the Gemini API's error body (google.rpc.Status), as generateContent has it.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	e := content().DecodeError(w)
	e.Origin = Name
	return e
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	x := *e
	if x.Origin == Name {
		x.Origin = generatecontent.Name
	}
	return content().EncodeError(&x)
}
