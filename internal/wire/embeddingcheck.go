package wire

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckEmbedding reports what the catalog says of the model (opt.Model, viewed for the dialect) against
// an embedding request, as CheckImage does for an image request:
//
//   - count_over_limit (OverLimit, model) for more inputs than embedding.max_inputs: no action (Apply
//     changes one request; neutral.SplitEmbeddings makes several, and Merge joins their answers);
//   - prompt_too_long (OverLimit) for an input whose text is over max_input_characters (code points) or
//     max_input_bytes (UTF-8), with set truncate to a side embedding.truncation lists (removes_input),
//     where the request asks no truncation;
//   - value_unsupported (Unsupported) for dimensions embedding.dimensions (or dimensions_range) does not
//     take (remove, changes_output_format; then set the next larger value taken), a vector type
//     vector_types does not list and a packing packings does not list (remove, changes_output_format: a
//     response encoder still writes the packing its caller asked for), a truncation truncation does not
//     list (remove), normalize false where vectors are always normalized (remove), and a purpose the model
//     and the dialect give no wire value (as_prefix where purpose_prefixes prints a template for it,
//     changes_representation; remove);
//   - input_unsupported (Unsupported) for a part of a modality modalities.input does not list, and for
//     token ids where embedding.token_inputs is false (remove, removes_input);
//   - count_over_limit (OverLimit) for an input with more parts of a modality than embedding.max_parts, no
//     action;
//   - prompt_too_long for instructions over embedding.instructions.max_characters, field_unsupported where
//     it is 0 (remove);
//   - the request_fields and constraints that hold.
//
// The dialect's own rules (a fused input on a dialect that takes one part per input, several inputs on a
// one-input dialect, a title, instructions, tokens, truncation or normalization it has no field for) are
// the codec's: InputPartsUnrepresentable, InputsUnrepresentable, Unrep. It allocates nothing per input
// where an input has no issue.
func CheckEmbedding(dialectName string, r *neutral.EmbeddingRequest, opt EncodeOptions, d *Diagnosis) {
	f := newMediaChecker(opt, d, opt.For(dialectName))
	if f == nil || r == nil {
		return
	}
	sent := embeddingParameters(r)
	a := kindAttrs(opt, f.m, sent, r.Extra, false, r.Deferred, inputModalities(r), []string{"embedding"})
	f.begin(sent, a)
	Disputes(f.m, r.Model, "", opt, d)
	Access(f.m, a, d)
	m := f.m
	e := m.Embedding
	if e == nil {
		e = &catalog.Embedding{}
	}
	if e.MaxInputs != nil && len(r.Inputs) > *e.MaxInputs {
		f.overLimit("count_over_limit", "inputs", "embedding.max_inputs", nil, "%d inputs; %s embeds at most %d per request", len(r.Inputs), m.ID, *e.MaxInputs)
	}
	f.embeddingInputs(r, e)
	f.dimensions(r, e)
	if len(e.VectorTypes) > 0 {
		for i, t := range r.Types {
			if !contains(e.VectorTypes, string(t)) {
				p := "types[" + strconv.Itoa(i) + "]"
				f.issue(Unsupported, "value_unsupported", p, "embedding.vector_types", []Action{Remove(ImpactChangesOutputFormat, p)},
					"%s gives no %s vectors (it gives %s)", m.ID, t, strings.Join(e.VectorTypes, ", "))
			}
		}
	}
	if r.Packing != "" && len(e.Packings) > 0 && !contains(e.Packings, string(r.Packing)) {
		f.issue(Unsupported, "value_unsupported", "packing", "embedding.packings", []Action{Remove(ImpactChangesOutputFormat, "packing")},
			"%s does not write vectors as %s (a response encoder still writes them as its caller asked)", m.ID, r.Packing)
	}
	if t := e.Truncation; t != nil && r.Truncate != "" && len(t.Values) > 0 && !contains(t.Values, r.Truncate) {
		f.unsup("truncate", "embedding.truncation", ImpactRemovesSetting, "%s does not truncate %s (it takes %s)", m.ID, r.Truncate, strings.Join(t.Values, ", "))
	}
	if e.Normalized == "always" && r.Normalize != nil && !*r.Normalize {
		f.unsup("normalize", "embedding.normalized", ImpactChangesOutputFormat, "%s always normalizes its vectors", m.ID)
	}
	f.purpose(r, e)
	if in := e.Instructions; in != nil && in.MaxCharacters != nil && r.Instructions != "" {
		if *in.MaxCharacters == 0 {
			f.issue(Unsupported, "field_unsupported", "instructions", "embedding.instructions.max_characters",
				[]Action{Remove(ImpactChangesGenerationControl, "instructions")}, "%s takes no instructions", m.ID)
		} else if n := utf8.RuneCountInString(r.Instructions); n > *in.MaxCharacters {
			f.overLimit("prompt_too_long", "instructions", "embedding.instructions.max_characters", nil, "%d characters; %s takes at most %d", n, m.ID, *in.MaxCharacters)
		}
	}
	fs := map[string]mediaField{
		"dimensions":      {"dimensions", r.Dimensions != nil},
		"encoding_format": {"packing", r.Packing != ""},
		"embedding_types": {"types", len(r.Types) > 0},
		"input_type":      {"purpose", r.Purpose != ""},
		"task_type":       {"purpose", r.Purpose != ""},
		"truncate":        {"truncate", r.Truncate != ""},
		"normalize":       {"normalize", r.Normalize != nil},
		"instructions":    {"instructions", r.Instructions != ""},
		"user":            {"user", r.User != ""},
	}
	impacts := map[string]Impact{"dimensions": ImpactChangesOutputFormat, "packing": ImpactChangesOutputFormat, "types": ImpactChangesOutputFormat,
		"normalize": ImpactChangesOutputFormat, "instructions": ImpactChangesGenerationControl}
	n := len(d.Issues)
	f.fields(fs, r.Extra)
	f.retune(n, impacts)
	f.pairs(r, fs, impacts)
}

