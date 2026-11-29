package wire

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
)

// ModeSelect is how the catalog says a request chooses a service mode: the first of the mode's ways that
// works on a single request (fields, a header), else the first one, which names another endpoint (batch)
// or a setting outside the request.
// ok is false when the catalog does not say.
func ModeSelect(m *catalog.Model, mode string) (catalog.ModeSelect, bool) {
	if m == nil || mode == "" {
		return catalog.ModeSelect{}, false
	}
	md, ok := m.Mode(mode)
	if !ok || len(md.Select) == 0 {
		return catalog.ModeSelect{}, false
	}
	for _, s := range md.Select {
		if s.PerRequest() {
			return s, true
		}
	}
	return md.Select[0], true
}

// FieldOrder lists a mode's fields by path, for a stable request.
func FieldOrder(fields map[string]any) []string {
	out := make([]string, 0, len(fields))
	for k := range fields {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SelectNote notes a service mode an encoder renders as the catalog's way of choosing it: the fields and
// header it writes say the mode only through the catalog, so a decoder without the model reads them back
// as fields, not as the mode.
func SelectNote(d *Diagnosis, mode string, sel catalog.ModeSelect) {
	if d == nil {
		return
	}
	var how []string
	for _, k := range FieldOrder(sel.Fields) {
		how = append(how, fmt.Sprintf("%s %v", k, sel.Fields[k]))
	}
	if sel.Header != nil {
		how = append(how, "header "+sel.Header.Name+": "+sel.Header.Value)
	}
	d.Note("mode_sent_as", "service_mode", "mode %s is sent as %s, as the catalog says the model selects it", mode, strings.Join(how, ", "))
}
