package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckChat reports what the catalog says of the model (opt.Model, viewed for the dialect the request is
// encoded for: the codec's name, or opt.Dialect) against a chat request: settings, tools and input the
// model does not take, limits the request breaks, conditions whose side is not known, and what only some
// accounts may use. It reads the request as it is and changes nothing; every path is the request's own.
// Facts the catalog does not state make no issue. Codecs call it from CheckRequest when d is checking.
func CheckChat(dialectName string, r *neutral.Request, opt EncodeOptions, d *Diagnosis) {
	m := opt.Model
	if m == nil || r == nil {
		return
	}
	c := &checker{r: r, m: m, opt: opt, wire: opt.For(dialectName), d: d}
	c.applying, c.undecided = m.ConstraintsFor(Attrs(r, m, opt.As(c.wire)))
	c.unstated = Unstated(c.applying, c.undecided)
	Disputes(m, r.Model, r.ServiceMode, opt, d)
	Access(m, Attrs(r, m, opt.As(c.wire)), d)
	c.serviceMode()
	c.inferenceGeo()
	if r.Thinking != nil {
		checkThinking(r.Thinking, "thinking", m, opt, c.unstated, d)
	}
	c.tools()
	c.media()
	c.output()
	c.cache()
	c.constraints()
	c.conversation()
}

type checker struct {
	r *neutral.Request
	m *catalog.Model
	// wire is the dialect the request is encoded for: its Extra holds the dialect's own fields, whatever
	// dialect the model view's facts are for
	wire string
	opt  EncodeOptions
	d    *Diagnosis
	// the constraints that apply, those whose conditions are met at an open boundary, and the targets an
	// applying or open constraint says the sources leave unstated
	applying, undecided []catalog.Constraint
	unstated            map[string]bool
}

// unsup reports a fact of the model's against the value at path, with the actions given (none: no
// action is known); a fact the sources leave unstated or dispute is Undecided (Settle).
func (c *checker) unsup(code, path, fact string, actions []Action, format string, a ...any) {
	c.d.Add(Settle(c.m, c.unstated, Issue{Code: code, Kind: Unsupported, Scope: ScopeModel, Path: path, Message: fmt.Sprintf(format, a...),
		Source: c.source(fact, nil), Actions: actions}))
}

// Unstated lists the targets of the constraints of effect unstated among those that apply or whose
// conditions are met at an open boundary: the sources say neither that the target holds nor that it does
// not.
func Unstated(applying, undecided []catalog.Constraint) map[string]bool {
	var out map[string]bool
	for _, l := range [][]catalog.Constraint{applying, undecided} {
		for _, c := range l {
			if c.Effect == "unstated" {
				if out == nil {
					out = map[string]bool{}
				}
				out[c.Target] = true
			}
		}
	}
	return out
}

// Settle makes an issue resting on a catalog fact Undecided, with no action, where the fact is one the
// sources leave unstated (a constraint of effect unstated) or one an undecided conflict disputes: the
// catalog then does not know it, and unknown is not unsupported.
func Settle(m *catalog.Model, unstated map[string]bool, is Issue) Issue {
	f := is.Source.Fact
	if f == "" {
		return is
	}
	why := ""
	if unstated[f] {
		why = "the sources do not say whether " + f + " holds"
	} else if c, ok := Disputed(m, f); ok {
		why = "the sources dispute " + c.About
		if c.Detail != "" {
			why += " (" + c.Detail + ")"
		}
	}
	if why == "" {
		return is
	}
	is.Kind, is.Actions, is.Status = Undecided, nil, StatusUnknown
	is.Message = is.Message + "; but " + why
	return is
}

// Disputed returns the undecided conflict of a model (or its provider) about a fact: about the fact
// itself or about a fact holding it (modes holds modes.priority).
func Disputed(m *catalog.Model, fact string) (catalog.Conflict, bool) {
	for _, l := range conflictsOf(m) {
		for _, c := range l {
			if c.Undecided && (c.About == fact || strings.HasPrefix(fact, c.About+".")) {
				return c, true
			}
		}
	}
	return catalog.Conflict{}, false
}

func conflictsOf(m *catalog.Model) [][]catalog.Conflict {
	out := [][]catalog.Conflict{m.Conflicts}
	if m.Provider != nil {
		out = append(out, m.Provider.Conflicts)
	}
	return out
}

// Access reports the conditions an account must meet to use the model (top-ups, balances, plans,
// approval: catalog access_conditions) as Restricted issues of the account's scope: whether the account
// meets them the catalog cannot tell (StatusUnknown). A condition limited to some accounts (When) is
// reported where that holds, and as Undecided where it is met at a boundary the sources leave open.
func Access(m *catalog.Model, a catalog.Attrs, d *Diagnosis) {
	for _, ac := range m.AccessConditions {
		hold, open := m.Decide(ac.When, a)
		if !hold && !open {
			continue
		}
		var src []catalog.Source
		if ac.Source != nil {
			src = []catalog.Source{*ac.Source}
		}
		is := Issue{Code: "access_condition", Kind: Restricted, Scope: ScopeAccount, Path: "model", Status: StatusUnknown,
			Message: "the account must meet " + accessText(ac), Source: FactSource(m, "access_conditions", src)}
		if open {
			is.Kind = Undecided
			is.Message += "; whether the condition applies is not known: it is met at a boundary the sources leave open"
		}
		d.Add(is)
	}
}

// accessText says an access condition in words.
func accessText(ac catalog.AccessCondition) string {
	if len(ac.AnyOf) > 0 {
		var alts []string
		for _, x := range ac.AnyOf {
			alts = append(alts, accessText(x))
		}
		return "one of: " + strings.Join(alts, "; ")
	}
	s := strings.ReplaceAll(ac.Kind, "_", " ")
	if ac.Amount != "" {
		s += " " + ac.Amount
		if ac.Currency != "" {
			s += " " + ac.Currency
		}
	}
	if ac.At != "" {
		s += " " + ac.At
	}
	if ac.Boundary == "unstated" {
		s += " (the sources disagree on whether exactly that amount qualifies)"
	}
	if ac.Note != "" {
		s += " (" + ac.Note + ")"
	}
	return s
}

// Disputes reports, as Undecided issues, what the request relies on that the catalog keeps only because
// the schema needs a value and its sources dispute: the id named (an offer's id the pages disagree is
// served, everywhere or in the region given), the service mode, the dialect, the region and the site.
func Disputes(m *catalog.Model, id, mode string, opt EncodeOptions, d *Diagnosis) {
	add := func(path, fact, msg string) {
		d.Add(Issue{Code: "fact_disputed", Kind: Undecided, Scope: ScopeModel, Path: path, Message: msg, Source: FactSource(m, fact, nil)})
	}
	if o := m.Offer; o != nil {
		for _, x := range o.IDs {
			if x.ID != id {
				continue
			}
			if x.Undecided {
				add("model", "ids", "the sources disagree on whether "+id+" is served at all")
			} else if opt.Region != "" && contains(x.UndecidedRegions, opt.Region) {
				add("model", "ids", "the sources disagree on whether requests in "+opt.Region+" can name "+id)
			}
		}
	}
	for _, l := range conflictsOf(m) {
		for _, c := range l {
			if !c.Undecided {
				continue
			}
			why := ""
			if c.Detail != "" {
				why = ": " + c.Detail
			}
			switch {
			case c.About == "ids" && m.Offer != nil:
				add("model", c.About, "the sources dispute the ids of "+m.ID+why)
			case c.About == "dialects":
				add("model", c.About, "the sources dispute the dialects "+m.ID+" is served in"+why)
			case c.About == "regions" && opt.Region != "":
				add("model", c.About, "the sources dispute the regions "+m.ID+" is served in"+why)
			case c.About == "sites" && opt.Site != "":
				add("model", c.About, "the sources dispute the sites "+m.ID+" is served on"+why)
			case mode != "" && (c.About == "modes" || c.About == "modes."+mode):
				add("service_mode", c.About, "the sources dispute whether "+m.ID+" offers mode "+mode+why)
			}
		}
	}
}

// source names the fact behind an issue: the model, the capability path, and the catalog source of the
// constraint stating it (else the model's).
func (c *checker) source(fact string, srcs []catalog.Source) Source {
	return FactSource(c.m, fact, srcs)
}

// FactSource names a catalog fact of a model: its capability path, and the key of the source that states
// it (the constraint's, else the model's).
func FactSource(m *catalog.Model, fact string, srcs []catalog.Source) Source {
	s := Source{Model: m.ID, Fact: fact}
	switch {
	case len(srcs) > 0:
		s.Ref = srcs[0].Ref
	case m.Source != nil:
		s.Ref = m.Source.Ref
	case len(m.Sources) > 0:
		s.Ref = m.Sources[0].Ref
	}
	return s
}

func (c *checker) serviceMode() {
	if c.r.ServiceMode != "" && c.m.Modes != nil && !c.m.HasMode(c.r.ServiceMode) {
		c.unsup("mode_unsupported", "service_mode", "modes."+c.r.ServiceMode, []Action{Remove(ImpactRemovesSetting, "service_mode")},
			"%s does not offer mode %s on %s", c.m.ID, c.r.ServiceMode, c.m.Dialect)
	}
}

// inferenceGeo: on a platform the model id chooses where inference runs, and a value the catalog does not
// list for the model is not one it runs in.
func (c *checker) inferenceGeo() {
	switch geo := c.r.InferenceGeo; {
	case geo == "":
	case c.m.Offer != nil:
		c.unsup("inference_geo_by_model_id", "inference_geo", "inference_geos", []Action{Remove(ImpactRemovesSetting, "inference_geo")},
			"on %s the model id chooses where inference runs (an inference profile)", c.m.Dialect)
	case c.m.InferenceGeos != nil && !contains(c.m.InferenceGeos.Values, geo):
		c.unsup("inference_geo_unsupported", "inference_geo", "inference_geos", []Action{Remove(ImpactRemovesSetting, "inference_geo")},
			"%s does not run in inference geo %s (it takes %s)", c.m.ID, geo, strings.Join(c.m.InferenceGeos.Values, ", "))
	}
}

// CheckThinking reports the thinking settings at path (thinking, or request.thinking) the model's facts
// on the dialect and endpoint the request goes to say it does not take: a level or mode the catalog says
// it does not take (unsupported, or unlisted where unlisted words are rejected); a mode that does not
// think, or thinking turned off, where the model cannot turn thinking off; a level a mode does not work
// with; a budget outside the range; a display the model does not list. A level the model treats as
// another is a note.
func CheckThinking(t *neutral.Thinking, path string, m *catalog.Model, opt EncodeOptions, d *Diagnosis) {
	if m == nil {
		return
	}
	applying, undecided := m.ConstraintsFor(optionAttrs(opt))
	checkThinking(t, path, m, opt, Unstated(applying, undecided), d)
}

func checkThinking(t *neutral.Thinking, path string, m *catalog.Model, opt EncodeOptions, unstated map[string]bool, d *Diagnosis) {
	th := m.Thinking
	if th == nil || t == nil {
		return
	}
	dialect := opt.For(m.Dialect)
	where := func(of, word string) string {
		for _, u := range th.Unsupported {
			if u.Of == of && u.Word == word && u.Response == "error" {
				return " (the API answers it with an error)"
			}
		}
		return ""
	}
	issue := func(code, field, fact string, format string, a ...any) {
		d.Add(Settle(m, unstated, Issue{Code: code, Kind: Unsupported, Scope: ScopeModel, Path: path + "." + field, Message: fmt.Sprintf(format, a...),
			Source: FactSource(m, fact, nil), Actions: []Action{Remove(ImpactChangesGenerationControl, path+"."+field)}}))
	}
	cannotTurnOff := th.CanTurnOff != nil && !*th.CanTurnOff
	if t.Level != "" {
		if takes, known := th.Accepts("level", t.Level, dialect, opt.Endpoint); known && !takes {
			issue("thinking_level_unsupported", "level", "thinking.levels."+t.Level, "%s does not take thinking level %s on %s%s", m.ID, t.Level, dialect, where("level", t.Level))
		} else if l, ok := th.LevelFor(t.Level, dialect, opt.Endpoint); ok && l.TreatedAs != "" {
			d.Note("thinking_level_treated_as", path+".level", "%s thinks at level %s when sent %s", m.ID, l.TreatedAs, t.Level)
		}
	}
	if t.Mode != "" {
		if takes, known := th.Accepts("mode", t.Mode, dialect, opt.Endpoint); known && !takes {
			issue("thinking_mode_unsupported", "mode", "thinking.modes."+t.Mode, "%s does not take thinking mode %s on %s%s", m.ID, t.Mode, dialect, where("mode", t.Mode))
		} else if md, ok := th.Mode(t.Mode); ok {
			if md.Thinks == "no" && cannotTurnOff {
				issue("thinking_off_unsupported", "mode", "thinking.can_turn_off", "%s cannot turn thinking off (mode %s)", m.ID, t.Mode)
			} else if l, ok := th.LevelFor(t.Level, dialect, opt.Endpoint); ok && len(md.Levels) > 0 && !contains(md.Levels, l.Name) {
				issue("thinking_level_not_in_mode", "level", "thinking.modes."+t.Mode, "thinking mode %s does not take level %s", t.Mode, t.Level)
			}
		}
	}
	if t.On != nil && !*t.On && cannotTurnOff {
		issue("thinking_off_unsupported", "on", "thinking.can_turn_off", "%s cannot turn thinking off", m.ID)
	}
	if t.Budget != nil {
		md, ok := th.Mode(t.Mode)
		if t.Mode == "" {
			md, ok = budgetMode(th)
		}
		if ok && md.BudgetRange != nil {
			r, b := md.BudgetRange, *t.Budget
			var bound *int
			switch {
			case r.Min != nil && b < *r.Min:
				bound = r.Min
			case r.Max != nil && b > *r.Max:
				bound = r.Max
			}
			if bound != nil {
				p := path + ".budget"
				d.Add(Issue{Code: "thinking_budget_out_of_range", Kind: OverLimit, Scope: ScopeModel, Path: p,
					Message: fmt.Sprintf("budget %d is outside the range %s takes", b, m.ID), Source: FactSource(m, "thinking.modes."+md.Name+".budget_range", nil),
					Actions: []Action{Remove(ImpactChangesGenerationControl, p), Set("clamp", ImpactChangesGenerationControl, p, *bound)}})
			}
		}
	}
	if t.Display != "" && th.Display != nil {
		if _, ok := displayOf(th, t.Display); !ok {
			issue("thinking_display_unsupported", "display", "thinking.display."+t.Display, "%s has no thinking display %s", m.ID, t.Display)
		}
	}
}

func budgetMode(th *catalog.Thinking) (catalog.ThinkingMode, bool) {
	for _, md := range th.Modes {
		if md.BudgetRange != nil {
			return md, true
		}
	}
	return catalog.ThinkingMode{}, false
}

func (c *checker) tools() {
	t := c.m.Tools
	if t == nil {
		return
	}
	for i, tl := range c.r.Tools {
		path := "tools[" + strconv.Itoa(i) + "]"
		rm := []Action{Remove(ImpactRemovesTool, path)}
		switch {
		case tl.Builtin != "":
			if _, ok := t.BuiltinFor(tl.Builtin, tl.Client); !ok && (t.Server != nil || t.Client != nil) {
				side := "server"
				if tl.Client {
					side = "client"
				}
				c.unsup("tool_unsupported", path, "tools."+side+"."+tl.Builtin, rm, "%s has no built-in tool %s on %s", c.m.ID, tl.Builtin, c.m.Dialect)
			}
		case tl.Raw != nil:
		case tl.Freeform:
			if t.Freeform != nil && !*t.Freeform {
				c.unsup("tool_unsupported", path, "tools.freeform", rm, "%s takes no freeform tools", c.m.ID)
			}
		default:
			if t.Function != nil && !*t.Function {
				c.unsup("tool_unsupported", path, "tools.function", rm, "%s takes no function tools", c.m.ID)
			}
		}
	}
	if ch := c.r.ToolChoice; ch != nil {
		rm := []Action{Remove(ImpactChangesGenerationControl, "tool_choice")}
		if ch.Mode == neutral.ToolNamed && t.ForcedChoice != nil && !*t.ForcedChoice {
			c.unsup("tool_choice_unsupported", "tool_choice", "tools.forced_choice", rm, "%s cannot be forced to call one tool", c.m.ID)
		} else if ch.Mode != neutral.ToolAuto && t.Choice != nil && !*t.Choice {
			c.unsup("tool_choice_unsupported", "tool_choice", "tools.choice", rm, "%s takes no tool choice", c.m.ID)
		}
	}
	if p := c.r.ParallelToolCalls; p != nil && *p && t.Parallel != nil && !*t.Parallel {
		c.unsup("parallel_tool_calls_unsupported", "parallel_tool_calls", "tools.parallel", []Action{Remove(ImpactRemovesSetting, "parallel_tool_calls")},
			"%s makes no parallel tool calls", c.m.ID)
	}
}

// Modality is the catalog modality of a media part.
func Modality(p neutral.Part) string {
	switch p.Type {
	case neutral.PartImage:
		return "image"
	case neutral.PartAudio:
		return "audio"
	case neutral.PartVideo:
		return "video"
	case neutral.PartDocument:
		if p.Media != nil && (p.Media.MIMEType == "application/pdf" || p.Media.MIMEType == "") {
			return "pdf"
		}
	}
	return ""
}

func (c *checker) media() {
	for i := range c.r.Messages {
		c.mediaParts(i, -1, c.r.Messages[i].Parts)
	}
}

// mediaParts checks the parts of message i (in the content of its part j's tool result, j ≥ 0).
func (c *checker) mediaParts(i, j int, ps []neutral.Part) {
	for k, p := range ps {
		if p.ToolResult != nil {
			c.mediaParts(i, k, p.ToolResult.Content)
		}
		if mo := Modality(p); mo != "" {
			if reads, known := c.m.Reads(mo); known && !reads {
				path := partPath(i, j, k)
				c.unsup("input_unsupported", path, "modalities.input."+mo, []Action{Remove(ImpactRemovesInput, path)}, "%s does not read %s input", c.m.ID, mo)
			}
		}
	}
}

// partPath is the path of part k of message i, or of the content of its part j's tool result (j ≥ 0).
func partPath(i, j, k int) string {
	if j < 0 {
		return fmt.Sprintf("messages[%d].parts[%d]", i, k)
	}
	return fmt.Sprintf("messages[%d].parts[%d].tool_result.content[%d]", i, j, k)
}

func (c *checker) output() {
	o := c.r.Output
	if o == nil || c.m.StructuredOutput == nil || c.m.StructuredOutput.Formats == nil {
		return
	}
	want := map[string]string{"json": "json_object", "json_schema": "json_schema"}[o.Type]
	if want != "" && !contains(c.m.StructuredOutput.Formats, want) {
		c.unsup("output_format_unsupported", "output", "structured_output.formats."+want, []Action{Remove(ImpactChangesGenerationControl, "output")},
			"%s does not take output format %s", c.m.ID, o.Type)
	}
}

func (c *checker) cache() {
	cm := c.m.Cache
	if cm == nil || cm.Modes == nil || contains(cm.Modes, "breakpoints") {
		return
	}
	report := func(path string) {
		c.unsup("cache_breakpoints_unsupported", path, "cache.modes.breakpoints", []Action{Remove(ImpactRemovesMetadata, path)},
			"%s takes no cache breakpoints on %s", c.m.ID, c.m.Dialect)
	}
	var parts func(path string, ps []neutral.Part)
	parts = func(path string, ps []neutral.Part) {
		for j := range ps {
			if ps[j].Cache != nil {
				report(fmt.Sprintf("%s[%d].cache", path, j))
			}
			if tr := ps[j].ToolResult; tr != nil && hasCache(tr.Content) {
				parts(fmt.Sprintf("%s[%d].tool_result.content", path, j), tr.Content)
			}
		}
	}
	if hasCache(c.r.System) {
		parts("system", c.r.System)
	}
	for i := range c.r.Messages {
		if hasCache(c.r.Messages[i].Parts) {
			parts(fmt.Sprintf("messages[%d].parts", i), c.r.Messages[i].Parts)
		}
	}
	for i := range c.r.Tools {
		if c.r.Tools[i].Cache != nil {
			report(fmt.Sprintf("tools[%d].cache", i))
		}
	}
}

func hasCache(ps []neutral.Part) bool {
	for _, p := range ps {
		if p.Cache != nil || p.ToolResult != nil && hasCache(p.ToolResult.Content) {
			return true
		}
	}
	return false
}

// Attrs are the request's attributes for catalog conditions and prices: the effective thinking mode and
// level (the request's, else the model's default), service mode, dialect, built-in tool types and the
// parameter values the request sends in its Extra fields of the dialect it is encoded for (opt.For of the
// view's dialect: pass opt.As(codec) when the view is another dialect's; ImageAttrs says how). The dialect
// attribute is the view's: conditions are facts about the target.
func Attrs(r *neutral.Request, m *catalog.Model, opt EncodeOptions) catalog.Attrs {
	a := catalog.Attrs{Strings: map[string]string{}, Sets: map[string][]string{}, Numbers: map[string]*big.Rat{}}
	if opt.APIVersion != "" {
		a.Strings["api_version"] = opt.APIVersion
	}
	if opt.Region != "" {
		a.Strings["region"] = opt.Region
	}
	if opt.Site != "" {
		a.Strings["site"] = opt.Site
	}
	if opt.Endpoint != "" {
		a.Strings["endpoint"] = opt.Endpoint
	}
	a.Sets["account"] = opt.Account
	var req []string
	for _, t := range r.Tools {
		switch {
		case t.Builtin != "" && !t.Client:
			if bt, ok := m.Tools.BuiltinFor(t.Builtin, false); !ok || clientSide(m.Tools, bt) {
				break
			}
			req = appendOnce(req, "server_tools")
		case t.Builtin == "":
			req = appendOnce(req, "function_tools")
		}
	}
	for _, msg := range r.Messages {
		for _, p := range msg.Parts {
			if p.Type == neutral.PartDocument {
				req = appendOnce(req, "file_attachments")
			}
		}
	}
	if r.Stream {
		req = appendOnce(req, "stream")
	}
	a.Sets["request"] = req
	if r.OutputModalities != nil {
		a.Sets["output_modalities"] = r.OutputModalities
	}
	if r.InferenceGeo != "" {
		a.Strings["inference_geo"] = r.InferenceGeo
	}
	if m.Offer != nil {
		// on a platform, the id the request names chooses where inference runs (an inference profile)
		for _, x := range m.Offer.IDs {
			if x.ID == r.Model && x.InferenceGeo != "" {
				a.Strings["inference_geo"] = x.InferenceGeo
			}
		}
	}
	if m.Dialect != "" {
		a.Strings["dialect"] = m.Dialect
	}
	if r.ServiceMode != "" {
		a.Strings["mode"] = r.ServiceMode
	}
	if th := m.Thinking; th != nil {
		level, mode := "", ""
		if r.Thinking != nil {
			level, mode = r.Thinking.Level, r.Thinking.Mode
		}
		for _, l := range th.Levels {
			if level == "" && l.Default {
				level = l.Name
			}
		}
		for _, md := range th.Modes {
			if mode == "" && md.Default {
				mode = md.Name
			}
		}
		if level != "" {
			a.Strings["thinking_level"] = level
		}
		if mode != "" {
			a.Strings["thinking_mode"] = mode
		}
	}
	a = sentParameters(a, m, opt.For(m.Dialect), nil, r.Extra)
	var types []string
	for _, t := range r.Tools {
		if t.Builtin == "" || m.Tools == nil {
			continue
		}
		if bt, ok := m.Tools.BuiltinFor(t.Builtin, t.Client); ok && len(bt.Types) > 0 {
			types = append(types, bt.Types[len(bt.Types)-1])
		}
	}
	a.Sets["tool_types"] = types
	return a
}

// request fields the constraints name, and how to read them on the neutral request
type field struct {
	set   func(r *neutral.Request) bool
	value func(r *neutral.Request) any
}

var fields = map[string]field{
	"temperature":         {func(r *neutral.Request) bool { return r.Temperature != nil }, func(r *neutral.Request) any { return *r.Temperature }},
	"top_p":               {func(r *neutral.Request) bool { return r.TopP != nil }, func(r *neutral.Request) any { return *r.TopP }},
	"top_k":               {func(r *neutral.Request) bool { return r.TopK != nil }, func(r *neutral.Request) any { return float64(*r.TopK) }},
	"seed":                {func(r *neutral.Request) bool { return r.Seed != nil }, func(r *neutral.Request) any { return float64(*r.Seed) }},
	"stop":                {func(r *neutral.Request) bool { return len(r.Stop) > 0 }, func(r *neutral.Request) any { return r.Stop }},
	"store":               {func(r *neutral.Request) bool { return r.Store != nil }, func(r *neutral.Request) any { return *r.Store }},
	"parallel_tool_calls": {func(r *neutral.Request) bool { return r.ParallelToolCalls != nil }, func(r *neutral.Request) any { return *r.ParallelToolCalls }},
	"thinking_budget":     {func(r *neutral.Request) bool { return r.Thinking != nil && r.Thinking.Budget != nil }, func(r *neutral.Request) any { return float64(*r.Thinking.Budget) }},
	"thinking_level":      {func(r *neutral.Request) bool { return r.Thinking != nil && r.Thinking.Level != "" }, func(r *neutral.Request) any { return r.Thinking.Level }},
}

// fieldPath is the neutral path of a request field the constraints name.
func fieldPath(name string) string {
	switch name {
	case "thinking_budget":
		return "thinking.budget"
	case "thinking_level":
		return "thinking.level"
	}
	return name
}

// fieldImpact is what removing a request field does.
func fieldImpact(name string) Impact {
	if strings.HasPrefix(name, "thinking") {
		return ImpactChangesGenerationControl
	}
	return ImpactRemovesSetting
}

// ConstraintScope is whose rule a constraint states: the account's where a condition names the account,
// the endpoint's where one names where the request goes (endpoint, site, region, API version), else the
// model's.
func ConstraintScope(c catalog.Constraint) Scope {
	s := ScopeModel
	for _, w := range c.When {
		switch w.Attr {
		case "account":
			return ScopeAccount
		case "endpoint", "site", "region", "api_version":
			s = ScopeEndpoint
		}
	}
	return s
}

// constraint reports a constraint against the value at path.
func (c *checker) constraint(k Kind, code, path string, con catalog.Constraint, actions []Action, format string, a ...any) {
	c.d.Add(Issue{Code: code, Kind: k, Scope: ConstraintScope(con), Path: path, Message: fmt.Sprintf(format, a...) + note(con),
		Source: c.source(con.Target, con.Sources), Actions: actions})
}

func (c *checker) constraints() {
	for _, name := range SortedKeys(c.m.RequestFields) {
		if fl, ok := fields[name]; ok && !c.m.RequestFields[name] && fl.set(c.r) {
			p := fieldPath(name)
			c.unsup("field_unsupported", p, "request_fields."+name, []Action{Remove(fieldImpact(name), p)}, "%s does not take %s", c.m.ID, name)
		}
	}
	for _, con := range c.applying {
		c.apply(con)
	}
	for _, con := range c.undecided {
		if con.Effect == "unstated" {
			c.apply(con) // unstated either way
			continue
		}
		if con.Effect == "needs_header" || !c.uses(con.Target) {
			continue
		}
		c.d.Add(Issue{Code: "condition_undecided", Kind: Undecided, Scope: ConstraintScope(con), Path: targetPath(con.Target),
			Message: fmt.Sprintf("whether %s is %s here is not known: a condition is met at a boundary the sources leave open%s", con.Target,
				strings.ReplaceAll(con.Effect, "_", " "), note(con)), Source: c.source(con.Target, con.Sources)})
	}
}

// apply reports what an applying constraint says against the request.
func (c *checker) apply(con catalog.Constraint) {
	switch {
	case con.Effect == "needs_header":
		return // translation: FeatureHeaders
	case con.Effect == "unstated":
		if c.uses(con.Target) {
			msg := "the sources do not say whether " + con.Target + " holds here"
			if con.Value != nil {
				msg = "the sources do not say whether " + con.Target + " takes " + string(con.Value) + " here"
			}
			c.d.Add(Issue{Code: "fact_unstated", Kind: Undecided, Scope: ConstraintScope(con), Path: targetPath(con.Target),
				Message: msg + note(con), Source: c.source(con.Target, con.Sources)})
		}
		return
	case con.Effect == "not_resident":
		if c.uses(con.Target) {
			c.d.Note("not_resident", targetPath(con.Target), "its data is outside the region's data-residency guarantee%s", note(con))
		}
		return
	case con.Effect == "restricted":
		if c.uses(con.Target) {
			// a condition on the account's settings that holds says the account does not satisfy the
			// restriction; without one the catalog cannot tell
			st := StatusUnknown
			for _, w := range con.When {
				if w.Attr == "account" {
					st = StatusUnsatisfied
				}
			}
			c.d.Add(Issue{Code: "restricted", Kind: Restricted, Scope: ScopeAccount, Path: targetPath(con.Target), Status: st,
				Message: "only organizations the publisher admits may use this" + note(con), Source: c.source(con.Target, con.Sources)})
		}
		return
	case con.Target == "model":
		if con.Effect == "unavailable" {
			c.constraint(Unsupported, "model_unavailable", "model", con, nil, "%s is not available here", c.m.ID)
		}
		return
	case strings.HasPrefix(con.Target, "tools.") && con.Effect == "unavailable":
		if parts := strings.Split(con.Target, "."); len(parts) == 3 {
			for i, t := range c.r.Tools {
				if t.Builtin == parts[2] && t.Client == (parts[1] == "client") {
					p := "tools[" + strconv.Itoa(i) + "]"
					c.constraint(Unsupported, "tool_unavailable", p, con, []Action{Remove(ImpactRemovesTool, p)}, "%s is not available here", t.Builtin)
				}
			}
		}
		return
	case strings.HasPrefix(con.Target, "modes."):
		if con.Effect == "unavailable" && c.r.ServiceMode == strings.TrimPrefix(con.Target, "modes.") {
			c.constraint(Unsupported, "mode_unavailable", "service_mode", con, []Action{Remove(ImpactRemovesSetting, "service_mode")}, "mode %s is not available here", c.r.ServiceMode)
		}
		return
	}
	name, ok := strings.CutPrefix(con.Target, "request_fields.")
	if !ok {
		return // a capability constraint: checked where it applies
	}
	fl, ok := fields[name]
	if !ok || !fl.set(c.r) {
		return
	}
	p := fieldPath(name)
	rm := Remove(fieldImpact(name), p)
	v := fl.value(c.r)
	switch con.Effect {
	case "unavailable":
		c.constraint(Unsupported, "field_unavailable", p, con, []Action{rm}, "%s is not available here", name)
	case "default_only":
		if con.Default == nil || !sameNumber(v, num(*con.Default)) {
			acts := []Action{rm}
			if con.Default != nil {
				acts = append(acts, Set("set_default", fieldImpact(name), p, json.RawMessage(*con.Default)))
			}
			c.constraint(Unsupported, "field_default_only", p, con, acts, "only the default %s is accepted here", name)
		}
	case "ignored":
		var w any
		if con.Value == nil || json.Unmarshal(con.Value, &w) == nil && fmt.Sprint(w) == fmt.Sprint(v) {
			c.constraint(Unsupported, "field_ignored", p, con, []Action{rm}, "%s has no effect here", name)
		}
	case "clamped":
		if x, ok := v.(float64); ok && (con.Min != nil && x < num(*con.Min) || con.Max != nil && x > num(*con.Max)) {
			c.d.Note("field_clamped", p, "%s is outside the range used here and will be clamped%s", name, note(con))
		}
	case "range":
		if x, ok := v.(float64); ok {
			var bound *json.Number
			switch {
			case con.Min != nil && x < num(*con.Min):
				bound = con.Min
			case con.Max != nil && x > num(*con.Max):
				bound = con.Max
			}
			if bound != nil {
				acts := []Action{rm}
				if !con.MaxExclusive || bound != con.Max {
					acts = append(acts, Set("clamp", fieldImpact(name), p, json.RawMessage(*bound)))
				}
				c.constraint(OverLimit, "field_out_of_range", p, con, acts, "%s is outside the range accepted here", name)
			}
		}
	case "not_with":
		with := strings.TrimPrefix(con.With, "request_fields.")
		if other, ok := fields[with]; ok && other.set(c.r) {
			c.constraint(Invalid, "field_conflict", p, con, []Action{rm, Remove(fieldImpact(with), fieldPath(with))}, "%s cannot be sent with %s", name, with)
		}
	case "not_value":
		var w any
		if json.Unmarshal(con.Value, &w) == nil && fmt.Sprint(w) == fmt.Sprint(v) {
			c.constraint(Unsupported, "field_value_unsupported", p, con, []Action{rm}, "%s cannot be %s here", name, string(con.Value))
		}
	}
}

// targetPath is the request path a constraint target names (its first, for a tool).
func targetPath(target string) string {
	head, rest, _ := strings.Cut(target, ".")
	switch head {
	case "request_fields":
		if _, ok := fields[rest]; ok {
			return fieldPath(rest)
		}
		return target
	case "modes":
		return "service_mode"
	case "thinking":
		k, _, _ := strings.Cut(rest, ".")
		return "thinking." + map[string]string{"levels": "level", "modes": "mode", "display": "display"}[k]
	}
	return target
}

// uses reports whether the request uses a constraint target: the model, a mode, a region, a request
// field, a built-in tool, a thinking setting, an input modality.
func (c *checker) uses(target string) bool { return usesTarget(c.r, c.m, c.opt, c.wire, target) }

func usesTarget(r *neutral.Request, m *catalog.Model, opt EncodeOptions, wireName, target string) bool {
	parts := strings.Split(target, ".")
	if contains(r.Features, target) {
		return true
	}
	if target == "tools.input_examples" {
		for _, t := range r.Tools {
			for _, x := range t.Extra {
				if _, ok := x["input_examples"]; ok {
					return true
				}
			}
		}
		return false
	}
	switch parts[0] {
	case "model":
		return true
	case "modes":
		return len(parts) == 2 && r.ServiceMode == parts[1]
	case "regions":
		return len(parts) == 2 && opt.Region == parts[1]
	case "request_fields":
		if fl, ok := fields[strings.TrimPrefix(target, "request_fields.")]; ok {
			return fl.set(r)
		}
		_, ok := r.Extra.Of(wireName)[parts[len(parts)-1]]
		return len(parts) == 2 && ok
	case "tools":
		if len(parts) != 3 || m.Tools == nil {
			return false
		}
		for _, t := range r.Tools {
			if t.Builtin == parts[2] {
				if bt, ok := m.Tools.BuiltinFor(t.Builtin, t.Client); ok && bt.Name == parts[2] && (parts[1] == "client") == clientSide(m.Tools, bt) {
					return true
				}
			}
		}
	case "thinking":
		if r.Thinking == nil || len(parts) != 3 {
			return false
		}
		switch parts[1] {
		case "display":
			return r.Thinking.Display == parts[2]
		case "modes":
			return r.Thinking.Mode == parts[2]
		case "levels":
			return r.Thinking.Level == parts[2]
		}
	case "cache":
		if target == "cache.modes.breakpoints" {
			if hasCache(r.System) {
				return true
			}
			for _, m := range r.Messages {
				if hasCache(m.Parts) {
					return true
				}
			}
			for _, t := range r.Tools {
				if t.Cache != nil {
					return true
				}
			}
		}
	case "structured_output":
		if len(parts) == 3 && parts[1] == "formats" && r.Output != nil {
			return map[string]string{"json": "json_object", "json_schema": "json_schema"}[r.Output.Type] == parts[2]
		}
	case "modalities":
		if len(parts) == 3 && parts[1] == "input" {
			for _, m := range r.Messages {
				for _, p := range m.Parts {
					if Modality(p) == parts[2] {
						return true
					}
				}
			}
		}
	}
	return false
}

// hasValue reports whether a request field the dialect keeps in Extra (output_config.task_budget,
// context_management.edits) holds a value, anywhere inside it.
func hasValue(r *neutral.Request, wireName, target string, want json.RawMessage) bool {
	parts := strings.Split(strings.TrimPrefix(target, "request_fields."), ".")
	raw, ok := r.Extra.Of(wireName)[parts[0]]
	if !ok {
		return false
	}
	var w any
	if json.Unmarshal(want, &w) != nil {
		return false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	for _, p := range parts[1:] {
		o, ok := v.(map[string]any)
		if !ok {
			return false
		}
		v = o[p]
	}
	return containsValue(v, w)
}

func containsValue(v, w any) bool {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if containsValue(e, w) {
				return true
			}
		}
	case map[string]any:
		for _, e := range x {
			if containsValue(e, w) {
				return true
			}
		}
	}
	return fmt.Sprint(v) == fmt.Sprint(w)
}