// embeddingParameters are the parameter values an embedding request's fields send, by catalog parameter
// key.
func embeddingParameters(r *neutral.EmbeddingRequest) map[string]string {
	p := map[string]string{"input_type": r.Purpose, "truncate": r.Truncate, "encoding_format": string(r.Packing)}
	if r.Dimensions != nil {
		p["dimensions"] = strconv.Itoa(*r.Dimensions)
	}
	return p
}

func embeddingAttrs(r *neutral.EmbeddingRequest, m *catalog.Model, opt EncodeOptions) catalog.Attrs {
	return kindAttrs(opt, m, embeddingParameters(r), r.Extra, false, r.Deferred, inputModalities(r), []string{"embedding"})
}

// The modalities of embedding input, as bits, in the order of modalityNames.
var modalityNames = [...]string{"text", "image", "audio", "video", "pdf"}

func modalityBit(p *neutral.Part) int {
	switch p.Type {
	case neutral.PartText:
		return 0
	case neutral.PartImage:
		return 1
	case neutral.PartAudio:
		return 2
	case neutral.PartVideo:
		return 3
	case neutral.PartDocument:
		if p.Media != nil && (p.Media.MIMEType == "application/pdf" || p.Media.MIMEType == "") {
			return 4
		}
	}
	return -1
}

// inputModalities are the modalities the request's inputs carry (token ids are text).
func inputModalities(r *neutral.EmbeddingRequest) []string {
	var bits uint8
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if len(in.Tokens) > 0 {
			bits |= 1
		}
		for j := range in.Parts {
			if b := modalityBit(&in.Parts[j]); b >= 0 {
				bits |= 1 << b
			}
		}
	}
	out := make([]string, 0, len(modalityNames))
	for b, name := range modalityNames {
		if bits&(1<<b) != 0 {
			out = append(out, name)
		}
	}
	return out
}

