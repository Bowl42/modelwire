// Package modelwire holds what the model-listing codecs share: taking typed fields from a JSON object so
// that whatever is not taken (null, another type, an unknown field) stays for Extra, and reading and
// writing the page parameters of a listing's query.
package modelwire

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Str removes a field holding a string and returns it; a field of another kind (null) stays.
func Str(o wirejson.Object, name string) string {
	var s string
	if raw, ok := o[name]; ok && json.Unmarshal(raw, &s) == nil && string(raw) != "null" {
		delete(o, name)
	}
	return s
}

// Int removes a field holding an integer and returns it; nil when absent or of another kind.
func Int(o wirejson.Object, name string) *int {
	var n int
	if raw, ok := o[name]; ok && string(raw) != "null" && json.Unmarshal(raw, &n) == nil {
		delete(o, name)
		return &n
	}
	return nil
}

// Int64 is Int for a Unix time; 0 when absent.
func Int64(o wirejson.Object, name string) int64 {
	var n int64
	if raw, ok := o[name]; ok && string(raw) != "null" && json.Unmarshal(raw, &n) == nil {
		delete(o, name)
	}
	return n
}

// Float removes a field holding a number.
func Float(o wirejson.Object, name string) *float64 {
	var f float64
	if raw, ok := o[name]; ok && string(raw) != "null" && json.Unmarshal(raw, &f) == nil {
		delete(o, name)
		return &f
	}
	return nil
}

// Bool removes a field holding a boolean.
func Bool(o wirejson.Object, name string) *bool {
	var b bool
	if raw, ok := o[name]; ok && string(raw) != "null" && json.Unmarshal(raw, &b) == nil {
		delete(o, name)
		return &b
	}
	return nil
}

// Strings removes a field holding an array of strings.
func Strings(o wirejson.Object, name string) []string {
	var l []string
	if raw, ok := o[name]; ok && string(raw) != "null" && json.Unmarshal(raw, &l) == nil {
		delete(o, name)
		if l == nil {
			l = []string{}
		}
		return l
	}
	return nil
}

// Ints removes a field holding an array of integers.
func Ints(o wirejson.Object, name string) []int {
	var l []int
	if raw, ok := o[name]; ok && string(raw) != "null" && json.Unmarshal(raw, &l) == nil {
		delete(o, name)
		if l == nil {
			l = []int{}
		}
		return l
	}
	return nil
}

// SetStr sets a field when s is not empty; SetInt, SetFloat, SetBool when set; SetList when not nil.
func SetStr(b *wirejson.Builder, name, s string) {
	if s != "" {
		b.Set(name, s)
	}
}

func SetInt(b *wirejson.Builder, name string, n *int) {
	if n != nil {
		b.Set(name, *n)
	}
}

func SetFloat(b *wirejson.Builder, name string, f *float64) {
	if f != nil {
		b.Set(name, *f)
	}
}

func SetBool(b *wirejson.Builder, name string, v *bool) {
	if v != nil {
		b.Set(name, *v)
	}
}

func SetList[T any](b *wirejson.Builder, name string, l []T) {
	if l != nil {
		b.Set(name, l)
	}
}

// Page is how a dialect names its page parameters in the query.
type Page struct {
	Limit, After, Before string // query names; "" where the dialect has none
}

// EncodeQuery renders a listing's page and the dialect's other query parameters (kept in Extra); a page
// setting the dialect has no parameter for is warned about and left out.
func EncodeQuery(dialectName string, p Page, r *neutral.ModelsRequest, warn func(path, msg string)) string {
	q := url.Values{}
	if pg := r.Page; pg != nil {
		set := func(param, path, v string) {
			if v == "" {
				return
			}
			if param == "" {
				warn(path, "the listing takes no such page parameter; removed")
				return
			}
			q.Set(param, v)
		}
		if pg.Limit != nil {
			set(p.Limit, "page.limit", strconv.Itoa(*pg.Limit))
		}
		set(p.After, "page.after", pg.After)
		set(p.Before, "page.before", pg.Before)
		if pg.Number != nil {
			warn("page.number", "the listing does not page by number; removed")
		}
		if pg.Order != "" {
			warn("page.order", "the listing has no order parameter; removed")
		}
	}
	for k, v := range mediawire.Wire(r.Extra, dialectName) {
		var l []string
		if json.Unmarshal(v, &l) == nil && l != nil {
			q[k] = l
			continue
		}
		q.Set(k, mediawire.FormValue(v))
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

// DecodeQuery reads a listing's query back: the page parameters into Page, the rest into Extra.
func DecodeQuery(dialectName string, p Page, q url.Values, r *neutral.ModelsRequest) error {
	page := func() *neutral.Page {
		if r.Page == nil {
			r.Page = &neutral.Page{}
		}
		return r.Page
	}
	for k, vs := range q {
		v := vs[0]
		switch {
		case k == p.Limit && p.Limit != "":
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("%s: %s: %w", dialectName, k, err)
			}
			page().Limit = &n
		case k == p.After && p.After != "":
			page().After = v
		case k == p.Before && p.Before != "":
			page().Before = v
		default:
			if len(vs) > 1 {
				r.Extra.Set(dialectName, k, mediawire.JSON(vs))
			} else {
				r.Extra.Set(dialectName, k, mediawire.JSON(v))
			}
		}
	}
	return nil
}

// Split cuts a request path into the path and its query.
func Split(w *wire.Inbound) (string, url.Values, error) {
	u, err := url.Parse(w.Path)
	if err != nil {
		return "", nil, err
	}
	return u.Path, u.Query(), nil
}

// Keep stores the fields of an object not taken in Extra, null fields included as they came.
func Keep(x *neutral.Extra, dialectName string, o wirejson.Object) {
	for k, v := range o {
		x.Set(dialectName, k, v)
	}
}

// Unwritten reports, through opt.Lost (codes response_field, foreign_field), what of a model the encoder of a dialect does not write: each field
// that is set and not among writes (the ModelInfo JSON names), and Extra kept for other dialects. path
// prefixes the field names (models[2].).
func Unwritten(m neutral.ModelInfo, opt wire.ResponseOptions, own, path string, writes ...string) {
	if opt.Diag == nil {
		return
	}
	b, _ := json.Marshal(m)
	var set map[string]json.RawMessage
	_ = json.Unmarshal(b, &set)
	for k := range set {
		if k == "extra" || k == "id" {
			continue
		}
		written := false
		for _, w := range writes {
			written = written || w == k
		}
		if !written {
			opt.Lost("response_field", path+k, "%s does not write %s", own, k)
		}
	}
	for d := range m.Extra {
		if d != own {
			opt.Lost("foreign_field", path+"extra", "fields kept for %s", d)
		}
	}
}
