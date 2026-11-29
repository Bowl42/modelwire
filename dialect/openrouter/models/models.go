// Package models is the codec of OpenRouter's model listings, openrouter.models: the models API (GET
// models), the image generation models (GET images/models) and the video generation models (GET
// videos/models), relative to the base URL https://openrouter.ai/api/v1. A request's Task chooses the
// listing: empty, image_generation or video_generation. OpenRouter documents no get of one model in these
// shapes.
//
// Wire format read from the API reference (checked 2026-11-19):
// https://openrouter.ai/docs/api/api-reference/models/get-models ,
// https://openrouter.ai/docs/api/api-reference/images/list-image-models ,
// https://openrouter.ai/docs/api/api-reference/video-generation/list-videos-models . A listing is
// {data, total_count, links: {next}} (the image and video listings only data); limit pages it, offset and
// the filters stay in Extra.
//
// A model maps: id; name as DisplayName; description; created; canonical_slug as Slug; context_length as
// ContextWindow; top_provider.max_completion_tokens as OutputTokenLimit; architecture.input_modalities and
// output_modalities; supported_parameters (a list of names in the models API) as Parameters; endpoints
// (a list of request paths in the models API) as Endpoints; default_parameters' non-null values as
// Defaults; expiration_date as RetiresAt; knowledge_cutoff; the video listing's supported_durations,
// supported_resolutions, supported_aspect_ratios, supported_sizes, supported_frame_images, generate_audio
// and seed as Video. pricing, in USD per unit, maps by the definition OpenRouter gives each key (the
// table below, the same the catalog's OpenRouter reader uses); discount, overrides and keys not in the
// table stay in Extra:
//
//	prompt text_in, completion text_out, internal_reasoning reasoning_out, input_cache_read cache_read,
//	input_cache_write cache_write (cache_write_5m writes it too), input_cache_write_1h cache_write_1h,
//	input_audio_cache cache_audio, audio audio_in, audio_output audio_out, image images_in,
//	image_output images_out, image_token image_tokens, request requests, web_search web_search
//
// What a nested object holds beyond the mapped fields (architecture.tokenizer, top_provider.is_moderated,
// the image listing's supported_parameters descriptors, ...) stays in Extra under the object's name, and
// the encoder merges it back, so a decoded listing encodes back the same.
package models

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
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

const Name = "openrouter.models"

// The listings' paths, by task.
const (
	Path       = "models"
	ImagesPath = "images/models"
	VideosPath = "videos/models"
)

var paths = map[string]string{"": Path, "image_generation": ImagesPath, "video_generation": VideosPath}

// Models is the OpenRouter model listings (openrouter.models).
var Models = apis.New[neutral.ModelsRequest, neutral.ModelList, dialect.NoEvent](codec{})

// codec is the openrouter.models codec.
type codec struct{}

var _ wire.ModelsCodec = codec{}

func (codec) Name() string { return Name }

func (codec) RequestIDHeader() string { return "" }

var page = modelwire.Page{Limit: "limit"}

// prices maps pricing keys to catalog meters.
var prices = []struct{ key, meter string }{
	{"prompt", "text_in"}, {"completion", "text_out"}, {"internal_reasoning", "reasoning_out"},
	{"input_cache_read", "cache_read"}, {"input_cache_write", "cache_write"}, {"input_cache_write_1h", "cache_write_1h"},
	{"input_audio_cache", "cache_audio"}, {"audio", "audio_in"}, {"audio_output", "audio_out"},
	{"image", "images_in"}, {"image_output", "images_out"}, {"image_token", "image_tokens"},
	{"request", "requests"}, {"web_search", "web_search"},
}

// CheckRequest reports what a models request holds that OpenRouter's listings have no place for: a get
// of one model, a task without a listing, page parameters other than limit.
func (codec) CheckRequest(r *neutral.ModelsRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	if r.ID != "" {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "id",
			Message: "OpenRouter documents no get of one model; list instead"})
	}
	if _, ok := paths[r.Task]; !ok {
		d.Add(wire.Issue{Code: "task_unrepresentable", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "task",
			Message: fmt.Sprintf("OpenRouter has no listing of %s models", r.Task)})
	}
	wire.ForeignExtra(d, "", r.Extra, Name)
	if r.Page != nil {
		modelwire.EncodeQuery(Name, page, r, func(path, msg string) {
			d.Add(wire.Unrep("field_unrepresentable", path, wire.ImpactRemovesSetting, "%s", strings.TrimSuffix(msg, "; removed")))
		})
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ModelsRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil {
		return nil, fmt.Errorf("%s: nil request", Name)
	}
	if r.ID != "" {
		return nil, fmt.Errorf("%s: OpenRouter documents no get of one model; list instead", Name)
	}
	p, ok := paths[r.Task]
	if !ok {
		return nil, fmt.Errorf("%s: no listing of %s models", Name, r.Task)
	}
	return &wire.Outbound{Method: "GET", Path: p + modelwire.EncodeQuery(Name, page, r, func(string, string) {})}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ModelsRequest, error) {
	p, q, err := modelwire.Split(w)
	if err != nil {
		return nil, err
	}
	if w.Method == "GET" {
		for task, x := range paths {
			if p == x {
				r := &neutral.ModelsRequest{Task: task}
				return r, modelwire.DecodeQuery(Name, page, q, r)
			}
		}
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
	raw, ok := o["data"]
	if !ok {
		return nil, fmt.Errorf("%s response: no data", Name)
	}
	delete(o, "data")
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("%s response: data: %w", Name, err)
	}
	l := &neutral.ModelList{Origin: Name, Models: []neutral.ModelInfo{}}
	for _, it := range items {
		m, err := decodeModel(it)
		if err != nil {
			return nil, err
		}
		l.Models = append(l.Models, m)
	}
	l.Total = modelwire.Int(o, "total_count")
	if links, ok := nested(o, "links"); ok {
		l.Next = modelwire.Str(links, "next")
		l.HasMore = l.Next != ""
		keepNested(o, "links", links)
	}
	modelwire.Keep(&l.Extra, Name, o)
	return l, nil
}

