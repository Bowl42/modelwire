package catalog

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Capabilities are facts about a target stated by whoever uses the catalog, not by the catalog: false says
// the target lacks a capability the catalog gives the model, true that it has one the catalog says it
// lacks. A gateway learns them (dialect.WithCapabilities, per request) or states them in an overlay
// (ModelOverlay.Capabilities). Keys are capability paths in the catalog's constraint-target words:
//
//   - model: false, the model is not served there at all;
//   - request_fields.<field>: the request field (request_fields.temperature, request_fields.reasoning.summary);
//   - modalities.input.<modality>: input of a modality (text, image, audio, video, pdf);
//   - tools.server.<name>, tools.client.<name>: a built-in tool, by the catalog's neutral name;
//   - tools.<flag>: a yes/no fact of the tools block (function, freeform, choice, forced_choice, parallel,
//     result_images, ...); likewise conversation.<flag> (mid_system, assistant_prefill, ...),
//     delivery.<flag>, pdf.available, and a top-level yes/no fact (token_count_api);
//   - structured_output.formats.<format>, cache.modes.<mode>: one value of the list;
//   - thinking.levels.<level>, thinking.modes.<mode>: a thinking word;
//   - modes.<name>: a service mode.
//
// Paths that name one fact are one capability: pdf.available is modalities.input.pdf (CanonicalCapability),
// the path Check reports PDF input under.
type Capabilities map[string]bool

// capabilityAliases are the paths that name a fact another path names too, by the path Check reports it
// under.
var capabilityAliases = map[string]string{"pdf.available": "modalities.input.pdf"}

// CanonicalCapability is the path a capability is known by: the one Check reports it under, for a path
// that names the same fact as another (pdf.available is modalities.input.pdf); any other path as it is.
func CanonicalCapability(path string) string {
	if c, ok := capabilityAliases[path]; ok {
		return c
	}
	return path
}

// States reports whether the capabilities say anything of the fact at path, under any of its spellings,
// and what.
func (caps Capabilities) States(path string) (has, ok bool) {
	path = CanonicalCapability(path)
	if has, ok = caps[path]; ok {
		return has, true
	}
	for k, v := range caps {
		if CanonicalCapability(k) == path {
			return v, true
		}
	}
	return false, false
}

// canonical is the capabilities by their canonical paths; two spellings of one fact that disagree are
// an error.
func (caps Capabilities) canonical() (Capabilities, error) {
	out := make(Capabilities, len(caps))
	for k, v := range caps {
		c := CanonicalCapability(k)
		if w, dup := out[c]; dup && w != v {
			return nil, fmt.Errorf("capability %s: stated both true and false (as %s and another spelling)", c, k)
		}
		out[c] = v
	}
	return out, nil
}

// Apply returns a copy of a model view with the capabilities layered over its facts: every check and every
// rendering of the copy sees the model as they say. The view itself is not changed. A path that is not a
// capability path is an error.
func (caps Capabilities) Apply(m *Model) (*Model, error) {
	if m == nil {
		return nil, fmt.Errorf("no model to apply capabilities to")
	}
	if len(caps) == 0 {
		return m, nil
	}
	caps, err := caps.canonical()
	if err != nil {
		return nil, err
	}
	c := *m
	keys := make([]string, 0, len(caps))
	for k := range caps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := override(&c, k, caps[k]); err != nil {
			return nil, fmt.Errorf("capability %s: %w", k, err)
		}
	}
	return &c, nil
}

