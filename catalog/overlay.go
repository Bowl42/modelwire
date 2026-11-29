package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// Overlay is what a caller layers over a catalog (schema/overlay.schema.json): names of its own for catalog
// models, display names, capabilities and the option menus it offers. Nothing in it is a catalog fact, and
// a catalog with an overlay (Catalog.WithOverlay) keeps every overlay value marked as such: Origin on
// names, display names and id mappings, Model.Overlay on views, and Check issues of Scope caller with
// Source.Ref "overlay" for its capabilities.
type Overlay struct {
	Schema string `json:"$schema,omitempty"`
	// Models are, by catalog model id, what the overlay says of a model.
	Models map[string]*ModelOverlay `json:"models,omitempty"`
	// IDMappings map names matching a glob to catalog models, first match first, for names that are no
	// catalog id or alias and no overlay alias (Catalog.Resolve).
	IDMappings []IDMapping `json:"id_mappings,omitempty"`
	// Endpoints add id mappings to catalog endpoints (Endpoint.MapID), ahead of the catalog's own.
	Endpoints []EndpointOverlay `json:"endpoints,omitempty"`
	Note      string            `json:"note,omitempty"`
}

// ModelOverlay is what an overlay says of one catalog model. It is set on the model and on every view of
// it (For, At, an offer's Model) as Model.Overlay.
type ModelOverlay struct {
	// Aliases are names the caller gives the model; Catalog.Resolve reports them as OriginOverlay.
	Aliases []string `json:"aliases,omitempty"`
	// DisplayName is the caller's name for the model (Model.Name), beside the catalog's DisplayName.
	DisplayName string `json:"display_name,omitempty"`
	// Capabilities are layered over the catalog's facts wherever the model is checked or rendered by a
	// dialect; Check reports what they say as issues of Scope caller, Source.Ref "overlay".
	Capabilities Capabilities `json:"capabilities,omitempty"`
	// Options are the caller's menus of values for request options (Model.Options).
	Options []OptionMenu `json:"options,omitempty"`
	Note    string       `json:"note,omitempty"`
}

// OptionMenu is the list of values a caller offers for one request option of a model. Path names the
// option in the catalog's constraint-target words: thinking.levels, thinking.modes, modes (a service mode),
// parameters.<name> (a request parameter of the model or its provider, by name, key or alias) or
// request_fields.<field>.
type OptionMenu struct {
	Path   string        `json:"path"`
	Values []OptionValue `json:"values"`
	Note   string        `json:"note,omitempty"`
}

// OptionValue is one value of a menu: Value a string, a float64 or a bool as the JSON has it, and the
// caller's label for it.
type OptionValue struct {
	Value any    `json:"value"`
	Label string `json:"label,omitempty"`
}

// EndpointOverlay names a catalog endpoint (provider, site and endpoint keys) and the id mappings the
// overlay adds to it.
type EndpointOverlay struct {
	Provider  string      `json:"provider"`
	Site      string      `json:"site"`
	Endpoint  string      `json:"endpoint"`
	IDMapping []IDMapping `json:"id_mapping"`
}

// Origin is where a value comes from: the catalog's facts, or an overlay.
type Origin uint8

const (
	OriginCatalog Origin = iota
	OriginOverlay
)

func (o Origin) String() string {
	if o == OriginOverlay {
		return "overlay"
	}
	return "catalog"
}

// LoadOverlay reads an overlay (schema/overlay.schema.json). A member the schema does not define is an
// error; what it names is checked against a catalog by Catalog.WithOverlay.
func LoadOverlay(r io.Reader) (*Overlay, error) {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	o := &Overlay{}
	if err := d.Decode(o); err != nil {
		return nil, fmt.Errorf("overlay: %w", err)
	}
	if d.More() {
		return nil, fmt.Errorf("overlay: more than one JSON value")
	}
	return o, nil
}

// overlayIndex is what a catalog with an overlay looks names up in after its own.
type overlayIndex struct {
	aliases  map[string]string // overlay alias -> model id
	mappings []IDMapping
}

// Resolution is how a name resolves to a model: Origin OriginCatalog for a catalog id, alias or site id,
// OriginOverlay for an overlay alias or id mapping; Mapping is the overlay id mapping that matched (nil for
// an exact name).
type Resolution struct {
	Model   *Model
	Origin  Origin
	Mapping *IDMapping
}

// Resolve returns the model a name refers to and where the name comes from: a catalog id, alias or site
// id (one map lookup), else an overlay alias (one more), else the first overlay id mapping whose glob
// matches.
func (c *Catalog) Resolve(name string) (Resolution, bool) {
	if id, ok := c.names[name]; ok {
		return Resolution{Model: c.models[id]}, true
	}
	if c.overlay == nil {
		return Resolution{}, false
	}
	if id, ok := c.overlay.aliases[name]; ok {
		return Resolution{Model: c.models[id], Origin: OriginOverlay}, true
	}
	for i := range c.overlay.mappings {
		mp := &c.overlay.mappings[i]
		if ok, _ := path.Match(mp.Pattern, name); ok {
			return Resolution{Model: c.models[mp.Model], Origin: OriginOverlay, Mapping: mp}, true
		}
	}
	return Resolution{}, false
}