// nested parses an object field for its fields to be taken; ok is false when it is absent or not an
// object (it then stays as it is).
func nested(o wirejson.Object, name string) (wirejson.Object, bool) {
	raw, ok := o[name]
	if !ok || len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	n, err := wirejson.Parse(raw)
	if err != nil {
		return nil, false
	}
	delete(o, name)
	return n, true
}

// keepNested puts what is left of a nested object back for Extra, an empty object too, so that it is
// written back even when none of its mapped fields are set.
func keepNested(o wirejson.Object, name string, n wirejson.Object) {
	b, _ := json.Marshal(map[string]json.RawMessage(n))
	o[name] = b
}

func decodeModel(raw json.RawMessage) (neutral.ModelInfo, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.ModelInfo{}, fmt.Errorf("%s model: %w", Name, err)
	}
	m := neutral.ModelInfo{ID: modelwire.Str(o, "id")}
	m.DisplayName = modelwire.Str(o, "name")
	m.Description = modelwire.Str(o, "description")
	m.Created = modelwire.Int64(o, "created")
	m.Slug = modelwire.Str(o, "canonical_slug")
	m.ContextWindow = modelwire.Int(o, "context_length")
	m.RetiresAt = modelwire.Str(o, "expiration_date")
	m.KnowledgeCutoff = modelwire.Str(o, "knowledge_cutoff")
	m.Parameters = modelwire.Strings(o, "supported_parameters")
	m.Endpoints = modelwire.Strings(o, "endpoints")
	if a, ok := nested(o, "architecture"); ok {
		m.InputModalities = modelwire.Strings(a, "input_modalities")
		m.OutputModalities = modelwire.Strings(a, "output_modalities")
		keepNested(o, "architecture", a)
	}
	if t, ok := nested(o, "top_provider"); ok {
		m.OutputTokenLimit = modelwire.Int(t, "max_completion_tokens")
		keepNested(o, "top_provider", t)
	}
	if d, ok := nested(o, "default_parameters"); ok {
		for k, v := range d {
			if string(v) != "null" {
				if m.Defaults == nil {
					m.Defaults = map[string]json.RawMessage{}
				}
				m.Defaults[k] = v
				delete(d, k)
			}
		}
		keepNested(o, "default_parameters", d)
	}
	if p, ok := nested(o, "pricing"); ok {
		for _, x := range prices {
			if s := modelwire.Str(p, x.key); s != "" {
				if m.Prices == nil {
					m.Prices = map[string]string{}
				}
				m.Prices[x.meter] = s
			}
		}
		if m.Prices != nil {
			m.PriceCurrency = "USD"
		}
		keepNested(o, "pricing", p)
	}
	v := neutral.VideoOptions{
		Durations:    modelwire.Ints(o, "supported_durations"),
		Resolutions:  modelwire.Strings(o, "supported_resolutions"),
		AspectRatios: modelwire.Strings(o, "supported_aspect_ratios"),
		Sizes:        modelwire.Strings(o, "supported_sizes"),
		FrameImages:  modelwire.Strings(o, "supported_frame_images"),
		Audio:        modelwire.Bool(o, "generate_audio"),
		Seed:         modelwire.Bool(o, "seed"),
	}
	if v.Durations != nil || v.Resolutions != nil || v.AspectRatios != nil || v.Sizes != nil || v.FrameImages != nil ||
		v.Audio != nil || v.Seed != nil {
		m.Video = &v
	}
	modelwire.Keep(&m.Extra, Name, o)
	return m, nil
}