// embeddingInputs checks each input: its parts' modalities and counts, its tokens, its length.
func (f *mediaChecker) embeddingInputs(r *neutral.EmbeddingRequest, e *catalog.Embedding) {
	m := f.m
	var reads [len(modalityNames)]int8                 // 0 not asked yet, 1 reads or unknown, -1 does not read, 2 limited
	var limited [len(modalityNames)]catalog.Constraint // the constraint of a modality read 2
	tokensTaken := e.TokenInputs == nil || *e.TokenInputs
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if len(in.Tokens) > 0 && !tokensTaken {
			p := InputPath(i) + ".tokens"
			f.issue(Unsupported, "input_unsupported", p, "embedding.token_inputs", []Action{Remove(ImpactRemovesInput, p)}, "%s takes no token ids", m.ID)
		}
		var count [len(modalityNames)]int
		chars, bytes := 0, 0
		for j := range in.Parts {
			pt := &in.Parts[j]
			b := modalityBit(pt)
			if b < 0 {
				continue
			}
			count[b]++
			if pt.Type == neutral.PartText {
				chars += utf8.RuneCountInString(pt.Text)
				bytes += len(pt.Text)
			}
			if reads[b] == 0 {
				reads[b] = 1
				if ok, known := m.Reads(modalityNames[b]); known && !ok {
					reads[b] = -1
				} else if c, found := f.modalityConstraint(modalityNames[b]); found {
					// read in some operations only (Marengo: video and audio in the asynchronous job)
					reads[b], limited[b] = 2, c
				}
			}
			if reads[b] == 2 {
				f.modalityIssue(limited[b], InputPath(i)+".parts["+strconv.Itoa(j)+"]", modalityNames[b])
			}
			if reads[b] < 0 {
				p := InputPath(i) + ".parts[" + strconv.Itoa(j) + "]"
				f.issue(Unsupported, "input_unsupported", p, "modalities.input."+modalityNames[b], []Action{Remove(ImpactRemovesInput, p)},
					"%s does not embed %s", m.ID, modalityNames[b])
			}
		}
		for b, n := range count {
			if max, ok := e.MaxParts[modalityNames[b]]; ok && n > max {
				f.overLimit("count_over_limit", InputPath(i)+".parts", "embedding.max_parts."+modalityNames[b], nil,
					"%d %s parts in one input; %s takes at most %d", n, modalityNames[b], m.ID, max)
			}
		}
		switch {
		case e.MaxInputCharacters != nil && chars > *e.MaxInputCharacters:
			f.overLimit("prompt_too_long", InputPath(i), "embedding.max_input_characters", f.truncateActions(r, e),
				"%d characters; %s takes at most %d per input", chars, m.ID, *e.MaxInputCharacters)
		case e.MaxInputBytes != nil && bytes > *e.MaxInputBytes:
			f.overLimit("prompt_too_long", InputPath(i), "embedding.max_input_bytes", f.truncateActions(r, e),
				"%d bytes; %s takes at most %d per input", bytes, m.ID, *e.MaxInputBytes)
		}
	}
}

// truncateActions is set truncate to a side the model truncates from (its default where that is a side,
// else end, else start), where the request asks no truncation and the model lists one.
func (f *mediaChecker) truncateActions(r *neutral.EmbeddingRequest, e *catalog.Embedding) []Action {
	t := e.Truncation
	if t == nil || r.Truncate != "" && r.Truncate != "none" {
		return nil
	}
	side := ""
	switch {
	case (t.Default == "start" || t.Default == "end") && contains(t.Values, t.Default):
		side = t.Default
	case contains(t.Values, "end"):
		side = "end"
	case contains(t.Values, "start"):
		side = "start"
	default:
		return nil
	}
	a := Set("set", ImpactRemovesInput, "truncate", side)
	a.Reason = "the API cuts the input's " + side + " to the length it takes"
	return []Action{a}
}

