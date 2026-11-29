package wire

import (
	"encoding/json"
	"math/big"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Catalog conditions and prices read a request's parameters as parameters.<name> (and
// parameters.<key>): the values the request sends. The model's WithParameterDefaults (which Price and
// Applying apply) fills in the documented default of a parameter only where the request sends none.

// ImageAttrs are the attributes of an image request for catalog conditions and prices (Model.Price): the
// options (region, site, endpoint, account, API version, dialect) and the parameter values the request
// sends, from its fields and from its Extra fields of the dialect.
func ImageAttrs(r *neutral.ImageRequest, opt EncodeOptions) catalog.Attrs {
	a := optionAttrs(opt)
	if r == nil || opt.Model == nil {
		return a
	}
	return sentParameters(a, opt.Model, opt.For(opt.Model.Dialect), imageParameters(r), r.Extra)
}

// VideoAttrs are the attributes of a video request for catalog conditions and prices, as ImageAttrs.
func VideoAttrs(r *neutral.VideoRequest, opt EncodeOptions) catalog.Attrs {
	a := optionAttrs(opt)
	if r == nil || opt.Model == nil {
		return a
	}
	return sentParameters(a, opt.Model, opt.For(opt.Model.Dialect), videoParameters(r), r.Extra)
}

// imageParameters are the parameter values an image request's fields send, by catalog parameter key.
func imageParameters(r *neutral.ImageRequest) map[string]string {
	p := map[string]string{"aspect_ratio": r.AspectRatio, "resolution": r.Resolution, "quality": r.Quality,
		"background": r.Background, "moderation": r.Moderation, "output_format": r.Format, "size": r.Size}
	for k, v := range map[string]*int{"output_compression": r.Compression, "partial_images": r.PartialImages, "n": r.N} {
		if v != nil {
			p[k] = strconv.Itoa(*v)
		}
	}
	if r.Seed != nil {
		p["seed"] = strconv.FormatInt(*r.Seed, 10)
	}
	return p
}

// videoParameters are the parameter values a video request's fields send, by catalog parameter key.
func videoParameters(r *neutral.VideoRequest) map[string]string {
	p := map[string]string{"aspect_ratio": r.AspectRatio, "resolution": r.Resolution, "size": r.Size}
	if r.Seconds != nil {
		p["duration"] = strconv.FormatFloat(*r.Seconds, 'f', -1, 64)
	}
	if r.Audio != nil {
		p["generate_audio"] = strconv.FormatBool(*r.Audio)
	}
	if r.Seed != nil {
		p["seed"] = strconv.FormatInt(*r.Seed, 10)
	}
	return p
}

func optionAttrs(opt EncodeOptions) catalog.Attrs {
	a := catalog.Attrs{Strings: map[string]string{}, Sets: map[string][]string{"account": opt.Account}, Numbers: map[string]*big.Rat{}}
	for k, v := range map[string]string{"api_version": opt.APIVersion, "region": opt.Region, "site": opt.Site, "endpoint": opt.Endpoint} {
		if v != "" {
			a.Strings[k] = v
		}
	}
	if m := opt.Model; m != nil && m.Dialect != "" {
		a.Strings["dialect"] = opt.For(m.Dialect)
	}
	return a
}

// sentParameters adds the parameter values a request sends to a: fields, by catalog parameter key (a
// field the request leaves empty sends nothing), and the dialect's Extra fields that name a parameter of
// the model (by name, dotted path or alias). Each goes under parameters.<name> and parameters.<key>: a
// number for a parameter with bounds and no values, else a string (a parameter the catalog does not list
// goes under parameters.<key>, as both).
func sentParameters(a catalog.Attrs, m *catalog.Model, d string, fields map[string]string, x neutral.Extra) catalog.Attrs {
	if a.Strings == nil {
		a.Strings = map[string]string{}
	}
	if a.Numbers == nil {
		a.Numbers = map[string]*big.Rat{}
	}
	put := func(p catalog.Parameter, known bool, v string) {
		names := []string{"parameters." + p.ID()}
		if p.Name != "" && p.Name != p.ID() {
			names = append(names, "parameters."+p.Name)
		}
		r, ok := catalog.ParseNumber(v)
		number := ok && (!known || len(p.Values) == 0 && (p.Min != nil || p.Max != nil))
		for _, n := range names {
			if number {
				a.Numbers[n] = r
			}
			if !known || !number {
				a.Strings[n] = v
			}
		}
	}
	for key, v := range fields {
		if v == "" {
			continue
		}
		p, ok := m.Parameter(key)
		if !ok {
			p = catalog.Parameter{Name: key}
		}
		put(p, ok, v)
	}
	extra := x.Of(d)
	if len(extra) == 0 {
		return a
	}
	ps := m.Parameters
	if m.Provider != nil {
		ps = append(append([]catalog.Parameter(nil), ps...), m.Provider.Parameters...)
	}
	for _, p := range ps {
		if p.Dialect != "" && p.Dialect != d && p.Dialect != m.Dialect {
			continue
		}
		for _, name := range append([]string{p.Name}, p.Aliases...) {
			if raw, ok := valueAt(extra, name); ok {
				if len(p.Values) > 0 {
					raw = taggedValue(raw)
				}
				put(p, true, raw)
				break
			}
		}
	}
	return a
}

// valueAt reads a field at a dotted path in Extra fields: a string as it is, other JSON as its text.
func valueAt(fields map[string]json.RawMessage, path string) (string, bool) {
	head, rest, nested := strings.Cut(path, ".")
	raw, ok := fields[head]
	for ok && nested {
		var o map[string]json.RawMessage
		if json.Unmarshal(raw, &o) != nil {
			return "", false
		}
		head, rest, nested = strings.Cut(rest, ".")
		raw, ok = o[head]
	}
	if !ok || string(raw) == "null" {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	return string(raw), true
}

// taggedValue is the value of a parameter of listed words as a request writes it: the word, or an object
// tagged with it (Gemini's transcription mode, the string "smart" or {"type": "smart", ...}), read as its
// type member. Other text is as it is.
func taggedValue(raw string) string {
	if !strings.HasPrefix(raw, "{") {
		return raw
	}
	var o struct {
		Type *string `json:"type"`
	}
	if json.Unmarshal([]byte(raw), &o) == nil && o.Type != nil {
		return *o.Type
	}
	return raw
}