func clientSide(t *catalog.Tools, bt catalog.BuiltinTool) bool {
	for _, x := range t.Client {
		if x.Name == bt.Name && len(x.Types) == len(bt.Types) && (len(x.Types) == 0 || x.Types[0] == bt.Types[0]) {
			return true
		}
	}
	return false
}

func appendOnce(l []string, s string) []string {
	for _, x := range l {
		if x == s {
			return l
		}
	}
	return append(l, s)
}

func sameNumber(a, b any) bool { return b != nil && fmt.Sprint(a) == fmt.Sprint(b) }

func num(n json.Number) float64 {
	v, _ := n.Float64()
	return v
}

func note(c catalog.Constraint) string {
	if c.Note != "" {
		return " (" + c.Note + ")"
	}
	return ""
}

// conversation: a prefilled assistant turn the model does not continue, and instructions in the middle
// of the conversation it takes none of.
func (c *checker) conversation() {
	cv := c.m.Conversation
	if cv == nil {
		return
	}
	if cv.AssistantPrefill != nil && !*cv.AssistantPrefill {
		if n := len(c.r.Messages); n > 0 && c.r.Messages[n-1].Role == neutral.RoleAssistant {
			// no action: removing the turn changes what is asked, and what it should become is the caller's
			c.unsup("assistant_prefill_unsupported", fmt.Sprintf("messages[%d]", n-1), "conversation.assistant_prefill", nil,
				"%s does not continue a prefilled assistant turn", c.m.ID)
		}
	}
	if cv.MidSystem != nil && !*cv.MidSystem {
		for i, m := range c.r.Messages {
			if m.Role == neutral.RoleSystem {
				p := fmt.Sprintf("messages[%d]", i)
				c.unsup("mid_system_unsupported", p, "conversation.mid_system", []Action{Remove(ImpactRemovesInput, p)},
					"%s takes no instructions in the middle of a conversation", c.m.ID)
			}
		}
	}
}