// dimensions checks the dimensions asked for against the list or the range the model takes.
func (f *mediaChecker) dimensions(r *neutral.EmbeddingRequest, e *catalog.Embedding) {
	if r.Dimensions == nil {
		return
	}
	v, m := *r.Dimensions, f.m
	rm := Remove(ImpactChangesOutputFormat, "dimensions")
	switch {
	case e.Dimensions != nil && len(e.Dimensions.Values) > 0:
		if containsInt(e.Dimensions.Values, v) {
			return
		}
		acts := []Action{rm}
		next := 0
		for _, x := range e.Dimensions.Values {
			if x > v && (next == 0 || x < next) {
				next = x
			}
		}
		if next > 0 {
			acts = append(acts, Set("set", ImpactChangesOutputFormat, "dimensions", next))
		}
		f.issue(Unsupported, "value_unsupported", "dimensions", "embedding.dimensions", acts, "%s does not make %d-dimension vectors (it makes %s)",
			m.ID, v, intsText(e.Dimensions.Values))
	case e.DimensionsRange != nil:
		out, bound := outside(e.DimensionsRange, float64(v))
		if !out {
			return
		}
		acts := []Action{rm}
		if lo, _, ok := rangeBounds(e.DimensionsRange); ok && float64(v) < lo && bound != "" {
			acts = append(acts, Set("set", ImpactChangesOutputFormat, "dimensions", rawNumber(bound)))
		}
		f.issue(Unsupported, "value_unsupported", "dimensions", "embedding.dimensions_range", acts, "%s does not make %d-dimension vectors", m.ID, v)
	}
}

// purpose checks the purpose: a word the model or the dialect gives a wire value is taken; where neither
// states any, nothing is known.
func (f *mediaChecker) purpose(r *neutral.EmbeddingRequest, e *catalog.Embedding) {
	if r.Purpose == "" {
		return
	}
	m := f.m
	reg := catalog.Vocabulary()
	if len(e.Purposes) == 0 && len(reg.Dialects[m.Dialect].EmbeddingPurposeValues) == 0 {
		return
	}
	if _, ok := e.PurposeValue(reg, m.Dialect, r.Purpose); ok {
		return
	}
	var acts []Action
	for _, p := range e.PurposePrefixes {
		if p.Word == r.Purpose {
			if a, ok := asPrefix(r, p); ok {
				acts = append(acts, a)
			}
			break
		}
	}
	acts = append(acts, Remove(ImpactRemovesSetting, "purpose"))
	f.issue(Unsupported, "value_unsupported", "purpose", "embedding.purposes", acts, "%s takes no purpose %s", m.ID, r.Purpose)
}

// asPrefix is the action writing a purpose into each input as the text the publisher prints for it: the
// template with {content} the input's first text and {title} its title (then removed), and the purpose
// removed. It is not offered where an input has no text, or the template names a title an input lacks:
// what the publisher prints for that case is not known here.
func asPrefix(r *neutral.EmbeddingRequest, p catalog.PurposePrefix) (Action, bool) {
	usesTitle := strings.Contains(p.Template, "{title}")
	a := Action{Key: "as_prefix", Impact: ImpactChangesRepresentation, Reason: "the text " + p.Template + " the publisher prints for purpose " + p.Word,
		Edits: []Edit{{Path: "purpose", Op: OpRemove}}}
	for i := range r.Inputs {
		in := &r.Inputs[i]
		j := -1
		for k := range in.Parts {
			if in.Parts[k].Type == neutral.PartText {
				j = k
				break
			}
		}
		if j < 0 || usesTitle && in.Title == "" {
			return Action{}, false
		}
		text := strings.ReplaceAll(strings.ReplaceAll(p.Template, "{title}", in.Title), "{content}", in.Parts[j].Text)
		raw, _ := json.Marshal(text)
		base := InputPath(i)
		a.Edits = append(a.Edits, Edit{Path: base + ".parts[" + strconv.Itoa(j) + "].text", Op: OpSet, After: raw})
		if usesTitle {
			a.Edits = append(a.Edits, Edit{Path: base + ".title", Op: OpRemove})
		}
	}
	return a, true
}