func override(m *Model, path string, has bool) error {
	head, rest, _ := strings.Cut(path, ".")
	switch head {
	case "model":
		if rest != "" || has {
			return fmt.Errorf("only model: false (not served there) is a capability")
		}
		m.Constraints = append(append([]Constraint(nil), m.Constraints...),
			Constraint{Target: "model", Effect: "unavailable", Note: "not served there, as the caller's capabilities say"})
		return nil
	case "request_fields":
		if rest == "" {
			break
		}
		fs := make(map[string]bool, len(m.RequestFields)+1)
		for k, v := range m.RequestFields {
			fs[k] = v
		}
		fs[rest] = has
		m.RequestFields = fs
		return nil
	case "modalities":
		modality, ok := strings.CutPrefix(rest, "input.")
		if !ok || modality == "" {
			break
		}
		if modality == "pdf" {
			pdf := &PDF{}
			if m.PDF != nil {
				*pdf = *m.PDF
			}
			pdf.Available = &has
			m.PDF = pdf
			return nil
		}
		mo := &Modalities{}
		if m.Modalities != nil {
			*mo = *m.Modalities
		}
		mo.Input = setMember(mo.Input, modality, has)
		if mo.Input == nil {
			mo.Input = []string{}
		}
		m.Modalities = mo
		return nil
	case "tools":
		t := &Tools{}
		if m.Tools != nil {
			*t = *m.Tools
		}
		m.Tools = t
		if side, name, ok := strings.Cut(rest, "."); ok && (side == "server" || side == "client") {
			list := &t.Server
			if side == "client" {
				list = &t.Client
			}
			var out []BuiltinTool
			found := false
			for _, x := range *list {
				if x.Name == name {
					found = true
					if !has {
						continue
					}
				}
				out = append(out, x)
			}
			if has && !found {
				out = append(out, BuiltinTool{Name: name})
			}
			if out == nil {
				out = []BuiltinTool{}
			}
			*list = out
			return nil
		}
		return setFlag(t, rest, has)
	case "structured_output":
		format, ok := strings.CutPrefix(rest, "formats.")
		if !ok || format == "" {
			break
		}
		so := &StructuredOutput{}
		if m.StructuredOutput != nil {
			*so = *m.StructuredOutput
		}
		so.Formats = setMember(so.Formats, format, has)
		if so.Formats == nil {
			so.Formats = []string{}
		}
		m.StructuredOutput = so
		return nil
	case "cache":
		mode, ok := strings.CutPrefix(rest, "modes.")
		if !ok || mode == "" {
			break
		}
		c := &Cache{}
		if m.Cache != nil {
			*c = *m.Cache
		}
		c.Modes = setMember(c.Modes, mode, has)
		if c.Modes == nil {
			c.Modes = []string{}
		}
		m.Cache = c
		return nil
	case "thinking":
		of, word, ok := strings.Cut(rest, ".")
		if !ok || word == "" || of != "levels" && of != "modes" {
			break
		}
		th := &Thinking{}
		if m.Thinking != nil {
			*th = *m.Thinking
		}
		m.Thinking = th
		kind := strings.TrimSuffix(of, "s")
		var unsupported []UnsupportedWord
		for _, u := range th.Unsupported {
			if !(u.Of == kind && u.Word == word) {
				unsupported = append(unsupported, u)
			}
		}
		if of == "levels" {
			var levels []ThinkingLevel
			found := false
			for _, l := range th.Levels {
				if l.Name == word {
					found = true
					if !has {
						continue
					}
				}
				levels = append(levels, l)
			}
			if has && !found {
				levels = append(levels, ThinkingLevel{Name: word})
			}
			th.Levels = levels
		} else {
			var modes []ThinkingMode
			found := false
			for _, md := range th.Modes {
				if md.Name == word {
					found = true
					if !has {
						continue
					}
				}
				modes = append(modes, md)
			}
			if has && !found {
				modes = append(modes, ThinkingMode{Name: word})
			}
			th.Modes = modes
		}
		if !has {
			unsupported = append(unsupported, UnsupportedWord{Word: word, Of: kind, Response: "unstated",
				Note: "not taken there, as the caller's capabilities say"})
		}
		th.Unsupported = unsupported
		return nil
	case "modes":
		if rest == "" {
			break
		}
		var modes []Mode
		found := false
		for _, md := range m.Modes {
			if md.Name == rest {
				found = true
				md.Available = &has
			}
			modes = append(modes, md)
		}
		if !found {
			modes = append(modes, Mode{Name: rest, Available: &has})
		}
		m.Modes = modes
		return nil
	case "conversation":
		c := &Conversation{}
		if m.Conversation != nil {
			*c = *m.Conversation
		}
		m.Conversation = c
		return setFlag(c, rest, has)
	case "delivery":
		d := &Delivery{}
		if m.Delivery != nil {
			*d = *m.Delivery
		}
		m.Delivery = d
		return setFlag(d, rest, has)
	case "pdf":
		pdf := &PDF{}
		if m.PDF != nil {
			*pdf = *m.PDF
		}
		m.PDF = pdf
		return setFlag(pdf, rest, has)
	default:
		if rest == "" {
			return setFlag(m, head, has)
		}
	}
	return fmt.Errorf("not a capability path")
}

// setMember adds s to a list (has) or removes it.
func setMember(l []string, s string, has bool) []string {
	var out []string
	found := false
	for _, x := range l {
		if x == s {
			found = true
			if !has {
				continue
			}
		}
		out = append(out, x)
	}
	if has && !found {
		out = append(out, s)
	}
	return out
}

// setFlag sets the *bool field of a struct whose JSON name is name.
func setFlag(v any, name string, has bool) error {
	rv := reflect.ValueOf(v).Elem()
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		tag, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		if tag != name {
			continue
		}
		if rt.Field(i).Type != reflect.TypeOf((*bool)(nil)) {
			return fmt.Errorf("%s is not a yes/no fact", name)
		}
		b := has
		rv.Field(i).Set(reflect.ValueOf(&b))
		return nil
	}
	return fmt.Errorf("not a capability path")
}
