package fal

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/catalog"
)

// Key is the catalog provider key of fal.
const Key = "fal"

// Meter is the registry meter fal's unit prices are on.
const Meter = "billing_units"

// categoryDialects maps a model endpoint's category to the registry dialect that serves it.
var categoryDialects = map[string]string{
	"text-to-image":  "fal.queue_images",
	"image-to-image": "fal.queue_images",
	"text-to-video":  "fal.queue_videos",
	"image-to-video": "fal.queue_videos",
	"video-to-video": "fal.queue_videos",
	"text-to-speech": "fal.queue_speech",
	"speech-to-text": "fal.queue_transcriptions",
}

var (
	decimalRE = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
	signedRE  = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)
)

// Offers maps model endpoints into offers of the catalog's fal provider, in the order given; prices (from
// FetchPrices; nil: none) are matched by endpoint id. An endpoint of a category no fal dialect serves, or
// served on no dialect of the provider's sites, is left out. See the package doc for what is mapped.
func Offers(c *catalog.Catalog, ms []Model, prices []Price) ([]*catalog.Offer, error) {
	p, ok := c.Provider(Key)
	if !ok {
		return nil, fmt.Errorf("fal: the catalog has no provider %s", Key)
	}
	served := map[string]bool{}
	for _, s := range p.Sites {
		for _, e := range s.Endpoints {
			for _, d := range e.Dialects {
				served[d] = true
			}
		}
	}
	byID := map[string]Price{}
	for _, x := range prices {
		byID[x.EndpointID] = x
	}
	retrieved := time.Now().UTC().Format(time.RFC3339)
	var out []*catalog.Offer
	for i := range ms {
		m := &ms[i]
		d := categoryDialects[m.Metadata.Category]
		if d == "" || !served[d] {
			continue
		}
		doc, err := offerDoc(c, p, m, d, byID, retrieved)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("fal: %s: %w", m.EndpointID, err)
		}
		o, err := c.ParseOffer(p, b)
		if err != nil {
			return nil, fmt.Errorf("fal: %s: %w", m.EndpointID, err)
		}
		out = append(out, o)
	}
	return out, nil
}

// Match returns the catalog model an endpoint serves under the package's rule, or nil.
func Match(c *catalog.Catalog, m *Model) *catalog.Model {
	owner, app, ok := strings.Cut(m.EndpointID, "/")
	if !ok || owner == "" || app == "" || strings.Contains(app, "/") {
		return nil
	}
	pub, ok := c.Provider(owner)
	if !ok || len(pub.Families) == 0 {
		return nil
	}
	if cm, ok := c.Model(app); ok && cm.Publisher != nil && cm.Publisher.Key == owner {
		return cm
	}
	return nil
}

func offerDoc(c *catalog.Catalog, p *catalog.Provider, m *Model, dialectName string, prices map[string]Price, retrieved string) (map[string]any, error) {
	ref := func(u string) (map[string]any, error) {
		k, ok := p.SourceKey(u)
		if !ok {
			return nil, fmt.Errorf("fal: the provider's sources.json has no %s", u)
		}
		return map[string]any{"ref": k}, nil
	}
	source, err := ref(ModelsURL)
	if err != nil {
		return nil, err
	}
	doc := map[string]any{
		"ids":          []map[string]any{{"id": m.EndpointID}},
		"dialects":     []string{dialectName},
		"source":       source,
		"retrieved_at": retrieved,
	}
	if cm := Match(c, m); cm != nil {
		doc["model"] = map[string]any{"publisher": cm.Publisher.Key, "id": cm.ID}
	}
	if m.Metadata.DisplayName != "" {
		doc["display_name"] = m.Metadata.DisplayName
	}
	if m.Metadata.Status == "deprecated" {
		doc["lifecycle"] = "deprecated"
	}
	if m.RetiresAt != nil {
		if t, ok := instant(*m.RetiresAt); ok {
			doc["dates"] = map[string]any{"retires_at": t}
		}
	}
	if m.Replacement != nil && *m.Replacement != "" {
		doc["migration"] = map[string]any{"suggested": []string{*m.Replacement}}
	}
	if ps := parameters(m); len(ps) > 0 {
		doc["parameters"] = ps
	}
	if x, ok := prices[m.EndpointID]; ok && decimalRE.MatchString(x.UnitPrice.String()) && len(x.Currency) == 3 {
		ps, err := ref(PricingURL)
		if err != nil {
			return nil, err
		}
		r := map[string]any{"meter": Meter, "price": x.UnitPrice.String(), "per": 1}
		if x.Unit != "" {
			r["note"] = "Per billing unit; fal's unit: " + x.Unit + "."
		}
		doc["prices"] = []map[string]any{{"currency": strings.ToUpper(x.Currency), "rules": []any{r}, "source": ps}}
	}
	return doc, nil
}