// InputPartsUnrepresentable is the issue of a dialect that takes one part per input against an input of
// several (fused) parts, at inputs[i]: its action split makes the input one input per part (each with the
// input's title and extra), changes_output_count: one fused vector becomes one vector per part, which the
// caller chooses knowingly.
func InputPartsUnrepresentable(r *neutral.EmbeddingRequest, i int, format string, a ...any) Issue {
	p := InputPath(i)
	is := Unrep("input_parts_unrepresentable", p, ImpactChangesOutputCount, format, a...)
	in := r.Inputs[i]
	split := Action{Key: "split", Impact: ImpactChangesOutputCount, Reason: "one input per part: one vector per part, not one for them all",
		Edits: []Edit{{Path: p, Op: OpRemove}}}
	next := InputPath(i + 1)
	for _, part := range in.Parts {
		raw, err := json.Marshal(neutral.EmbeddingInput{Parts: []neutral.Part{part}, Title: in.Title, Extra: in.Extra})
		if err != nil {
			return is
		}
		split.Edits = append(split.Edits, Edit{Path: next, Op: OpInsert, After: raw})
	}
	is.Actions = []Action{split}
	return is
}

// InputsUnrepresentable is the issue of a dialect that embeds one input per request against a request of
// several: no action, neutral.SplitEmbeddings(req, 1) makes one request per input and Merge joins the
// answers.
func InputsUnrepresentable(format string, a ...any) Issue {
	return Issue{Code: "inputs_unrepresentable", Kind: Unrepresentable, Scope: ScopeDialect, Path: "inputs", Message: fmt.Sprintf(format, a...)}
}

// PackingJSONOnly states the packing rule of a dialect whose answers write vectors as JSON numbers only,
// with no field to choose: base64 asked for is unrepresentable; json asked for is what the dialect always
// answers in, written nowhere (a note, so that nothing reads as lost).
func PackingJSONOnly(d *Diagnosis, r *neutral.EmbeddingRequest, dialectName string) {
	switch r.Packing {
	case neutral.PackBase64:
		d.Add(Unrep("field_unrepresentable", "packing", ImpactChangesOutputFormat, "%s answers vectors as JSON numbers only, not base64", dialectName))
	case neutral.PackJSON:
		d.Note("packing_fixed", "packing", "%s answers vectors as JSON numbers, always: the packing is not written", dialectName)
	}
}

// modalityConstraint is a constraint on modalities.input.<modality> that applies to the request (its
// operation, its parameters): unavailable or unstated.
func (f *mediaChecker) modalityConstraint(modality string) (catalog.Constraint, bool) {
	target := "modalities.input." + modality
	for _, c := range f.applying {
		if c.Target == target && (c.Effect == "unavailable" || c.Effect == "unstated") {
			return c, true
		}
	}
	return catalog.Constraint{}, false
}

// modalityIssue reports a part of a modality a constraint makes unavailable (or leaves unstated) for the
// request, as that constraint says.
func (f *mediaChecker) modalityIssue(c catalog.Constraint, path, modality string) {
	src := FactSource(f.m, c.Target, c.Sources)
	if c.Effect == "unstated" {
		f.d.Add(Issue{Code: "fact_unstated", Kind: Undecided, Scope: ConstraintScope(c), Path: path, Source: src,
			Message: "the sources do not say whether " + modality + " input is taken here" + noteOf(c)})
		return
	}
	f.d.Add(Issue{Code: "input_unavailable", Kind: Unsupported, Scope: ConstraintScope(c), Path: path, Source: src,
		Message: modality + " input is not available here" + noteOf(c), Actions: []Action{Remove(ImpactRemovesInput, path)}})
}
