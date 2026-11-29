package wire

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// A request that leaves a field out means "the default", and whose default depends on what the request
// was written for: an OpenAI speech request without response_format means mp3, the same omission sent to
// an endpoint whose default is pcm means pcm. CompareDefaults compares, for each field the request leaves
// out, the effective default where the request was written (the source context) with the target's, on
// neutral paths and neutral values (FieldPaths).

// DefaultSide is one side of a comparison of defaults: the dialect, and where known the catalog endpoint
// and model (viewed for the dialect), with the dialect codec's field table and the request's attributes
// for the model's conditions.
type DefaultSide struct {
	Dialect  string
	Endpoint *catalog.Endpoint
	Model    *catalog.Model
	// Registry holds the dialect's own field defaults; nil: catalog.Vocabulary().
	Registry *catalog.Registry
	// Paths is the codec's field table; nil where the dialect's codec states none.
	Paths []FieldPath
	// Attrs are the request's attributes, for the conditions of the model's request_field_defaults
	// (RequestAttrs).
	Attrs catalog.Attrs
}

// CompareDefaults reports, for each field of the target's table that the request leaves out, how its
// meaning on the target compares with its meaning in the source context:
//
//   - both effective defaults known and equal: a Note defaults_equivalent naming the field and the value;
//   - either unknown (no default stated, a conditional default unresolved, a field or value the side's
//     table cannot map): a Note defaults_unknown naming the field and which side, and why;
//   - both known and different: an issue default_differs, Kind Differs, Scope endpoint, with the action
//     set to the source's effective default (changes_output_format for a format field, else
//     changes_representation).
//
// A side's effective default is the most specific stated: the model's request_field_defaults whose
// conditions hold (the entry with the most conditions first; an entry whose conditions cannot be decided
// for the request, at a boundary the sources leave open or on an attribute the request and options leave
// unknown, makes the default unresolved, with no fall-through to a less specific one), else the endpoint's
// dialect_behavior field_defaults for the dialect, else the registry dialect's field_defaults. Formats are
// compared as descriptions, part by part: a part one states and the other leaves open makes the
// comparison unknown.
func CompareDefaults(req any, target, source DefaultSide, d *Diagnosis) {
	if d == nil {
		return
	}
	for _, tp := range target.Paths {
		if v, _ := ValueAt(req, tp.Path); v != nil {
			continue // set: its meaning is the request's own
		}
		tv := target.effective(tp)
		var sv sideDefault
		if sp, ok := source.path(tp.Path); ok {
			sv = source.effective(sp)
		} else {
			sv.why = source.Dialect + " has no field for " + tp.Path
		}
		switch {
		case sv.why != "" || tv.why != "":
			var msg []string
			if sv.why != "" {
				msg = append(msg, "in the source context ("+source.Dialect+") "+sv.why)
			}
			if tv.why != "" {
				msg = append(msg, "on the target ("+target.Dialect+") "+tv.why)
			}
			d.Note("defaults_unknown", tp.Path, "left out, what %s means is not known: %s", tp.Path, strings.Join(msg, "; "))
		default:
			equal, open := sameDefault(sv.value, tv.value)
			switch {
			case equal:
				d.Note("defaults_equivalent", tp.Path, "left out, %s means %s in the source context and on the target", tp.Path, valueText(tv.value))
			case open != "":
				d.Note("defaults_unknown", tp.Path, "left out, what %s means is not known: the source's default (%s) and the target's (%s) agree on what both state, but only one states its %s",
					tp.Path, valueText(sv.value), valueText(tv.value), open)
			default:
				impact := ImpactChangesRepresentation
				if tp.Format {
					impact = ImpactChangesOutputFormat
				}
				set := Set("set", impact, tp.Path, sv.value)
				set.Reason = "what the request means in its source context (" + source.Dialect + ", " + sv.from + ")"
				src := Source{Fact: tv.fact, Ref: tv.ref}
				if target.Model != nil {
					src.Model = target.Model.ID
				}
				d.Add(Issue{Code: "default_differs", Kind: Differs, Scope: ScopeEndpoint, Path: tp.Path,
					Message: "left out, " + tp.Path + " means " + valueText(sv.value) + " in the source context (" + source.Dialect + ", " + sv.from +
						") but " + valueText(tv.value) + " on the target (" + target.Dialect + ", " + tv.from + ")",
					Source: src, Actions: []Action{set}})
			}
		}
	}
}

// sideDefault is a side's effective default of a field: its neutral value, where it is stated (from: the
// model, the endpoint, the dialect; fact and ref: the catalog fact and its source), or why it is unknown.
type sideDefault struct {
	value     any
	from      string
	fact, ref string
	why       string
}

func (s DefaultSide) path(p string) (FieldPath, bool) {
	for _, x := range s.Paths {
		if x.Path == p {
			return x, true
		}
	}
	return FieldPath{}, false
}

// effective resolves a side's effective default of a field and maps it to its neutral value.
func (s DefaultSide) effective(fp FieldPath) sideDefault {
	out, stated := s.stated(fp.Field)
	if out.why != "" {
		return out
	}
	if !stated {
		out.why = "no default of " + fp.Field + " is stated"
		return out
	}
	raw := out.value
	if fp.Value != nil {
		v, ok := fp.Value(raw, s.Model)
		if !ok {
			out.why = "the default " + valueText(raw) + " of " + fp.Field + " has no known meaning"
			return out
		}
		out.value = v
	}
	return out
}

