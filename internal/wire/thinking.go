package wire

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Thinking settings travel in the request fields of a registry thinking control (catalog registry
// "controls"): per dialect, a list of fields, each with the role of the setting it carries (switch, depth,
// budget, display, retention, split). EncodeThinking and DecodeThinking are the one mapping between those
// fields and neutral.Thinking; codecs only place the fields in their bodies.

// ThinkingField is a request field a thinking setting renders to: its dotted path (relative to the root
// the encoder was given) and its JSON value.
type ThinkingField struct {
	Path  string
	Value json.RawMessage
}

// EncodeThinking renders thinking settings for a dialect into the fields of a thinking control: the
// model's (opt.Model), else t.Control where the control lists the dialect and t was decoded on it
// (t.Origin) or set by the caller (no Origin), else the
// dialect's own (registry own_controls); a dialect without one takes no thinking settings. Root is the
// object the codec places the fields in (parameters for a DashScope body; empty: the request
// body): only fields under it count, and paths come back relative to it. A setting the control has no
// field for on the dialect, or two settings that ask for one field different things, are reported to d
// as issues of the dialect's scope (and left out of the fields); how a setting is sent where its field is
// not its own is a note. Check and encoding call it alike (d nil: nothing is reported).
//
// A field takes the catalog word as is (mode name; the level's value, else the word the request used,
// else its name; display name), a number for a budget, or, where the registry types it, a flag's JSON or
// a value that selects a mode. A budget or display written in the object of a switch the request leaves
// unset (thinking.budget_tokens, thinking.type) turns thinking on there: with a budget the model's mode
// with a budget range, else one that thinks fully; else its default mode, else the first that thinks.
func EncodeThinking(dialectName, root string, t *neutral.Thinking, opt EncodeOptions, d *Diagnosis) ([]ThinkingField, error) {
	if t.Empty() {
		return nil, nil
	}
	e := &thinkingEncoder{dialect: dialectName, t: t, endpoint: opt.Endpoint, d: d}
	if m := opt.Model; m != nil {
		e.th, e.model = m.Thinking, m.ID
	}
	name, err := e.control(root)
	if err != nil {
		return nil, err
	}
	e.name = name
	if name != "" {
		e.fields = controlFields(catalog.Vocabulary().Controls[name], dialectName, root)
	}
	e.encode()
	return e.out, nil
}

type thinkingEncoder struct {
	dialect, endpoint, model, name string
	t                              *neutral.Thinking
	th                             *catalog.Thinking
	fields                         []catalog.ControlField
	out                            []ThinkingField
	d                              *Diagnosis
}

// warn reports a setting at path the control cannot carry on the dialect.
func (e *thinkingEncoder) warn(path, format string, a ...any) {
	e.d.Add(Unrep("thinking_unrepresentable", path, ImpactChangesGenerationControl, format, a...))
}

// conflict reports a setting at path that asks for what another setting the request makes says
// otherwise, in the one field both are sent in.
func (e *thinkingEncoder) conflict(path, format string, a ...any) {
	e.d.Add(Issue{Code: "thinking_conflict", Kind: Invalid, Scope: ScopeDialect, Path: path, Message: fmt.Sprintf(format, a...),
		Actions: []Action{Remove(ImpactChangesGenerationControl, path)}})
}

// control chooses the control that renders the settings: the model's; else the request's own (a decoded
// one) where it lists the dialect; else the dialect's own control, the one its publisher documents.
func (e *thinkingEncoder) control(root string) (string, error) {
	reg := catalog.Vocabulary()
	if e.th != nil && e.th.Control != "" {
		if _, ok := reg.Controls[e.th.Control]; !ok {
			return "", fmt.Errorf("%s: thinking control %s is not in the registry", e.model, e.th.Control)
		}
		return e.th.Control, nil
	}
	if c, ok := reg.Controls[e.t.Control]; ok && (e.t.Origin == "" || e.t.Origin == e.dialect) && len(controlFields(c, e.dialect, root)) > 0 {
		return e.t.Control, nil
	}
	return reg.OwnControls[e.dialect].Control, nil
}

// note says how a setting was sent where the field that carries it is not the setting's own (a word sent
// as a yes/no flag): nothing was dropped, but a decoder reads it back as the other setting.
func (e *thinkingEncoder) note(path, format string, a ...any) {
	e.d.Note("thinking_sent_as", path, format, a...)
}

func (e *thinkingEncoder) set(f catalog.ControlField, v any) {
	raw, ok := v.(json.RawMessage)
	if !ok {
		raw, _ = json.Marshal(v)
	}
	e.out = append(e.out, ThinkingField{Path: f.Path, Value: raw})
}

// flag writes a yes/no setting: the flag's JSON, or a boolean for a field the registry gives no flag; a
// flag without an off value is left out for no.
func (e *thinkingEncoder) flag(f catalog.ControlField, yes bool) {
	switch {
	case f.Flag == nil:
		e.set(f, yes)
	case yes:
		e.set(f, f.Flag.On)
	case f.Flag.Off != nil:
		e.set(f, f.Flag.Off)
	}
}

func (e *thinkingEncoder) missing(path, what string) {
	if e.name == "" {
		e.warn(path, "%s takes no thinking control; %s cannot be sent", e.dialect, what)
		return
	}
	e.warn(path, "thinking control %s has no field for it on %s; %s cannot be sent", e.name, e.dialect, what)
}

func (e *thinkingEncoder) encode() {
	t, th := e.t, e.th
	modeDone := false
	if t.Mode != "" {
		if f, v, ok := selecting(e.fields, t.Mode); ok {
			if f.Role == "budget" && t.Budget != nil {
				e.conflict("thinking.mode", "mode %s and a budget both set %s; only the budget can be sent", t.Mode, f.Path)
			} else {
				e.set(f, v)
			}
			modeDone = true
		}
	}
	if f, ok := fieldOf(e.fields, "depth"); ok && t.Level != "" {
		e.set(f, e.levelWord())
	} else if t.Level != "" {
		e.missing("thinking.level", "level "+t.Level)
	}
	if f, ok := fieldOf(e.fields, "budget"); ok && t.Budget != nil {
		e.set(f, *t.Budget)
	} else if t.Budget != nil {
		e.missing("thinking.budget", "the budget")
	}
	e.display()
	for _, x := range []struct {
		role, path, what string
		v                *bool
	}{{"retention", "thinking.retain", "keeping earlier reasoning", t.Retain}, {"split", "thinking.split", "where reasoning goes", t.Split}} {
		if x.v == nil {
			continue
		}
		if f, ok := fieldOf(e.fields, x.role); ok {
			e.flag(f, *x.v)
		} else {
			e.missing(x.path, x.what)
		}
	}
	sw, ok := fieldOf(e.fields, "switch")
	before, onSent := len(e.out), false
	switch {
	case !ok:
		if t.Mode != "" && !modeDone {
			e.missing("thinking.mode", "mode "+t.Mode)
		}
		if t.On != nil && !modeDone {
			e.missing("thinking.on", "turning thinking "+onOff(*t.On))
		}
	case t.Mode != "" && !modeDone:
		if sw.Flag == nil {
			e.set(sw, t.Mode)
		} else if md, ok := th.Mode(t.Mode); ok && md.Thinks != "" {
			e.flag(sw, md.Thinks != "no")
			e.note("thinking.mode", "mode %s was sent as %s %v, the yes/no field that turns thinking on", t.Mode, sw.Path, md.Thinks != "no")
		} else {
			e.warn("thinking.mode", "%s is a yes/no field and the catalog does not say whether mode %s thinks", sw.Path, t.Mode)
			if t.On != nil {
				e.on(sw, *t.On)
				onSent = true
			}
		}
	case t.On != nil:
		e.on(sw, *t.On)
		onSent = true
	case sw.Flag == nil && e.underSwitch(sw):
		if md, ok := modeThatThinks(th, true, t.Budget != nil); ok {
			e.set(sw, md.Name)
		}
	}
	// the mode was sent, and says whether thinking is on, where nothing else wrote the switch
	modeSays := t.On != nil && t.Mode != "" && !onSent && (ok && !modeDone && len(e.out) > before || !ok && modeDone)
	if modeSays {
		// the mode, written, says whether thinking is on
		if md, known := th.Mode(t.Mode); known && md.Thinks != "" && (md.Thinks != "no") != *t.On {
			e.conflict("thinking.on", "mode %s turns thinking %s; turning it %s cannot be sent with it", t.Mode, onOff(md.Thinks != "no"), onOff(*t.On))
		} else {
			e.note("thinking.on", "said by mode %s, which was sent", t.Mode)
		}
	}
	if n := len(e.out); ok && n > 1 && e.out[n-1].Path == sw.Path {
		// the switch goes first, as the publishers' examples write it
		e.out = append([]ThinkingField{e.out[n-1]}, e.out[:n-1]...)
	}
}

// on writes thinking on or off to a switch: a flag's value, or the model's mode that thinks (or not).
func (e *thinkingEncoder) on(sw catalog.ControlField, yes bool) {
	if sw.Flag != nil {
		e.flag(sw, yes)
		return
	}
	if md, ok := modeThatThinks(e.th, yes, e.t.Budget != nil); ok {
		e.set(sw, md.Name)
		return
	}
	e.warn("thinking.on", "%s takes a mode word and the catalog names no mode of the model that turns thinking %s", sw.Path, onOff(yes))
}

// underSwitch reports whether a budget or display written shares the switch's object
// (thinking.budget_tokens and thinking.type): they are settings of thinking turned on, which the switch
// then says, where the model names a mode that thinks.
func (e *thinkingEncoder) underSwitch(sw catalog.ControlField) bool {
	i := strings.LastIndex(sw.Path, ".")
	if i < 0 {
		return false
	}
	for _, role := range []string{"budget", "display"} {
		f, ok := fieldOf(e.fields, role)
		if !ok || !strings.HasPrefix(f.Path, sw.Path[:i+1]) {
			continue
		}
		for _, x := range e.out {
			if x.Path == f.Path {
				return true
			}
		}
	}
	return false
}

// levelWord is the word a depth field takes for the level: its value, else the word the request used (a
// level name, or an alias the catalog lists for this dialect and endpoint), unchanged where the catalog
// does not know it.
func (e *thinkingEncoder) levelWord() string {
	if l, ok := e.th.LevelFor(e.t.Level, e.dialect, e.endpoint); ok && l.Value != "" {
		return l.Value
	}
	return e.t.Level
}

func (e *thinkingEncoder) display() {
	t := e.t
	if t.Display == "" && t.Shown == nil {
		return
	}
	if d, ok := displayOf(e.th, t.Display); ok && !d.Sent() {
		// turned on by a header alone (FeatureHeaders sends it, from the catalog's constraints): no field to write
		return
	}
	f, ok := fieldOf(e.fields, "display")
	if !ok {
		if t.Display != "" {
			e.missing("thinking.display", "display "+t.Display)
		}
		if t.Shown != nil {
			e.missing("thinking.shown", "showing the reasoning or not")
		}
		return
	}
	if f.Flag != nil {
		if t.Display == "" {
			e.flag(f, *t.Shown)
		} else if d, ok := displayOf(e.th, t.Display); ok {
			e.flag(f, d.Shows != "nothing")
			if t.Shown != nil {
				e.note("thinking.shown", "said by display %s, which was sent", t.Display)
			}
			e.note("thinking.display", "display %s was sent as %s %v, the yes/no field that says whether reasoning is shown", t.Display, f.Path, d.Shows != "nothing")
		} else {
			e.warn("thinking.display", "%s is a yes/no field and the catalog does not say what display %s shows", f.Path, t.Display)
		}
		return
	}
	if t.Display != "" {
		e.set(f, t.Display)
		if t.Shown != nil {
			e.note("thinking.shown", "said by display %s, which was sent", t.Display)
		}
	} else if d, ok := displayShowing(e.th, *t.Shown); ok {
		e.set(f, d.Name)
		e.note("thinking.shown", "sent as display %s, the model's display that shows %s", d.Name, map[bool]string{true: "reasoning", false: "nothing"}[*t.Shown])
	} else {
		e.warn("thinking.shown", "%s takes a display word and the catalog names no display of the model that shows %s", f.Path, map[bool]string{true: "reasoning", false: "nothing"}[*t.Shown])
	}
}

// modeThatThinks is the model's mode that turns thinking on (with a budget: one with a budget range, else
// one that thinks fully; else the default mode if it thinks, else the first that does) or off.
func modeThatThinks(th *catalog.Thinking, on, budget bool) (catalog.ThinkingMode, bool) {
	if th == nil {
		return catalog.ThinkingMode{}, false
	}
	pick := func(ok func(catalog.ThinkingMode) bool) (catalog.ThinkingMode, bool) {
		for _, md := range th.Modes {
			if ok(md) {
				return md, true
			}
		}
		return catalog.ThinkingMode{}, false
	}
	if !on {
		return pick(func(md catalog.ThinkingMode) bool { return md.Thinks == "no" })
	}
	if budget {
		if md, ok := pick(func(md catalog.ThinkingMode) bool { return md.BudgetRange != nil && md.Thinks != "no" }); ok {
			return md, true
		}
		if md, ok := pick(func(md catalog.ThinkingMode) bool { return md.Thinks == "yes" }); ok {
			return md, true
		}
	}
	if md, ok := pick(func(md catalog.ThinkingMode) bool { return md.Default && md.Thinks != "" && md.Thinks != "no" }); ok {
		return md, true
	}
	return pick(func(md catalog.ThinkingMode) bool { return md.Thinks != "" && md.Thinks != "no" })
}

func displayOf(th *catalog.Thinking, name string) (catalog.ThinkingDisplay, bool) {
	if th != nil {
		for _, d := range th.Display {
			if d.Name == name {
				return d, true
			}
		}
	}
	return catalog.ThinkingDisplay{}, false
}

// displayShowing is the model's display that shows reasoning (the default one, else the first) or nothing,
// among those a request selects by value (a header-only display is asked for by name).
func displayShowing(th *catalog.Thinking, shown bool) (catalog.ThinkingDisplay, bool) {
	if th == nil {
		return catalog.ThinkingDisplay{}, false
	}
	var first *catalog.ThinkingDisplay
	for i, d := range th.Display {
		if (d.Shows != "nothing") != shown || !d.Sent() {
			continue
		}
		if d.Default {
			return d, true
		}
		if first == nil {
			first = &th.Display[i]
		}
	}
	if first == nil {
		return catalog.ThinkingDisplay{}, false
	}
	return *first, true
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// DecodeThinking takes the thinking fields of a dialect out of a parsed object, leaving what it does not
// read, and returns the settings they make; nil when there are none. The object is the one at root in the
// request (empty: the request body itself; parameters: a DashScope body's parameters), whose fields' paths are
// relative to it. A field holding a flag's value sets On, Shown, Retain or Split; one holding a value that selects
// a mode sets Mode; other fields set the word or the budget they carry. Control is the dialect's own
// control where its fields hold every field found, else the first such control in name order.
func DecodeThinking(dialectName, root string, body map[string]json.RawMessage) *neutral.Thinking {
	o := wirejson.Object(body)
	reg := catalog.Vocabulary()
	t := &neutral.Thinking{}
	found := map[string]bool{}
	seen := map[string]bool{}
	names := controlsOn(dialectName)
	for _, name := range names {
		for _, f := range controlFields(reg.Controls[name], dialectName, root) {
			if seen[f.Path] {
				continue
			}
			seen[f.Path] = true
			raw, ok := o.GetPath(f.Path)
			if !ok || string(raw) == "null" || !readThinking(t, f, raw) {
				continue
			}
			o.TakePath(f.Path)
			found[f.Path] = true
		}
	}
	if len(found) == 0 {
		return nil
	}
	// the dialect's own control first, then the others in name order
	if own := reg.OwnControls[dialectName].Control; own != "" {
		names = append([]string{own}, names...)
	}
	for _, name := range names {
		has := map[string]bool{}
		for _, f := range controlFields(reg.Controls[name], dialectName, root) {
			has[f.Path] = true
		}
		all := true
		for p := range found {
			all = all && has[p]
		}
		if all {
			t.Control, t.Origin = name, dialectName
			break
		}
	}
	return t
}

// readThinking reads one field's value into t; false when the value is not one the field takes (it then
// stays in the body).
func readThinking(t *neutral.Thinking, f catalog.ControlField, raw json.RawMessage) bool {
	for _, word := range sortedKeys(f.Selects) {
		if wirejson.Equal(raw, f.Selects[word]) {
			if t.Mode != "" {
				return false
			}
			t.Mode = word
			return true
		}
	}
	yesNo := func(dst **bool) bool {
		v, ok := flagValue(f, raw)
		if !ok || *dst != nil {
			return false
		}
		*dst = &v
		return true
	}
	switch f.Role {
	case "switch":
		if f.Flag != nil {
			return yesNo(&t.On)
		}
		return word(raw, &t.Mode)
	case "depth":
		return word(raw, &t.Level)
	case "display":
		if f.Flag != nil {
			return yesNo(&t.Shown)
		}
		return word(raw, &t.Display)
	case "budget":
		var n int
		if t.Budget != nil || json.Unmarshal(raw, &n) != nil {
			return false
		}
		t.Budget = &n
		return true
	case "retention":
		return yesNo(&t.Retain)
	case "split":
		return yesNo(&t.Split)
	}
	return false
}

// flagValue reads a yes/no field: the flag's on or off value, or a boolean for a field without a flag.
func flagValue(f catalog.ControlField, raw json.RawMessage) (bool, bool) {
	if f.Flag == nil {
		var b bool
		return b, json.Unmarshal(raw, &b) == nil
	}
	if wirejson.Equal(raw, f.Flag.On) {
		return true, true
	}
	if f.Flag.Off != nil && wirejson.Equal(raw, f.Flag.Off) {
		return false, true
	}
	return false, false
}

func word(raw json.RawMessage, dst *string) bool {
	var s string
	if *dst != "" || json.Unmarshal(raw, &s) != nil || s == "" {
		return false
	}
	*dst = s
	return true
}

// controlsOn lists the registry thinking controls with fields on a dialect, in name order.
func controlsOn(dialectName string) []string {
	var out []string
	for name, c := range catalog.Vocabulary().Controls {
		for _, f := range c.Fields {
			if f.Dialect == dialectName {
				out = append(out, name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// controlFields are a control's fields on a dialect under root, their paths relative to it.
func controlFields(c catalog.Control, dialectName, root string) []catalog.ControlField {
	var out []catalog.ControlField
	for _, f := range c.Fields {
		if f.Dialect != dialectName {
			continue
		}
		if root != "" {
			p, ok := strings.CutPrefix(f.Path, root+".")
			if !ok {
				continue
			}
			f.Path = p
		}
		out = append(out, f)
	}
	return out
}

func fieldOf(fs []catalog.ControlField, role string) (catalog.ControlField, bool) {
	for _, f := range fs {
		if f.Role == role {
			return f, true
		}
	}
	return catalog.ControlField{}, false
}

// selecting finds the field whose values select a mode, and the value.
func selecting(fs []catalog.ControlField, mode string) (catalog.ControlField, json.RawMessage, bool) {
	if mode == "" {
		return catalog.ControlField{}, nil, false
	}
	for _, f := range fs {
		if v, ok := f.Selects[mode]; ok {
			return f, v, true
		}
	}
	return catalog.ControlField{}, nil, false
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
