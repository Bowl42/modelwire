package catalog

import (
	"encoding/json"
	"strings"
)

// Location is where on a provider a request goes: a site, a region of it, a deployment scope and an
// endpoint (by key).
type Location struct {
	Site, Region, Scope, Endpoint string
}

// Listing returns the site listing that applies at a location: of the site's listings, the one whose
// regions, scopes and endpoints hold the location (a listing that leaves one open covers what no other
// listing names); one naming more of them wins over one that leaves them open.
func (m *Model) Listing(loc Location) (SiteListing, bool) {
	if i := m.listingIndex(loc); i >= 0 {
		return m.Sites[i], true
	}
	return SiteListing{}, false
}

// listingIndex is the index in Sites of the listing that applies at a location (Listing); -1: none.
func (m *Model) listingIndex(loc Location) int {
	best, score := -1, -1
	for i, x := range m.Sites {
		if x.Site != loc.Site {
			continue
		}
		r, c, e := fit(x.Regions, loc.Region), fit(x.Scopes, loc.Scope), fit(x.Endpoints, loc.Endpoint)
		if r < 0 || c < 0 || e < 0 {
			continue
		}
		if r+c+e > score {
			best, score = i, r+c+e
		}
	}
	return best
}

// fit is 1 when the list names v, 0 when the list is empty (it covers what others do not name), -1 when
// it names other values.
func fit(l []string, v string) int {
	if len(l) == 0 {
		return 0
	}
	if v != "" && contains(l, v) {
		return 1
	}
	return -1
}

// LifecycleIn returns the lifecycle label and dates that hold at a location: those of the listing that
// applies there, else the model's own. A listing that states no lifecycle or no dates leaves the model's.
func (m *Model) LifecycleIn(loc Location) (string, *LifecycleDates) {
	l, d := m.Lifecycle, m.Dates
	if x, ok := m.Listing(loc); ok {
		if x.Lifecycle != "" {
			l = x.Lifecycle
		}
		if x.Dates != nil {
			d = x.Dates
		}
	}
	return l, d
}

// At returns the model as it is served at a location: the listing that applies there merged in, as an apis
// block merges (objects merge, arrays and scalars replace, constraints add, unknown paths removed), after
// the dialect's apis block on a view made by For, and on such a view the listing's own apis block for the
// dialect last; its lifecycle, dates, ids and migration replace the file's. Without a listing for the location the facts are the model's.
func (m *Model) At(loc Location) (*Model, error) {
	x, ok := m.Listing(loc)
	if !ok {
		v := *m
		v.Location = loc
		return &v, nil
	}
	var doc, l map[string]any
	if err := json.Unmarshal(m.raw, &doc); err != nil {
		return nil, err
	}
	b, err := json.Marshal(x)
	if err != nil {
		return nil, err
	}
	// the listing as written: re-read it from the file so capability blocks come through unchanged
	for _, raw := range rawListings(doc) {
		if same(raw, b) {
			l = raw
		}
	}
	for k, v := range l {
		switch k {
		case "site", "regions", "scopes", "endpoints", "ids", "unknown", "note", "sources", "apis", "models":
		case "constraints":
			old, _ := doc["constraints"].([]any)
			doc["constraints"] = append(old, v.([]any)...)
		case "lifecycle", "dates", "released_at", "access_conditions", "migration":
			doc[k] = v
		default:
			doc[k] = merge(doc[k], v)
		}
	}
	for _, p := range unknownList(l) {
		drop(doc, strings.Split(p.(string), "."))
	}
	// on a dialect's view, the listing's own apis block for that dialect merges last
	if m.Dialect != "" {
		apis, _ := l["apis"].([]any)
		for _, a := range apis {
			if a, ok := a.(map[string]any); ok && a["dialect"] == m.Dialect {
				mergeAPI(doc, a)
			}
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	v, err := parseModel(out)
	if err != nil {
		return nil, err
	}
	v.Publisher, v.Provider, v.Offer, v.Dialect, v.Location, v.Overlay = m.Publisher, m.Provider, m.Offer, m.Dialect, loc, m.Overlay
	return v, nil
}

func rawListings(doc map[string]any) []map[string]any {
	l, _ := doc["sites"].([]any)
	var out []map[string]any
	for _, x := range l {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// same reports whether a raw listing is the typed one (same site, regions and scopes).
func same(raw map[string]any, typed []byte) bool {
	var t SiteListing
	if json.Unmarshal(typed, &t) != nil {
		return false
	}
	b, _ := json.Marshal(raw)
	var r SiteListing
	if json.Unmarshal(b, &r) != nil {
		return false
	}
	return r.Site == t.Site && strings.Join(r.Regions, ",") == strings.Join(t.Regions, ",") &&
		strings.Join(r.Scopes, ",") == strings.Join(t.Scopes, ",") && strings.Join(r.Endpoints, ",") == strings.Join(t.Endpoints, ",")
}
