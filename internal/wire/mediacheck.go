package wire

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckImage and CheckVideo report what the catalog says of the model (opt.Model, viewed for the
// dialect) against a media request: a setting the model does not take, input it does not read, a count
// over its limit, each with the action that resolves it; a limit no action resolves (a prompt too long)
// with none. Facts the catalog does not state make no issue. They change nothing; codecs call them from
// CheckRequest when d is checking.

// CheckImage checks an image request for a dialect (with opt.Dialect, the one the codec renders the body
// for).
func CheckImage(dialectName string, r *neutral.ImageRequest, opt EncodeOptions, d *Diagnosis) {
	f := newMediaChecker(opt, d, opt.For(dialectName))
	if f == nil {
		return
	}
	f.start(imageParameters(r), r.Extra)
	Disputes(f.m, r.Model, "", opt, d)
	Access(f.m, sentParameters(optionAttrs(opt), f.m, opt.For(f.m.Dialect), f.sent, r.Extra), d)
	m := f.m
	f.readableInputs(r.Inputs)
	if img := m.Image; img != nil {
		if img.MaxPromptCharacters != nil && len([]rune(r.Prompt)) > *img.MaxPromptCharacters {
			f.issue(OverLimit, "prompt_too_long", "prompt", "image.max_prompt_characters", nil, "%d characters; %s takes at most %d", len([]rune(r.Prompt)), m.ID, *img.MaxPromptCharacters)
		}
		f.inputs(r.Inputs)
		if max := maxCount(img.Outputs); max > 0 && r.N != nil && *r.N > max {
			f.issue(OverLimit, "count_over_limit", "n", "image.outputs.max_count", []Action{Set("lower", ImpactInsertsLimit, "n", max), Remove(ImpactRemovesSetting, "n")},
				"%d images; %s makes at most %d per request", *r.N, m.ID, max)
		}
		if r.Size != "" && !sizeTaken(img, r.Size) {
			f.unsup("size", "image.outputs.size", ImpactRemovesSetting, "%s does not make %q images", m.ID, r.Size)
		}
		if r.Format != "" {
			if formats := outputFormats(img.Outputs); len(formats) > 0 && !containsFold(formats, r.Format) {
				f.unsup("format", "image.outputs.formats", ImpactRemovesSetting, "%s does not write %q (it writes %s)", m.ID, r.Format, strings.Join(formats, ", "))
			}
		}
	}
	f.param("aspect_ratio", "aspect_ratio", r.AspectRatio)
	f.param("resolution", "resolution", r.Resolution)
	f.param("quality", "quality", r.Quality)
	f.param("background", "background", r.Background)
	f.param("moderation", "moderation", r.Moderation)
	f.param("output_format", "format", r.Format)
	f.intParam("output_compression", "compression", r.Compression)
	f.intParam("partial_images", "partial_images", r.PartialImages)
	f.fields(map[string]mediaField{
		"n":                  {"n", r.N != nil},
		"size":               {"size", r.Size != ""},
		"quality":            {"quality", r.Quality != ""},
		"background":         {"background", r.Background != ""},
		"moderation":         {"moderation", r.Moderation != ""},
		"output_format":      {"format", r.Format != ""},
		"output_compression": {"compression", r.Compression != nil},
		"partial_images":     {"partial_images", r.PartialImages != nil},
		"aspect_ratio":       {"aspect_ratio", r.AspectRatio != ""},
		"resolution":         {"resolution", r.Resolution != ""},
		"seed":               {"seed", r.Seed != nil},
		"stream":             {"stream", r.Stream},
	}, r.Extra)
}

// CheckVideo checks a video request for a dialect, as CheckImage an image request.
func CheckVideo(dialectName string, r *neutral.VideoRequest, opt EncodeOptions, d *Diagnosis) {
	f := newMediaChecker(opt, d, opt.For(dialectName))
	if f == nil {
		return
	}
	f.start(videoParameters(r), r.Extra)
	Disputes(f.m, r.Model, "", opt, d)
	Access(f.m, sentParameters(optionAttrs(opt), f.m, opt.For(f.m.Dialect), f.sent, r.Extra), d)
	m := f.m
	f.readableInputs(r.Inputs)
	if v := m.Video; v != nil {
		if v.GeneratesAudio != nil && !*v.GeneratesAudio && r.Audio != nil && *r.Audio {
			f.unsup("audio", "video.generates_audio", ImpactRemovesSetting, "%s does not make a soundtrack", m.ID)
		}
		counts := map[string]int{}
		for i, in := range r.Inputs {
			path := InputPath(i)
			if f.reported[path] {
				continue
			}
			rm := []Action{Remove(ImpactRemovesInput, path)}
			switch in.Role {
			case neutral.RoleFirstFrame, neutral.RoleLastFrame:
				if v.FrameImages != nil && !contains(v.FrameImages, string(in.Role)) {
					f.issue(Unsupported, "input_unsupported", path, "video.frame_images", rm, "%s does not pin a %s", m.ID, in.Role)
				}
			case neutral.RoleKeyframe:
				counts["keyframe"]++
				if v.Keyframes != nil && v.Keyframes.Max != nil && counts["keyframe"] > *v.Keyframes.Max {
					f.issue(OverLimit, "inputs_over_limit", path, "video.keyframes.max", rm, "%s takes at most %d keyframes", m.ID, *v.Keyframes.Max)
				}
			case neutral.RoleReference:
				counts[in.Kind]++
				if max, ok := v.MaxInputReferences[in.Kind]; ok && counts[in.Kind] > max {
					f.issue(OverLimit, "inputs_over_limit", path, "video.max_input_references."+in.Kind, rm, "%s takes at most %d %s references", m.ID, max, in.Kind)
				}
			}
		}
		if r.AutoSeconds && v.AutoDuration != nil && !*v.AutoDuration {
			f.unsup("auto_seconds", "video.auto_duration", ImpactChangesGenerationControl, "%s does not choose the length itself", m.ID)
		}
		if mode := videoModes(v, r); len(mode) > 0 {
			if r.Resolution != "" && !anyMode(mode, func(x catalog.VideoMode) bool {
				return x.Resolution == "" || strings.EqualFold(x.Resolution, r.Resolution)
			}) {
				f.unsup("resolution", "video.output_modes", ImpactRemovesSetting, "%s does not make %s video this way", m.ID, r.Resolution)
			}
			if r.Seconds != nil && !anyMode(mode, func(x catalog.VideoMode) bool { return modeSeconds(x, r.Operation, *r.Seconds) }) {
				f.unsup("seconds", "video.output_modes", ImpactRemovesSetting, "%s does not make %g seconds of video this way", m.ID, *r.Seconds)
			}
		}
	}
	f.param("aspect_ratio", "aspect_ratio", r.AspectRatio)
	f.param("resolution", "resolution", r.Resolution)
	if r.Seconds != nil {
		s := strconv.FormatFloat(*r.Seconds, 'f', -1, 64)
		if f.rejects("duration", s) {
			f.unsup("seconds", "parameters.duration", ImpactRemovesSetting, "%s does not take %s seconds", m.ID, s)
		}
	}
	// a length left to the model is duration -1 on the APIs that take it (wire.AutoSeconds): a model whose
	// duration values are listed without it does not take it
	duration := mediaField{"seconds", r.Seconds != nil}
	if r.AutoSeconds && r.Seconds == nil {
		duration = mediaField{"auto_seconds", true}
		if f.rejects("duration", "-1") {
			f.unsup("auto_seconds", "parameters.duration", ImpactChangesGenerationControl, "%s does not choose the length itself", m.ID)
		}
	}
	f.fields(map[string]mediaField{
		"duration":       duration,
		"resolution":     {"resolution", r.Resolution != ""},
		"aspect_ratio":   {"aspect_ratio", r.AspectRatio != ""},
		"size":           {"size", r.Size != ""},
		"generate_audio": {"audio", r.Audio != nil},
		"seed":           {"seed", r.Seed != nil},
	}, r.Extra)
}

// ---------------------------------------------------------------- helpers

type mediaChecker struct {
	m *catalog.Model
	// wire is the dialect the request is encoded for: its Extra holds the dialect's own fields
	wire string
	opt  EncodeOptions
	d    *Diagnosis
	// sent are the parameter values the request's own fields send, by catalog key
	sent map[string]string
	// reported are the paths an issue with a remove action was reported for
	reported map[string]bool
	// the constraints that apply and those met at an open boundary, and what they leave unstated
	applying, undecided []catalog.Constraint
	unstated            map[string]bool
}

// start takes the parameter values the request sends, and sorts the constraints by them.
func (f *mediaChecker) start(sent map[string]string, x neutral.Extra) {
	f.sent = sent
	f.applying, f.undecided = f.m.ConstraintsFor(sentParameters(optionAttrs(f.opt), f.m, f.opt.For(f.m.Dialect), f.sent, x))
	f.unstated = Unstated(f.applying, f.undecided)
}

func newMediaChecker(opt EncodeOptions, d *Diagnosis, wire string) *mediaChecker {
	if opt.Model == nil || !d.Checking() {
		return nil
	}
	return &mediaChecker{m: opt.Model, opt: opt, wire: wire, d: d, reported: map[string]bool{}}
}

func (f *mediaChecker) issue(k Kind, code, path, fact string, actions []Action, format string, a ...any) {
	for _, x := range actions {
		for _, e := range x.Edits {
			if e.Op == OpRemove {
				f.reported[e.Path] = true
			}
		}
	}
	is := Issue{Code: code, Kind: k, Scope: ScopeModel, Path: path, Message: fmt.Sprintf(format, a...), Source: FactSource(f.m, fact, nil), Actions: actions}
	if k == Unsupported {
		is = Settle(f.m, f.unstated, is)
	}
	f.d.Add(is)
}

// unsup reports a setting at path the model does not take.
func (f *mediaChecker) unsup(path, fact string, impact Impact, format string, a ...any) {
	if f.reported[path] {
		return // one issue per setting
	}
	f.issue(Unsupported, "value_unsupported", path, fact, []Action{Remove(impact, path)}, format, a...)
}

// mediaField is a request field the catalog's request_fields and constraints can name: its path on the
// neutral request, and whether it is set.
type mediaField struct {
	path string
	set  bool
}

// fields reports the model's request_fields (false: the model does not take it) and the constraints on
// request fields that hold for the request (unavailable; range for numbers) against the fields the request
// sets, by their wire names; x is the request's Extra, whose fields of the dialect count too.
func (f *mediaChecker) fields(fs map[string]mediaField, x neutral.Extra) {
	pathOf := func(name string) (string, bool) {
		if fl, ok := fs[name]; ok {
			return fl.path, fl.set
		}
		_, ok := x.Of(f.wire)[name]
		return "extra[" + f.wire + "][" + name + "]", ok
	}
	for _, name := range SortedKeys(f.m.RequestFields) {
		if p, set := pathOf(name); !f.m.RequestFields[name] && set && !f.reported[p] {
			f.issue(Unsupported, "field_unsupported", p, "request_fields."+name, []Action{Remove(ImpactRemovesSetting, p)}, "%s does not take %s", f.m.ID, name)
		}
	}
	for _, c := range f.applying {
		name, ok := strings.CutPrefix(c.Target, "request_fields.")
		if !ok {
			continue
		}
		p, set := pathOf(name)
		if !set || f.reported[p] {
			continue
		}
		rm := []Action{Remove(ImpactRemovesSetting, p)}
		switch c.Effect {
		case "unstated":
			f.reported[p] = true
			f.d.Add(Issue{Code: "fact_unstated", Kind: Undecided, Scope: ConstraintScope(c), Path: p,
				Message: "the sources do not say whether " + name + " is taken here" + noteOf(c), Source: FactSource(f.m, c.Target, c.Sources)})
		case "unavailable":
			f.reported[p] = true
			f.d.Add(Issue{Code: "field_unavailable", Kind: Unsupported, Scope: ConstraintScope(c), Path: p, Message: name + " is not available here" + noteOf(c),
				Source: FactSource(f.m, c.Target, c.Sources), Actions: rm})
		case "range":
			if v, ok := numberOf(x.Of(f.wire)[name]); ok && (c.Min != nil && v < num(*c.Min) || c.Max != nil && v > num(*c.Max)) {
				f.reported[p] = true
				f.d.Add(Issue{Code: "field_out_of_range", Kind: OverLimit, Scope: ConstraintScope(c), Path: p, Message: name + " is outside the range taken here" + noteOf(c),
					Source: FactSource(f.m, c.Target, c.Sources), Actions: rm})
			}
		}
	}
	for _, c := range f.undecided {
		if name, ok := strings.CutPrefix(c.Target, "request_fields."); ok {
			if p, set := pathOf(name); set {
				f.d.Add(Issue{Code: "condition_undecided", Kind: Undecided, Scope: ConstraintScope(c), Path: p,
					Message: fmt.Sprintf("whether %s is %s here is not known: a condition is met at a boundary the sources leave open%s", name,
						strings.ReplaceAll(c.Effect, "_", " "), noteOf(c)), Source: FactSource(f.m, c.Target, c.Sources)})
			}
		}
	}
}

func noteOf(c catalog.Constraint) string {
	if c.Note == "" {
		return ""
	}
	return " (" + c.Note + ")"
}

func numberOf(raw json.RawMessage) (float64, bool) {
	var v float64
	return v, raw != nil && json.Unmarshal(raw, &v) == nil
}

// ForeignMedia reports, as issues of the dialect's scope, the fields other dialects than own keep in a
// media request's Extra and its inputs'.
func ForeignMedia(d *Diagnosis, x neutral.Extra, inputs []neutral.MediaInput, own ...string) {
	foreignExtra(d, "", x, own)
	for i := range inputs {
		if len(inputs[i].Extra) > 0 {
			foreignExtra(d, InputPath(i), inputs[i].Extra, own)
		}
	}
}

// rejects reports whether the catalog lists the parameter and says it does not take the value.
func (f *mediaChecker) rejects(key, value string) bool {
	p, ok := f.m.Parameter(key)
	if !ok || len(p.When) > 0 {
		return false
	}
	takes, known := p.Takes(value)
	return known && !takes
}

func (f *mediaChecker) param(key, path string, v string) {
	if v != "" && f.rejects(key, v) {
		p, _ := f.m.Parameter(key)
		f.unsup(path, "parameters."+key, ImpactRemovesSetting, "%s does not take %q%s", f.m.ID, v, takesList(p))
	}
}

func (f *mediaChecker) intParam(key, path string, v *int) {
	if v != nil && f.rejects(key, strconv.Itoa(*v)) {
		p, _ := f.m.Parameter(key)
		f.unsup(path, "parameters."+key, ImpactRemovesSetting, "%s does not take %d%s", f.m.ID, *v, takesList(p))
	}
}

func takesList(p catalog.Parameter) string {
	if len(p.Values) > 0 {
		return " (it takes " + strings.Join(p.Values, ", ") + ")"
	}
	var lo, hi string
	if p.Min != nil {
		lo = p.Min.String()
	}
	if p.Max != nil {
		hi = p.Max.String()
	}
	return " (it takes " + lo + " to " + hi + ")"
}

// inputs reports a mask or markup the model does not take, and inputs over the model's image count
// (counting those not already reported).
func (f *mediaChecker) inputs(in []neutral.MediaInput) {
	img := f.m.Image
	images := 0
	for i, x := range in {
		path := InputPath(i)
		if f.reported[path] {
			continue
		}
		rm := []Action{Remove(ImpactRemovesInput, path)}
		switch x.Role {
		case neutral.RoleMask:
			if img.EditMask != nil && !*img.EditMask {
				f.issue(Unsupported, "input_unsupported", path, "image.edit_mask", rm, "%s takes no mask", f.m.ID)
			}
		case neutral.RoleMarkup:
			if img.EditMarkup != nil && !*img.EditMarkup {
				f.issue(Unsupported, "input_unsupported", path, "image.edit_markup", rm, "%s takes no markup", f.m.ID)
			}
		case neutral.RoleSource, neutral.RoleReference:
			images++
			if img.MaxInputImages != nil && images > *img.MaxInputImages {
				f.issue(OverLimit, "inputs_over_limit", path, "image.max_input_images", rm, "%s takes at most %d input images", f.m.ID, *img.MaxInputImages)
			}
		}
	}
}

func maxCount(outs []catalog.ImageOutput) int {
	max := 0
	for _, o := range outs {
		if o.MaxCount == nil {
			return 0 // some output has no stated limit
		}
		if *o.MaxCount > max {
			max = *o.MaxCount
		}
	}
	return max
}

func outputFormats(outs []catalog.ImageOutput) []string {
	var out []string
	for _, o := range outs {
		for _, x := range o.Formats {
			if !contains(out, x) {
				out = append(out, x)
			}
		}
	}
	return out
}

// sizeTaken reports whether the model makes images of a size: a listed size, or one the free-size rule
// allows. Without listed sizes nothing is known and every size is taken.
func sizeTaken(img *catalog.Image, size string) bool {
	var sizes []string
	for _, o := range img.Outputs {
		if o.Size != "" {
			sizes = append(sizes, o.Size)
		}
	}
	if len(sizes) == 0 && img.OutputSizeRule == nil {
		return true
	}
	if containsFold(sizes, size) {
		return true
	}
	if img.OutputSizeRule != nil {
		return sizeRule(img.OutputSizeRule, size)
	}
	return false
}

func sizeRule(r *catalog.SizeRule, size string) bool {
	w, h, ok := parseSize(size)
	if !ok {
		return false
	}
	if r.MultipleOfPx != nil && (w%*r.MultipleOfPx != 0 || h%*r.MultipleOfPx != 0) {
		return false
	}
	if r.MaxEdgePx != nil && (w > *r.MaxEdgePx || h > *r.MaxEdgePx) {
		return false
	}
	px := w * h
	if r.MinPixels != nil && px < *r.MinPixels {
		return false
	}
	if r.MaxPixels != nil && px > *r.MaxPixels {
		return false
	}
	aspect := float64(w) / float64(h)
	if lo, ok := parseRatio(r.AspectMin); ok && aspect < lo {
		return false
	}
	if hi, ok := parseRatio(r.AspectMax); ok && aspect > hi {
		return false
	}
	return true
}

func parseSize(s string) (w, h int, ok bool) {
	a, b, found := strings.Cut(strings.ToLower(s), "x")
	if !found {
		return 0, 0, false
	}
	w, err1 := strconv.Atoi(a)
	h, err2 := strconv.Atoi(b)
	return w, h, err1 == nil && err2 == nil && w > 0 && h > 0
}

func parseRatio(s string) (float64, bool) {
	a, b, found := strings.Cut(s, ":")
	if !found {
		return 0, false
	}
	x, err1 := strconv.ParseFloat(a, 64)
	y, err2 := strconv.ParseFloat(b, 64)
	if err1 != nil || err2 != nil || y == 0 {
		return 0, false
	}
	return x / y, true
}

// videoModes returns the model's output modes for the request's operation and main input.
func videoModes(v *catalog.Video, r *neutral.VideoRequest) []catalog.VideoMode {
	op := string(r.Operation)
	if op == "" {
		op = string(neutral.VideoGenerate)
	}
	input := "text"
	switch {
	case len(neutral.Inputs(r.Inputs, neutral.RoleSource)) > 0:
		input = "video"
	case len(neutral.Inputs(r.Inputs, neutral.RoleReference)) > 0:
		input = "reference"
	case len(neutral.Inputs(r.Inputs, neutral.RoleFirstFrame)) > 0:
		input = "image"
	}
	var out []catalog.VideoMode
	for _, x := range v.OutputModes {
		if (x.Operation == "" || x.Operation == op) && x.InputType == input {
			out = append(out, x)
		}
	}
	return out
}

func anyMode(ms []catalog.VideoMode, ok func(catalog.VideoMode) bool) bool {
	for _, m := range ms {
		if ok(m) {
			return true
		}
	}
	return false
}

func modeSeconds(m catalog.VideoMode, op neutral.VideoOperation, s float64) bool {
	if op == neutral.VideoExtend && m.ExtendSeconds != nil {
		return m.ExtendSeconds.Holds(s)
	}
	if len(m.Seconds) > 0 {
		for _, x := range m.Seconds {
			if float64(x) == s {
				return true
			}
		}
		return false
	}
	return m.SecondsRange.Holds(s)
}

func containsFold(l []string, s string) bool {
	for _, x := range l {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// readableInputs reports media inputs of a kind the model does not read; a voice the API knows by name is
// not media.
func (f *mediaChecker) readableInputs(in []neutral.MediaInput) {
	for i, x := range in {
		if x.Voice == nil && x.Kind != "" {
			if reads, known := f.m.Reads(x.Kind); known && !reads {
				p := InputPath(i)
				f.issue(Unsupported, "input_unsupported", p, "modalities.input."+x.Kind, []Action{Remove(ImpactRemovesInput, p)}, "%s does not read %s", f.m.ID, x.Kind)
			}
		}
	}
}
