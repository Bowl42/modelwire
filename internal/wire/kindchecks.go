package wire

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// What CheckSpeech, CheckTranscription and CheckEmbedding share: the request's attributes for catalog
// conditions, the constraints on request fields the image and video checks leave to the chat checker
// (not_with, ignored), the impact of removing each field, sizes as the catalog prints them, and language
// tags.

// begin is start for a request whose attributes are a: the constraints are sorted by them.
func (f *mediaChecker) begin(sent map[string]string, a catalog.Attrs) {
	f.sent = sent
	f.applying, f.undecided = f.m.ConstraintsFor(a)
	f.unstated = Unstated(f.applying, f.undecided)
}

// kindAttrs are the attributes of a speech, transcription or embedding request: the options', the
// parameters its fields send, what it carries (request: stream), its modalities in and out, and the
// operation it calls (operation: the registry operations word async_invoke for a deferred request, a job,
// else invoke, the synchronous call; a catalog condition on an API path is written for other kinds).
func kindAttrs(opt EncodeOptions, m *catalog.Model, sent map[string]string, x neutral.Extra, stream, deferred bool, in, out []string) catalog.Attrs {
	a := optionAttrs(opt)
	if m != nil {
		a = sentParameters(a, m, opt.For(m.Dialect), sent, x)
	}
	if a.Strings == nil {
		a.Strings = map[string]string{}
	}
	if deferred {
		a.Strings["operation"] = "async_invoke"
	} else {
		a.Strings["operation"] = "invoke"
	}
	if stream {
		a.Sets["request"] = []string{"stream"}
	} else {
		a.Sets["request"] = nil
	}
	a.Sets["input_modalities"] = in
	a.Sets["output_modalities"] = out
	return a
}

// RequestAttrs are the attributes of a request of any kind for catalog conditions, by the model viewed for
// the dialect the request is encoded for (opt.Model; nil: the options' alone).
func RequestAttrs(req any, opt EncodeOptions) catalog.Attrs {
	m := opt.Model
	if m == nil {
		return optionAttrs(opt)
	}
	switch r := req.(type) {
	case *neutral.Request:
		return Attrs(r, m, opt)
	case *neutral.ImageRequest:
		return sentParameters(optionAttrs(opt), m, opt.For(m.Dialect), imageParameters(r), r.Extra)
	case *neutral.VideoRequest:
		return sentParameters(optionAttrs(opt), m, opt.For(m.Dialect), videoParameters(r), r.Extra)
	case *neutral.SpeechRequest:
		return speechAttrs(r, m, opt)
	case *neutral.TranscriptionRequest:
		return transcriptionAttrs(r, m, opt)
	case *neutral.EmbeddingRequest:
		return embeddingAttrs(r, m, opt)
	}
	return optionAttrs(opt)
}

// retune gives the remove actions of the issues reported since the n-th the impact a field's removal has,
// where it is not removes_setting (fields reports every field with that): instructions and a prompt
// change how the model generates.
func (f *mediaChecker) retune(n int, impacts map[string]Impact) {
	for i := n; i < len(f.d.Issues); i++ {
		is := &f.d.Issues[i]
		imp, ok := impacts[is.Path]
		if !ok {
			continue
		}
		for k := range is.Actions {
			if is.Actions[k].Key == "remove" {
				is.Actions[k].Impact = imp
			}
		}
	}
}