// Name returns the model's display name and where it comes from: the overlay's, else the catalog's.
func (m *Model) Name() (string, Origin) {
	if m.Overlay != nil && m.Overlay.DisplayName != "" {
		return m.Overlay.DisplayName, OriginOverlay
	}
	return m.DisplayName, OriginCatalog
}

// Options returns the overlay's menu of values for a request option (OptionMenu.Path); none without one.
func (m *Model) Options(path string) (OptionMenu, bool) {
	if m.Overlay == nil {
		return OptionMenu{}, false
	}
	for _, o := range m.Overlay.Options {
		if o.Path == path {
			return o, true
		}
	}
	return OptionMenu{}, false
}

// WithOverlay returns a catalog with an overlay layered over this one, which it leaves unchanged: its
// models carry their ModelOverlay (Model.Overlay, kept by For, At and offers' views), Model and Resolve
// take the overlay's aliases and id mappings after the catalog's names, and Endpoint.MapID the overlay's
// mappings, marked OriginOverlay, before the catalog's. The overlay is checked against the catalog: a model
// key that is no catalog model id, an alias that is already a catalog id, alias or retired id (or is given
// twice), a capability path or option path the catalog does not know, a mapping to no catalog model, a bad
// glob and an unknown endpoint are errors. The result shares the catalog's facts and is, like it, safe for
// concurrent use; the overlay is copied.
func (c *Catalog) WithOverlay(o *Overlay) (*Catalog, error) {
	if c.overlay != nil {
		return nil, fmt.Errorf("overlay: the catalog already has an overlay")
	}
	// a copy the caller cannot change afterwards
	b, err := json.Marshal(o)
	if err != nil {
		return nil, fmt.Errorf("overlay: %w", err)
	}
	if o, err = LoadOverlay(bytes.NewReader(b)); err != nil {
		return nil, err
	}
	idx := &overlayIndex{aliases: map[string]string{}}
	for _, id := range sortedOverlayKeys(o.Models) {
		e := o.Models[id]
		m, ok := c.models[id]
		switch {
		case !ok && c.names[id] != "":
			return nil, fmt.Errorf("overlay: models.%s: not a model id (it names %s)", id, c.names[id])
		case !ok:
			return nil, fmt.Errorf("overlay: models.%s: no such catalog model", id)
		case e == nil:
			return nil, fmt.Errorf("overlay: models.%s: empty", id)
		}
		for _, a := range e.Aliases {
			if other, ok := c.names[a]; ok {
				return nil, fmt.Errorf("overlay: models.%s: alias %s already names catalog model %s", id, a, other)
			}
			if other, ok := c.legacy[a]; ok {
				return nil, fmt.Errorf("overlay: models.%s: alias %s is a retired id answered by %s", id, a, other)
			}
			if other, ok := idx.aliases[a]; ok {
				return nil, fmt.Errorf("overlay: models.%s: alias %s also names %s in the overlay", id, a, other)
			}
			idx.aliases[a] = id
		}
		if _, err := e.Capabilities.Apply(m); err != nil {
			return nil, fmt.Errorf("overlay: models.%s: %w", id, err)
		}
		seen := map[string]bool{}
		for _, menu := range e.Options {
			if seen[menu.Path] {
				return nil, fmt.Errorf("overlay: models.%s: two menus for %s", id, menu.Path)
			}
			seen[menu.Path] = true
			if err := checkMenu(m, menu); err != nil {
				return nil, fmt.Errorf("overlay: models.%s: option %s: %w", id, menu.Path, err)
			}
		}
	}
	for i := range o.IDMappings {
		if err := c.checkMapping(&o.IDMappings[i]); err != nil {
			return nil, fmt.Errorf("overlay: id_mappings[%d]: %w", i, err)
		}
	}
	idx.mappings = o.IDMappings
	n := c.clone()
	n.overlay = idx
	for id, e := range o.Models {
		n.models[id].Overlay = e
	}
	for i, eo := range o.Endpoints {
		if err := n.overlayEndpoint(eo); err != nil {
			return nil, fmt.Errorf("overlay: endpoints[%d]: %w", i, err)
		}
	}
	return n, nil
}

func sortedOverlayKeys(m map[string]*ModelOverlay) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// checkMapping checks an overlay id mapping and marks it as the overlay's.
func (c *Catalog) checkMapping(mp *IDMapping) error {
	if _, err := path.Match(mp.Pattern, ""); err != nil {
		return fmt.Errorf("pattern %s: %w", mp.Pattern, err)
	}
	if _, ok := c.models[mp.Model]; !ok {
		return fmt.Errorf("no catalog model %s", mp.Model)
	}
	if mp.BilledAs != "" || len(mp.When) > 0 {
		return fmt.Errorf("billed_as and when are catalog facts, not an overlay's")
	}
	mp.Origin = OriginOverlay
	return nil
}