// instant writes an ISO 8601 timestamp as an RFC 3339 instant, whole seconds only.
func instant(s string) (string, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Nanosecond() != 0 {
		return "", false
	}
	return t.UTC().Format(time.RFC3339), true
}

// ---------------------------------------------------------------- input schema

type schema struct {
	Ref        string            `json:"$ref"`
	Type       json.RawMessage   `json:"type"`
	Enum       []json.RawMessage `json:"enum"`
	Default    json.RawMessage   `json:"default"`
	Minimum    *json.Number      `json:"minimum"`
	Maximum    *json.Number      `json:"maximum"`
	AnyOf      []schema          `json:"anyOf"`
	AllOf      []schema          `json:"allOf"`
	Properties map[string]schema `json:"properties"`
	Order      []string          `json:"x-fal-order-properties"`
}

type openapi struct {
	Paths map[string]map[string]struct {
		RequestBody struct {
			Content map[string]struct {
				Schema schema `json:"schema"`
			} `json:"content"`
		} `json:"requestBody"`
	} `json:"paths"`
	Components struct {
		Schemas map[string]schema `json:"schemas"`
	} `json:"components"`
}

func (d *openapi) resolve(s schema) schema {
	for i := 0; i < 8 && s.Ref != ""; i++ {
		name := strings.TrimPrefix(s.Ref, "#/components/schemas/")
		r, ok := d.Components.Schemas[name]
		if !ok {
			return schema{}
		}
		if s.Default != nil && r.Default == nil {
			r.Default = s.Default
		}
		s = r
	}
	if len(s.AllOf) == 1 {
		r := d.resolve(s.AllOf[0])
		if s.Default != nil {
			r.Default = s.Default
		}
		return r
	}
	return s
}

func (s schema) types() []string {
	var one string
	if json.Unmarshal(s.Type, &one) == nil {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(s.Type, &many)
	return many
}

// parameters reads the endpoint's input schema into catalog parameters, in fal's order of the properties.
func parameters(m *Model) []map[string]any {
	if len(m.OpenAPI) == 0 {
		return nil
	}
	var d openapi
	if json.Unmarshal(m.OpenAPI, &d) != nil {
		return nil
	}
	op, ok := d.Paths["/"+m.EndpointID]["post"]
	if !ok {
		return nil
	}
	in := d.resolve(op.RequestBody.Content["application/json"].Schema)
	names := in.Order
	if len(names) == 0 {
		for n := range in.Properties {
			names = append(names, n)
		}
		sort.Strings(names)
	}
	var out []map[string]any
	for _, n := range names {
		ps, ok := in.Properties[n]
		if !ok {
			continue
		}
		out = append(out, parameter(&d, n, ps))
	}
	return out
}

func parameter(d *openapi, name string, s schema) map[string]any {
	p := map[string]any{"name": name}
	def := s.Default
	s = d.resolve(s)
	nullable := false
	if len(s.AnyOf) > 0 {
		var kept []schema
		for _, a := range s.AnyOf {
			a = d.resolve(a)
			if t := a.types(); len(t) == 1 && t[0] == "null" {
				nullable = true
				continue
			}
			kept = append(kept, a)
		}
		if len(kept) == 1 {
			if def == nil {
				def = kept[0].Default
			}
			s = kept[0]
		} else {
			s = schema{Type: json.RawMessage(`"object"`)} // alternatives of several shapes: free JSON
		}
	}
	if def == nil {
		def = s.Default
	}
	types := s.types()
	for _, t := range types {
		if t == "null" {
			nullable = true
		}
	}
	typ := ""
	for _, t := range types {
		if t != "null" {
			typ = t
			break
		}
	}
	switch {
	case len(s.Enum) > 0:
		var vs []string
		seen := map[string]bool{}
		for _, e := range s.Enum {
			v, ok := scalar(e)
			if !ok || v == "" || len(v) > 64 || seen[v] {
				vs = nil
				break
			}
			seen[v] = true
			vs = append(vs, v)
		}
		if vs != nil {
			p["values"] = vs
		} else {
			p["input"] = "json"
		}
	case s.Minimum != nil || s.Maximum != nil:
		if s.Minimum != nil && signedRE.MatchString(s.Minimum.String()) {
			p["min"] = s.Minimum.String()
		}
		if s.Maximum != nil && signedRE.MatchString(s.Maximum.String()) {
			p["max"] = s.Maximum.String()
		}
	case typ == "string":
		p["input"] = "text"
	case typ == "object" || typ == "array" || typ == "":
		p["input"] = "json"
	}
	if typ == "integer" {
		p["integer"] = true
	}
	if v, ok := scalar(def); ok && v != "" {
		p["default"] = v
	}
	if nullable {
		p["nullable"] = true
	}
	return p
}

// scalar writes a JSON string, number or boolean as a string.
func scalar(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String(), true
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		if b {
			return "true", true
		}
		return "false", true
	}
	return "", false
}