func (codec) EncodeResponse(l *neutral.ModelList, opt wire.ResponseOptions) (*wire.Response, error) {
	if l == nil {
		return nil, fmt.Errorf("%s: nil response", Name)
	}
	if l.One {
		opt.Lost("listing_shape", "one", "OpenRouter answers with listings only; the model is written as a listing of one")
	}
	if l.First != "" || l.Last != "" {
		opt.Lost("listing_shape", "first", "OpenRouter pages by offset and links.next; it has no first and last cursors")
	}
	x := l.Extra.Of(Name)
	data := make([]json.RawMessage, len(l.Models))
	for i, m := range l.Models {
		data[i] = encodeModel(m, opt, fmt.Sprintf("models[%d].", i))
	}
	var b wirejson.Builder
	b.Set("data", data)
	modelwire.SetInt(&b, "total_count", l.Total)
	if l.Next != "" {
		links := base(x, "links")
		links.Set("next", l.Next)
		b.Set("links", json.RawMessage(links.Bytes()))
	} else if l.HasMore {
		opt.Lost("listing_shape", "has_more", "OpenRouter says more pages follow only by links.next; there is none")
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

// base is a nested object's builder started from what Extra kept of it.
func base(x map[string]json.RawMessage, name string) *wirejson.Builder {
	var b wirejson.Builder
	if raw, ok := x[name]; ok {
		if o, err := wirejson.Parse(raw); err == nil {
			keys := make([]string, 0, len(o))
			for k := range o {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				b.Set(k, o[k])
			}
		}
	}
	return &b
}

func encodeModel(m neutral.ModelInfo, opt wire.ResponseOptions, path string) json.RawMessage {
	x := m.Extra.Of(Name)
	var b wirejson.Builder
	b.Set("id", m.ID)
	modelwire.SetStr(&b, "canonical_slug", m.Slug)
	modelwire.SetStr(&b, "name", m.DisplayName)
	if m.Created != 0 {
		b.Set("created", m.Created)
	}
	modelwire.SetStr(&b, "description", m.Description)
	modelwire.SetInt(&b, "context_length", m.ContextWindow)
	if m.InputModalities != nil || m.OutputModalities != nil || isObject(x["architecture"]) {
		a := base(x, "architecture")
		modelwire.SetList(a, "input_modalities", m.InputModalities)
		modelwire.SetList(a, "output_modalities", m.OutputModalities)
		b.Set("architecture", json.RawMessage(a.Bytes()))
	}
	if m.Prices != nil || isObject(x["pricing"]) {
		if m.PriceCurrency != "" && m.PriceCurrency != "USD" {
			opt.Lost("price", path+"prices", "OpenRouter prices are in USD; these are in %s", m.PriceCurrency)
		} else {
			p := base(x, "pricing")
			written := map[string]bool{}
			for _, e := range prices {
				if s, ok := m.Prices[e.meter]; ok {
					p.Set(e.key, s)
					written[e.meter] = true
				}
			}
			if s, ok := m.Prices["cache_write_5m"]; ok && !p.Has("input_cache_write") {
				p.Set("input_cache_write", s)
				written["cache_write_5m"] = true
			}
			for meter := range m.Prices {
				if !written[meter] {
					opt.Lost("price", path+"prices."+meter, "OpenRouter has no price key for the meter %s", meter)
				}
			}
			b.Set("pricing", json.RawMessage(p.Bytes()))
		}
	}
	if m.OutputTokenLimit != nil || isObject(x["top_provider"]) {
		t := base(x, "top_provider")
		modelwire.SetInt(t, "max_completion_tokens", m.OutputTokenLimit)
		b.Set("top_provider", json.RawMessage(t.Bytes()))
	}
	modelwire.SetList(&b, "supported_parameters", m.Parameters)
	if m.Defaults != nil || isObject(x["default_parameters"]) {
		d := base(x, "default_parameters")
		keys := make([]string, 0, len(m.Defaults))
		for k := range m.Defaults {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			d.Set(k, m.Defaults[k])
		}
		b.Set("default_parameters", json.RawMessage(d.Bytes()))
	}
	modelwire.SetList(&b, "endpoints", m.Endpoints)
	modelwire.SetStr(&b, "knowledge_cutoff", m.KnowledgeCutoff)
	modelwire.SetStr(&b, "expiration_date", m.RetiresAt)
	if v := m.Video; v != nil {
		modelwire.SetList(&b, "supported_durations", v.Durations)
		modelwire.SetList(&b, "supported_resolutions", v.Resolutions)
		modelwire.SetList(&b, "supported_aspect_ratios", v.AspectRatios)
		modelwire.SetList(&b, "supported_sizes", v.Sizes)
		modelwire.SetList(&b, "supported_frame_images", v.FrameImages)
		modelwire.SetBool(&b, "generate_audio", v.Audio)
		modelwire.SetBool(&b, "seed", v.Seed)
	}
	b.Merge(x)
	modelwire.Unwritten(m, opt, Name, path, "display_name", "description", "created", "slug", "context_window",
		"output_token_limit", "input_modalities", "output_modalities", "parameters", "endpoints", "defaults",
		"retires_at", "knowledge_cutoff", "prices", "price_currency", "video")
	return b.Bytes()
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.EncodeNumeric(Name, e))
}

// isObject reports whether a kept field is a JSON object.
func isObject(raw json.RawMessage) bool { return len(raw) > 0 && raw[0] == '{' }

// ReadMeta reads the rate-limit headers OpenRouter documents for its own 429s (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenRouter(h)
	return m
}