// stated finds the most specific default of a wire field the side states.
func (s DefaultSide) stated(field string) (sideDefault, bool) {
	if m := s.Model; m != nil {
		var l []catalog.RequestFieldDefault
		for _, x := range m.RequestFieldDefaults {
			if x.Field == field {
				l = append(l, x)
			}
		}
		sort.SliceStable(l, func(i, j int) bool { return len(l[i].When) > len(l[j].When) })
		for _, x := range l {
			switch hold, why := decideDefault(m, x.When, s.Attrs); {
			case why != "":
				return sideDefault{why: "the model's conditional default of " + field + " is unresolved: " + why}, false
			case hold:
				return sideDefault{value: x.Value, from: "the model's default", fact: "request_field_defaults." + field, ref: modelRef(m)}, true
			}
		}
	}
	if e := s.Endpoint; e != nil {
		for _, b := range e.DialectBehavior {
			if b.Dialect != s.Dialect {
				continue
			}
			for _, x := range b.FieldDefaults {
				if x.Field == field {
					ref := ""
					if x.Source != nil {
						ref = x.Source.Ref
					} else if b.Source != nil {
						ref = b.Source.Ref
					}
					return sideDefault{value: x.Value, from: "the endpoint's default", fact: "dialect_behavior.field_defaults." + field, ref: ref}, true
				}
			}
		}
	}
	reg := s.Registry
	if reg == nil {
		reg = catalog.Vocabulary()
	}
	for _, x := range reg.Dialects[s.Dialect].FieldDefaults {
		if x.Field == field {
			ref := ""
			if x.Source != nil {
				ref = x.Source.Ref
			}
			return sideDefault{value: x.Value, from: "the dialect's default", fact: "field_defaults." + field, ref: ref}, true
		}
	}
	return sideDefault{}, false
}

func modelRef(m *catalog.Model) string { return FactSource(m, "", nil).Ref }

// decideDefault decides the conditions of a default for a request: hold, or why it cannot be decided (a
// condition met at a boundary the sources leave open, or on an attribute the request and the options
// leave unknown); neither: they do not hold. One condition that certainly fails decides.
func decideDefault(m *catalog.Model, when []catalog.Condition, a catalog.Attrs) (hold bool, why string) {
	unknown := ""
	for i := range when {
		c := when[i]
		if c.Op != "within" && !attrKnown(a, c.Attr) {
			if unknown == "" {
				unknown = "the request leaves " + c.Attr + " unknown"
			}
			continue
		}
		h, open := m.Decide(when[i:i+1], a)
		switch {
		case open:
			if unknown == "" {
				unknown = c.Attr + " is at a boundary the sources leave open"
			}
		case !h:
			return false, ""
		}
	}
	return unknown == "", unknown
}

// knownAbsent are the attributes whose absence is itself known: a parameter the request does not send, the
// standard mode, the global region, no API version, what the request carries and reads.
var knownAbsent = []string{"mode", "region", "api_version", "account", "request", "tool_types", "input_modalities", "output_modalities"}

// attrKnown reports whether the attributes say what an attribute is (absent: known for those whose absence
// is a state of the request, unknown for the rest).
func attrKnown(a catalog.Attrs, name string) bool {
	if _, ok := a.Strings[name]; ok {
		return true
	}
	if _, ok := a.Sets[name]; ok {
		return true
	}
	if _, ok := a.Numbers[name]; ok {
		return true
	}
	return strings.HasPrefix(name, "parameters.") || strings.HasPrefix(name, "tool_options.") || contains(knownAbsent, name)
}

// sameDefault compares two neutral values: formats part by part (open names a part only one states, where
// they agree on the rest), others as exact JSON values.
func sameDefault(a, b any) (equal bool, open string) {
	fa, okA := a.(neutral.AudioFormat)
	fb, okB := b.(neutral.AudioFormat)
	if okA && okB {
		if fa.Conflict(fb) != "" {
			return false, ""
		}
		if reflect.DeepEqual(fa, fb) {
			return true, ""
		}
		return false, formatOpen(fa, fb)
	}
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && (string(x) == string(y) || rawEqual(x, y)), ""
}

// formatOpen names the first part of two agreeing formats only one of them states.
func formatOpen(a, b neutral.AudioFormat) string {
	switch {
	case (a.Container == "") != (b.Container == ""):
		return "container"
	case (a.Codec == "") != (b.Codec == ""):
		return "codec"
	case (a.PCM == nil) != (b.PCM == nil):
		return "pcm"
	case (a.SampleRate == nil) != (b.SampleRate == nil):
		return "sample_rate"
	case (a.Channels == nil) != (b.Channels == nil):
		return "channels"
	}
	return "bitrate"
}

func valueText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return string(b)
}

// TargetEndpoint is the catalog endpoint a request goes to: on the site of the model view's provider
// (opt.Site; empty: its only site), the endpoint opt.Endpoint names, else the one serving the dialect in
// opt.Region. Nil where the catalog does not say.
func TargetEndpoint(opt EncodeOptions, dialect string) *catalog.Endpoint {
	m := opt.Model
	if m == nil || m.Provider == nil {
		return nil
	}
	site, ok := m.Provider.Site(opt.Site)
	if !ok {
		return nil
	}
	if opt.Endpoint != "" {
		for i := range site.Endpoints {
			if e := &site.Endpoints[i]; e.Key == opt.Endpoint && contains(e.Dialects, dialect) {
				return e
			}
		}
		return nil
	}
	e, ok := site.Endpoint(dialect, opt.Region)
	if !ok {
		return nil
	}
	return &e
}