// FeatureHeaders returns the headers the catalog says the request needs on the model (needs_header: a beta
// flag a feature or a field takes), for the codec to send: translation, not a change. With d, it reports
// how each feature the request turns on is sent (a note naming its header), and as an issue of the
// dialect's scope each one no header turns on here (a feature reaches an API only as a header), and a
// header the model's API rejects.
func FeatureHeaders(dialectName string, r *neutral.Request, opt EncodeOptions, d *Diagnosis) []catalog.Header {
	m := opt.Model
	if m == nil {
		for i, x := range r.Features {
			p := "features[" + strconv.Itoa(i) + "]"
			d.Add(Unrep("feature_unrepresentable", p, ImpactRemovesSetting, "without a catalog model no header is known that turns on %s", x))
		}
		return nil
	}
	wireName := opt.For(dialectName)
	if len(r.Features) == 0 && !needsHeaders(m) {
		return nil
	}
	var hs []catalog.Header
	headered := map[string]catalog.Header{}
	for _, con := range m.Applying(Attrs(r, m, opt.As(wireName))) {
		if con.Effect != "needs_header" || !usesTarget(r, m, opt, wireName, con.Target) || con.Value != nil && !hasValue(r, wireName, con.Target, con.Value) {
			continue
		}
		alts := con.Headers
		if con.Header != nil {
			alts = append([]catalog.Header{*con.Header}, alts...)
		}
		var ok []catalog.Header // any one will do, but never one the API rejects
		for _, h := range alts {
			if !Rejects(m, h.Name, h.Value) {
				ok = append(ok, h)
			}
		}
		if len(ok) == 0 {
			if len(alts) > 0 && d.Checking() {
				d.Add(Issue{Code: "feature_header_rejected", Kind: Unsupported, Scope: ConstraintScope(con), Path: targetPath(con.Target),
					Message: fmt.Sprintf("the header %s needs (%s: %s) is one %s rejects", con.Target, alts[0].Name, alts[0].Value, m.ID),
					Source:  FactSource(m, "rejected_headers", con.Sources)})
			}
			continue
		}
		found := false
		for _, x := range hs {
			for _, h := range ok {
				if x == h {
					headered[con.Target], found = h, true
				}
			}
		}
		if !found {
			headered[con.Target] = ok[0]
			hs = append(hs, ok[0])
		}
	}
	for i, x := range r.Features {
		p := "features[" + strconv.Itoa(i) + "]"
		if h, ok := headered[x]; ok {
			d.Note("feature_header", p, "turned on with the header %s: %s", h.Name, h.Value)
			continue
		}
		d.Add(Unrep("feature_unrepresentable", p, ImpactRemovesSetting, "the catalog names no header that turns on %s for %s here", x, m.ID))
	}
	return hs
}

func needsHeaders(m *catalog.Model) bool {
	for _, c := range m.Constraints {
		if c.Effect == "needs_header" {
			return true
		}
	}
	return false
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// Clone deep-copies a request, raw JSON byte for byte.
func Clone(req *neutral.Request) (*neutral.Request, error) {
	if req == nil {
		return nil, fmt.Errorf("nil request")
	}
	return deepCopy(reflect.ValueOf(req)).Interface().(*neutral.Request), nil
}

func deepCopy(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Elem().Type())
		out.Elem().Set(deepCopy(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		for i := 0; i < v.NumField(); i++ {
			if out.Field(i).CanSet() {
				out.Field(i).Set(deepCopy(v.Field(i)))
			}
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(deepCopy(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		it := v.MapRange()
		for it.Next() {
			out.SetMapIndex(it.Key(), deepCopy(it.Value()))
		}
		return out
	}
	return v
}

// JSONEqual reports whether two JSON texts hold the same value.
func JSONEqual(a, b []byte) bool {
	var x, y any
	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	if da.Decode(&x) != nil || db.Decode(&y) != nil {
		return false
	}
	return fmt.Sprint(x) == fmt.Sprint(y)
}
