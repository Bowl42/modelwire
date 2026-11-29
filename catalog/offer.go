package catalog

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Offer is one deployment a platform serves (catalog/embedded/<platform>/offers/<publisher or _>/<slug of
// the first id>.json, or an offer read live from a platform's API).
type Offer struct {
	// Provider is the platform.
	Provider *Provider `json:"-"`
	// Operator is the provider key of whoever runs the deployment on the platform; empty: the platform.
	Operator string `json:"operator,omitempty"`
	// ModelRef names the catalog model served (the file's model); nil for an offer that names none.
	ModelRef *ModelRef `json:"model,omitempty"`
	// Of is the catalog model; nil when the offer names none or the catalog lacks it.
	Of  *Model    `json:"-"`
	IDs []OfferID `json:"ids"`
	// SameWeightsAs is another offer of the platform (its first id) the platform says runs the same weights.
	SameWeightsAs string `json:"same_weights_as,omitempty"`
	// Recommended: the platform names this offer the one to use among its versions.
	Recommended bool `json:"recommended,omitempty"`
	// RetrievedAt is, for an offer read live from a platform's API, when it was read.
	RetrievedAt string `json:"retrieved_at,omitempty"`
	// Unknown are model facts the platform's pages leave open; Model removes them from the view.
	Unknown []string `json:"unknown,omitempty"`
	raw     json.RawMessage
}

// ModelRef names a catalog model: its publisher (a provider key) and its id there.
type ModelRef struct {
	Publisher string `json:"publisher"`
	ID        string `json:"id"`
}

// OfferID is an id requests name on the platform, with where and how it is used.
type OfferID struct {
	ID string `json:"id"`
	// InferenceGeo is where a request naming this id runs (a cross-region profile's geography).
	InferenceGeo string   `json:"inference_geo,omitempty"`
	Regions      []string `json:"regions,omitempty"`
	Endpoints    []string `json:"endpoints,omitempty"`
	Dialects     []string `json:"dialects,omitempty"`
	Note         string   `json:"note,omitempty"`
	// UndecidedRegions are regions where the pages disagree on whether requests can name this id;
	// Undecided: they disagree on whether it is served at all.
	UndecidedRegions []string `json:"undecided_regions,omitempty"`
	Undecided        bool     `json:"undecided,omitempty"`
	// Operations are the dialect operations (registry operations: invoke, async_invoke) that take this id,
	// where the page says only some do; empty: every operation.
	Operations []string `json:"operations,omitempty"`
	// Billing is how requests naming this id are billed: IDBillingPerUse, or IDBillingConcurrency (by
	// purchased concurrency slots only: no per-use charge, Model.Price); empty: unstated, per the rules.
	Billing string `json:"billing,omitempty"`
}

// How requests naming an id are billed (OfferID.Billing).
const (
	IDBillingPerUse      = "per_use"
	IDBillingConcurrency = "concurrency"
)

// Raw is the offer as JSON.
func (o *Offer) Raw() json.RawMessage { return o.raw }

// ModelFields are the model-file facts an offer's merged view takes from the model: what the model is.
// Everything else, request handling and its defaults included, is the platform's own
// (schema/offer.schema.json $defs.modelFields).
var ModelFields = []string{"id", "family", "tasks", "display_name", "description", "variant_of", "knowledge_cutoff",
	"training_data_cutoff", "open_weights", "open_weights_promised_by", "license", "parameter_count"}

// ParseOffer reads an offer of platform p, resolving its model in the catalog. An offer may name no model;
// then Of is nil and the view holds the offer's facts alone.
func (c *Catalog) ParseOffer(p *Provider, b []byte) (*Offer, error) {
	o := &Offer{}
	if err := json.Unmarshal(b, o); err != nil {
		return nil, err
	}
	if len(o.IDs) == 0 {
		return nil, fmt.Errorf("offer has no ids")
	}
	o.Provider, o.raw = p, append(json.RawMessage(nil), b...)
	if o.ModelRef != nil {
		if m, ok := c.models[o.ModelRef.ID]; ok && m.Publisher.Key == o.ModelRef.Publisher {
			o.Of = m
		}
	}
	return o, nil
}

// ID returns the offer id a request names for an inference geo (empty: the first id).
func (o *Offer) ID(inferenceGeo string) (OfferID, bool) {
	for _, x := range o.IDs {
		if inferenceGeo == "" || x.InferenceGeo == inferenceGeo {
			return x, true
		}
	}
	return OfferID{}, false
}

// Model returns the merged view: the model file's model facts (ModelFields), the offer's own fields over
// them, the offer's unknown paths removed. Nothing else carries over from the publisher's file, defaults
// included: what the offer does not state is unknown on the platform. The view's Provider is the platform, its Prices the offer's and its Offer o; Fit, For
// and Price work on it as on a model file.
func (o *Offer) Model() (*Model, error) {
	var model, off map[string]any
	if o.Of != nil {
		if err := json.Unmarshal(o.Of.raw, &model); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal(o.raw, &off); err != nil {
		return nil, err
	}
	doc := offerView(model, off)
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	v, err := parseModel(b)
	if err != nil {
		return nil, err
	}
	v.Provider, v.Offer = o.Provider, o
	if o.Of != nil {
		v.Publisher, v.Overlay = o.Of.Publisher, o.Of.Overlay
	}
	return v, nil
}

// offerView is an offer's merged view as a document: the model file's model facts (ModelFields; for an offer
// naming no model, its first id as the id), the offer's own fields merged over them (objects merge, arrays
// and scalars replace), the offer's unknown paths removed. The view shares values with both documents and
// removing unknown paths changes them: pass copies of documents used elsewhere.
func offerView(model, offer map[string]any) map[string]any {
	doc := map[string]any{}
	if model != nil {
		for _, f := range ModelFields {
			if v, ok := model[f]; ok {
				doc[f] = v
			}
		}
	} else if ids, _ := offer["ids"].([]any); len(ids) > 0 {
		first, _ := ids[0].(map[string]any)
		doc["id"] = first["id"]
	}
	for k, v := range offer {
		switch k {
		case "model", "operator", "ids", "same_weights_as", "recommended", "unknown", "$schema":
		default:
			doc[k] = merge(doc[k], v)
		}
	}
	for _, p := range unknownList(offer) {
		if s, ok := p.(string); ok {
			drop(doc, strings.Split(s, "."))
		}
	}
	return doc
}

// deepCopy copies a JSON value's objects and arrays.
func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}