// overlayEndpoint puts an overlay's id mappings ahead of an endpoint's own, on the copy of its provider.
func (c *Catalog) overlayEndpoint(eo EndpointOverlay) error {
	p, ok := c.Providers[eo.Provider]
	if !ok {
		return fmt.Errorf("no provider %s", eo.Provider)
	}
	for i := range eo.IDMapping {
		if err := c.checkMapping(&eo.IDMapping[i]); err != nil {
			return fmt.Errorf("id_mapping[%d]: %w", i, err)
		}
	}
	p.Sites = append([]Site(nil), p.Sites...)
	for i := range p.Sites {
		s := &p.Sites[i]
		if s.Key != eo.Site {
			continue
		}
		s.Endpoints = append([]Endpoint(nil), s.Endpoints...)
		for j := range s.Endpoints {
			if e := &s.Endpoints[j]; e.Key == eo.Endpoint {
				e.IDMapping = append(append([]IDMapping(nil), eo.IDMapping...), e.IDMapping...)
				return nil
			}
		}
		return fmt.Errorf("no endpoint %s on site %s of %s", eo.Endpoint, eo.Site, eo.Provider)
	}
	return fmt.Errorf("no site %s of %s", eo.Site, eo.Provider)
}

// checkMenu checks that an option menu names an option the catalog knows of the model, with values of its
// kind, each once.
func checkMenu(m *Model, menu OptionMenu) error {
	head, rest, _ := strings.Cut(menu.Path, ".")
	words := false
	switch {
	case menu.Path == "thinking.levels", menu.Path == "thinking.modes", menu.Path == "modes":
		words = true
	case head == "request_fields" && rest != "":
	case head == "parameters" && rest != "":
		if !hasParameter(m, rest) {
			return fmt.Errorf("the catalog states no parameter %s of the model", rest)
		}
	default:
		return fmt.Errorf("not an option path")
	}
	if len(menu.Values) == 0 {
		return fmt.Errorf("no values")
	}
	seen := map[string]bool{}
	for _, v := range menu.Values {
		switch v.Value.(type) {
		case string:
		case float64, bool:
			if words {
				return fmt.Errorf("%v: a word is a string", v.Value)
			}
		default:
			return fmt.Errorf("%v: a value is a string, a number or a bool", v.Value)
		}
		k := fmt.Sprintf("%T:%v", v.Value, v.Value)
		if seen[k] {
			return fmt.Errorf("%v listed twice", v.Value)
		}
		seen[k] = true
	}
	return nil
}

// hasParameter reports whether the model, any dialect's view of it, or its provider states a parameter by
// name, key or alias.
func hasParameter(m *Model, name string) bool {
	lists := [][]Parameter{m.Parameters}
	if m.Provider != nil {
		lists = append(lists, m.Provider.Parameters)
	}
	for _, d := range m.Dialects {
		if v, err := m.For(d); err == nil {
			lists = append(lists, v.Parameters)
		}
	}
	for _, l := range lists {
		for _, p := range l {
			if p.Name == name || p.Key == name || contains(p.Aliases, name) {
				return true
			}
		}
	}
	return false
}

// clone copies the catalog's graph of providers, services, models and offers, each pointing at the
// copies, so an overlay can mark its models and endpoints without touching this catalog. The facts
// themselves are shared.
func (c *Catalog) clone() *Catalog {
	n := &Catalog{Providers: make(map[string]*Provider, len(c.Providers)), models: make(map[string]*Model, len(c.models)),
		names: c.names, legacy: c.legacy, offers: make(map[string][]*Offer, len(c.offers))}
	prov := make(map[*Provider]*Provider, len(c.Providers))
	keys := make([]string, 0, len(c.Providers))
	for k, p := range c.Providers {
		q := *p
		q.Services = make([]*Service, len(p.Services))
		for i, s := range p.Services {
			t := *s
			t.Provider = &q
			q.Services[i] = &t
		}
		q.offers, q.offerIDs = nil, make(map[string]*Offer, len(p.offerIDs))
		prov[p] = &q
		n.Providers[k] = &q
		keys = append(keys, k)
	}
	for id, m := range c.models {
		v := *m
		v.Publisher, v.Provider = prov[m.Publisher], prov[m.Provider]
		n.models[id] = &v
	}
	sort.Strings(keys)
	for _, k := range keys {
		p := c.Providers[k]
		q := n.Providers[k]
		for _, o := range p.offers {
			x := *o
			x.Provider = q
			if o.Of != nil {
				x.Of = n.models[o.Of.ID]
				n.offers[x.Of.ID] = append(n.offers[x.Of.ID], &x)
			}
			q.offers = append(q.offers, &x)
			for _, id := range x.IDs {
				q.offerIDs[id.ID] = &x
			}
		}
	}
	return n
}