// pairs reports the constraints on request fields that hold for the request beyond those fields reports:
// not_with (two fields the model does not take together: Invalid, one remove per side) and ignored (a
// field, or one value of it, the model takes and does nothing with). req is the request, whose values the
// constraint's value is compared with; impacts give a field's removal impact where it is not
// removes_setting.
func (f *mediaChecker) pairs(req any, fs map[string]mediaField, impacts map[string]Impact) {
	impact := func(p string) Impact {
		if imp, ok := impacts[p]; ok {
			return imp
		}
		return ImpactRemovesSetting
	}
	for _, c := range f.applying {
		name, ok := strings.CutPrefix(c.Target, "request_fields.")
		if !ok {
			continue
		}
		fl, ok := fs[name]
		if !ok || !fl.set || f.reported[fl.path] {
			continue
		}
		switch c.Effect {
		case "not_with":
			with := strings.TrimPrefix(c.With, "request_fields.")
			if other, ok := fs[with]; ok && other.set && !f.reported[other.path] {
				f.d.Add(Issue{Code: "field_conflict", Kind: Invalid, Scope: ConstraintScope(c), Path: fl.path,
					Message: name + " cannot be sent with " + with + noteOf(c), Source: FactSource(f.m, c.Target, c.Sources),
					Actions: []Action{Remove(impact(fl.path), fl.path), Remove(impact(other.path), other.path)}})
			}
		case "ignored":
			if c.Value != nil {
				v, ok := ValueAt(req, fl.path)
				raw, err := json.Marshal(v)
				if !ok || err != nil || !rawEqual(raw, c.Value) {
					continue
				}
			}
			f.reported[fl.path] = true
			f.d.Add(Issue{Code: "field_ignored", Kind: Unsupported, Scope: ConstraintScope(c), Path: fl.path,
				Message: name + " has no effect here" + noteOf(c), Source: FactSource(f.m, c.Target, c.Sources),
				Actions: []Action{Remove(impact(fl.path), fl.path)}})
		}
	}
}

// overLimit reports a limit the request breaks, with the actions given (none: no action resolves it).
func (f *mediaChecker) overLimit(code, path, fact string, actions []Action, format string, a ...any) {
	f.issue(OverLimit, code, path, fact, actions, format, a...)
}

// nearest is the listed value nearest v (the lower of two as near); false for an empty list.
func nearest(l []int, v int) (int, bool) {
	best, ok := 0, false
	for _, x := range l {
		if !ok || absInt(x-v) < absInt(best-v) || absInt(x-v) == absInt(best-v) && x < best {
			best, ok = x, true
		}
	}
	return best, ok
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func containsInt(l []int, v int) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// rangeBounds are a catalog range's bounds as numbers; a bound the range leaves open is ±Inf.
func rangeBounds(r *catalog.Range) (lo, hi float64, ok bool) {
	lo, hi = math.Inf(-1), math.Inf(1)
	if r.Min != "" {
		v, err := strconv.ParseFloat(r.Min, 64)
		if err != nil {
			return 0, 0, false
		}
		lo = v
	}
	if r.Max != "" {
		v, err := strconv.ParseFloat(r.Max, 64)
		if err != nil {
			return 0, 0, false
		}
		hi = v
	}
	return lo, hi, true
}

// outside reports whether v is outside a range, and the bound it passes (the one a clamp sets, "" where
// that bound is exclusive and so not a value the range takes).
func outside(r *catalog.Range, v float64) (out bool, bound string) {
	lo, hi, ok := rangeBounds(r)
	if !ok {
		return false, ""
	}
	switch {
	case v < lo || r.MinExclusive && v == lo:
		if r.MinExclusive {
			return true, ""
		}
		return true, r.Min
	case v > hi || r.MaxExclusive && v == hi:
		if r.MaxExclusive {
			return true, ""
		}
		return true, r.Max
	}
	return false, ""
}

// byteSize is a size as the catalog prints it ("25 MB", "20 MiB", "3.75 MB"), as the range of byte counts
// it may mean: a binary unit (KiB, MiB, GiB) is exact; a decimal-looking one (KB, MB, GB) is read as the
// page prints it, which leaves open whether it means powers of ten or of two, so lo is the decimal
// reading and hi the binary one. ok is false for a size the library cannot read.
func byteSize(s string) (lo, hi *big.Rat, ok bool) {
	num, unit, found := strings.Cut(strings.TrimSpace(s), " ")
	if !found {
		i := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
		if i <= 0 {
			return nil, nil, false
		}
		num, unit = s[:i], s[i:]
	}
	n, ok := new(big.Rat).SetString(strings.TrimSpace(num))
	if !ok || n.Sign() < 0 {
		return nil, nil, false
	}
	var dec, bin int64
	switch strings.TrimSpace(unit) {
	case "B", "bytes":
		dec, bin = 1, 1
	case "KiB":
		dec, bin = 1<<10, 1<<10
	case "MiB":
		dec, bin = 1<<20, 1<<20
	case "GiB":
		dec, bin = 1<<30, 1<<30
	case "KB", "kB":
		dec, bin = 1e3, 1<<10
	case "MB":
		dec, bin = 1e6, 1<<20
	case "GB":
		dec, bin = 1e9, 1<<30
	default:
		return nil, nil, false
	}
	lo = new(big.Rat).Mul(n, new(big.Rat).SetInt64(dec))
	hi = new(big.Rat).Mul(n, new(big.Rat).SetInt64(bin))
	return lo, hi, true
}

// tooLarge reports n bytes against a printed size: over (larger than every reading), open (larger than
// one reading but not the other: the unit's meaning decides, which the page leaves open).
func tooLarge(n int, size string) (over, open, ok bool) {
	lo, hi, ok := byteSize(size)
	if !ok {
		return false, false, false
	}
	v := new(big.Rat).SetInt64(int64(n))
	return v.Cmp(hi) > 0, v.Cmp(lo) > 0 && v.Cmp(hi) <= 0, true
}

// langTaken reports whether a language tag is among those listed: the same tag, or the same language
// where one of the two names no region or script (en takes en-US; en-US takes en).
func langTaken(l []string, tag string) bool {
	p := primaryTag(tag)
	for _, x := range l {
		if strings.EqualFold(x, tag) || strings.EqualFold(x, p) && p != tag || strings.EqualFold(primaryTag(x), tag) {
			return true
		}
	}
	return false
}

func primaryTag(tag string) string {
	if i := strings.IndexAny(tag, "-_"); i > 0 {
		return tag[:i]
	}
	return tag
}

// formatFits reports whether an entry's audio may be the format f asks for: the container, codec and PCM
// layout both state agree (a part either leaves open is no conflict). The entry is read in place, with the
// registry's description of its format word.
func formatFits(e catalog.AudioFormatEntry, reg *catalog.Registry, f neutral.AudioFormat) bool {
	container, codec, pcm := e.Container, e.Codec, e.PCM
	if def, ok := reg.AudioFormats[e.Format]; ok {
		if container == "" {
			container = def.Container
		}
		if codec == "" {
			codec = def.Codec
		}
		if pcm == nil {
			pcm = def.PCM
		}
	}
	return (f.Container == "" || container == "" || f.Container == container) &&
		(f.Codec == "" || codec == "" || f.Codec == codec) &&
		(f.PCM == nil || pcm == nil || *f.PCM == *pcm)
}

// anyFormatFits reports whether some entry may be the format f asks for.
func anyFormatFits(l []catalog.AudioFormatEntry, f neutral.AudioFormat) bool {
	reg := catalog.Vocabulary()
	for _, e := range l {
		if formatFits(e, reg, f) {
			return true
		}
	}
	return false
}

// formatAsked reports whether f asks for a format (a container, codec or sample layout), not only a rate,
// channels or bitrate.
func formatAsked(f neutral.AudioFormat) bool {
	return f.Container != "" || f.Codec != "" || f.PCM != nil
}

// formatWords says the values of format entries.
func formatWords(l []catalog.AudioFormatEntry) string {
	var b strings.Builder
	for i, e := range l {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(e.Value)
	}
	return b.String()
}

// intsText says a list of numbers.
func intsText(l []int) string {
	var b strings.Builder
	for i, x := range l {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Itoa(x))
	}
	return b.String()
}

// audioSetting reports a rate, channel count or bitrate of the output the model does not list, with remove
// and, where the list has one, the nearest listed value.
func (f *mediaChecker) audioSetting(path, fact, what string, listed []int, v *int) {
	if v == nil || len(listed) == 0 || containsInt(listed, *v) {
		return
	}
	acts := []Action{Remove(ImpactChangesOutputFormat, path)}
	if n, ok := nearest(listed, *v); ok {
		a := Set("set", ImpactChangesOutputFormat, path, n)
		a.Reason = fmt.Sprintf("the nearest %s %s lists", what, f.m.ID)
		acts = append(acts, a)
	}
	f.issue(Unsupported, "value_unsupported", path, fact, acts, "%s does not take %s %d (it takes %s)", f.m.ID, what, *v, intsText(listed))
}
