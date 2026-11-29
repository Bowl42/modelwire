package chat

import (
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Reasoning on OpenAI-compatible Chat Completions APIs (OpenAI's own has none):
//   - reasoning_content, a string beside content (DeepSeek, Moonshot, Zhipu);
//   - reasoning, a string, and reasoning_details, a list of typed blocks (OpenRouter): reasoning.text
//     (text, signature), reasoning.summary (summary) and reasoning.encrypted (data), each with id,
//     format and index. reasoning then repeats the text of the details, so only the details are read.
//
// Each becomes a reasoning part of this origin that keeps the field it came in ("@field") and, for a
// detail, the detail's other fields ("@detail"), or the whole detail when its type is unknown ("@raw").

const (
	fieldReasoningContent = "reasoning_content"
	fieldReasoning        = "reasoning"
	fieldDetails          = "reasoning_details"
)

const (
	detailText      = "reasoning.text"
	detailSummary   = "reasoning.summary"
	detailEncrypted = "reasoning.encrypted"
)

// takeString removes a field when it is a non-empty string.
func takeString(o wirejson.Object, name string) (string, bool) {
	var s string
	if raw, ok := o[name]; !ok || json.Unmarshal(raw, &s) != nil || s == "" {
		return "", false
	}
	delete(o, name)
	return s, true
}

func reasoningPart(field string) neutral.Part {
	p := neutral.Part{Type: neutral.PartReasoning, Origin: Name, Reasoning: &neutral.Reasoning{}}
	p.Extra.Set(Name, "@field", mustJSON(field))
	return p
}

// takeReasoning removes a message's reasoning fields and returns them as parts: the details when there
// are any, else reasoning_content, else reasoning. Fields not read stay in the object.
func takeReasoning(o wirejson.Object) ([]neutral.Part, error) {
	var out []neutral.Part
	if raw, ok := o[fieldDetails]; ok {
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
			delete(o, fieldDetails)
			for _, d := range list {
				out = append(out, decodeDetail(d))
			}
			return out, nil
		}
	}
	for _, f := range []string{fieldReasoningContent, fieldReasoning} {
		if s, ok := takeString(o, f); ok {
			p := reasoningPart(f)
			p.Reasoning.Text = s
			return []neutral.Part{p}, nil
		}
	}
	return nil, nil
}

// decodeDetail reads one reasoning_details block.
func decodeDetail(raw json.RawMessage) neutral.Part {
	p := reasoningPart(fieldDetails)
	o, err := wirejson.Parse(raw)
	if err != nil {
		p.Extra.Set(Name, "@raw", append(json.RawMessage(nil), raw...))
		return p
	}
	var typ string
	_ = json.Unmarshal(o["type"], &typ)
	switch typ {
	case detailText:
		p.Reasoning.Text, _ = takeString(o, "text")
		p.Signature, _ = takeString(o, "signature")
	case detailSummary:
		p.Reasoning.Text, _ = takeString(o, "summary")
		p.Reasoning.Summary = true
	case detailEncrypted:
		p.Reasoning.Encrypted, _ = takeString(o, "data")
	default:
		p.Extra.Set(Name, "@raw", append(json.RawMessage(nil), raw...))
		return p
	}
	p.Extra.Set(Name, "@detail", mustJSON(map[string]json.RawMessage(o)))
	return p
}

// detailType is the reasoning_details type a part is sent as.
func detailType(p neutral.Part, meta map[string]json.RawMessage) string {
	var typ string
	if json.Unmarshal(meta["type"], &typ) == nil && typ != "" {
		return typ
	}
	switch {
	case p.Reasoning != nil && p.Reasoning.Encrypted != "":
		return detailEncrypted
	case p.Reasoning != nil && p.Reasoning.Summary:
		return detailSummary
	}
	return detailText
}

// detailMeta is the kept fields of a detail of this origin; nil for other parts.
func detailMeta(p neutral.Part) map[string]json.RawMessage {
	if p.Origin != Name {
		return nil
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(mark(p.Extra, "@detail"), &m)
	return m
}

// encodeDetail renders a reasoning part as a reasoning_details block.
func encodeDetail(p neutral.Part) json.RawMessage {
	if raw := mark(p.Extra, "@raw"); raw != nil && p.Origin == Name {
		return raw
	}
	meta := detailMeta(p)
	r := p.Reasoning
	if r == nil {
		r = &neutral.Reasoning{}
	}
	var b wirejson.Builder
	typ := detailType(p, meta)
	b.Set("type", typ)
	switch typ {
	case detailSummary:
		b.Set("summary", r.Text)
	case detailEncrypted:
		b.Set("data", r.Encrypted)
	default:
		b.Set("text", r.Text)
		if p.Signature != "" && p.Origin == Name {
			b.Set("signature", p.Signature)
		}
	}
	b.Merge(meta)
	return b.Bytes()
}

// reasoningOut collects reasoning parts for an assistant message's fields.
type reasoningOut struct {
	strings map[string]string
	order   []string
	details []json.RawMessage
}

// reasoningField is the field a reasoning part goes in: force when set; else the field it came in, for
// this origin's parts, else to (the model's); empty: none.
func reasoningField(p neutral.Part, to, force string) string {
	field := force
	if field == "" && p.Origin == Name {
		_ = json.Unmarshal(mark(p.Extra, "@field"), &field)
	}
	if field == "" {
		field = to
	}
	return field
}

// add sends a reasoning part to its field (reasoningField), leaving out what the field cannot carry
// (checkReasoning reports it).
func (o *reasoningOut) add(p neutral.Part, to, force string) {
	field := reasoningField(p, to, force)
	if field == "" {
		return
	}
	r := p.Reasoning
	if r == nil {
		r = &neutral.Reasoning{}
	}
	if p.Origin != Name && p.Origin != "" && r.Encrypted != "" {
		return
	}
	if field == fieldDetails {
		o.details = append(o.details, encodeDetail(p))
		return
	}
	if p.Origin == Name && mark(p.Extra, "@raw") != nil && (r.Text == "" && r.Encrypted == "") {
		return
	}
	if r.Encrypted != "" || r.Text == "" {
		return
	}
	if o.strings == nil {
		o.strings = map[string]string{}
	}
	if _, ok := o.strings[field]; !ok {
		o.order = append(o.order, field)
	}
	o.strings[field] += r.Text
}

// checkReasoning reports what the reasoning parts of an assistant message (or a response's parts) lose
// in the fields add sends them to: a part no field takes, encrypted reasoning or a signature a field has
// no place for, a summary flag, and texts joined in one field. at names part j. request: a request's
// parts, whose data only another dialect takes (signatures, encrypted reasoning of other origins than
// own) wire.Foreign reports.
func checkReasoning(d *wire.Diagnosis, at func(j int) string, ps []neutral.Part, to, force string, request bool, own ...string) {
	type joined struct {
		first int
		text  string
		more  []int
	}
	var fields map[string]*joined
	var order []string
	for j := range ps {
		p := &ps[j]
		if p.Type != neutral.PartReasoning || request && wire.ForeignPart(*p, own...) {
			continue
		}
		field := reasoningField(*p, to, force)
		if field == "" {
			d.Add(wire.Unrep("part_reasoning", at(j), wire.ImpactRemovesHistory, "the API takes no reasoning back (the catalog names no field for it)"))
			continue
		}
		var text, enc string
		if p.Reasoning != nil {
			text, enc = p.Reasoning.Text, p.Reasoning.Encrypted
		}
		sig := p.Signature
		other := p.Origin != Name && p.Origin != ""
		if other && request && !mine(p.Origin, own) {
			sig, enc = "", "" // wire.Foreign reports them
		}
		if other {
			if enc != "" {
				d.Add(wire.Unrep("encrypted_reasoning", at(j), wire.ImpactRemovesHistory, "encrypted reasoning of another API (%s) goes back only there", p.Origin))
				continue
			}
			if sig != "" {
				d.Add(signatureLost(at(j), "the reasoning signature of another API (%s) is valid only there", p.Origin))
				sig = ""
			}
		}
		if field == fieldDetails {
			if sig != "" && p.Origin == "" {
				d.Add(signatureLost(at(j), "a reasoning_details block carries the signature of this API's reasoning only"))
			}
			continue
		}
		if p.Origin == Name && mark(p.Extra, "@raw") != nil && text == "" && enc == "" {
			d.Add(wire.Unrep("part_reasoning", at(j), wire.ImpactRemovesHistory, "a reasoning_details block of a type this package does not know has no text for %s", field))
			continue
		}
		if enc != "" {
			d.Add(wire.Unrep("encrypted_reasoning", at(j), wire.ImpactRemovesHistory, "%s takes reasoning as text; this reasoning is encrypted", field))
			continue
		}
		if text == "" {
			switch {
			case sig != "":
				d.Add(wire.Unrep("signature", at(j), wire.ImpactRemovesHistory, "%s takes reasoning as text; this reasoning is shown only as a signature", field))
			case request:
				d.Add(wire.Unrep("part_reasoning", at(j), wire.ImpactRemovesHistory, "the reasoning part has no text for %s", field))
			}
			continue
		}
		if sig != "" {
			d.Add(signatureLost(at(j), "%s takes reasoning as text, without a signature", field))
		}
		if fields == nil {
			fields = map[string]*joined{}
		}
		if f, ok := fields[field]; ok {
			f.text += text
			f.more = append(f.more, j)
		} else {
			fields[field] = &joined{first: j, text: text}
			order = append(order, field)
		}
		if p.Reasoning.Summary {
			p := at(j) + ".reasoning.summary"
			d.Add(wire.Unrep("reasoning_summary", p, wire.ImpactChangesRepresentation, "%s does not say a reasoning text is a summary", field))
		}
	}
	for _, field := range order {
		f := fields[field]
		if len(f.more) == 0 {
			continue
		}
		first := at(f.first)
		raw, _ := json.Marshal(f.text)
		edits := []wire.Edit{{Path: first + ".reasoning.text", Op: wire.OpSet, After: raw}}
		for _, j := range f.more {
			edits = append(edits, wire.Edit{Path: at(j), Op: wire.OpRemove})
		}
		d.Add(wire.Issue{Code: "reasoning_joined", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at(f.more[0]),
			Message: fmt.Sprintf("%s holds one reasoning text; the reasoning of %d parts goes joined, as that of %s", field, len(f.more)+1, first),
			Actions: []wire.Action{{Key: "join", Impact: wire.ImpactChangesRepresentation, Edits: edits,
				Reason: "the first part takes the text of all, the others go"}}})
	}
}

// signatureLost: a part's signature has no place; the action removes it.
func signatureLost(path, format string, a ...any) wire.Issue {
	return wire.Issue{Code: "signature", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path, Message: fmt.Sprintf(format, a...),
		Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, path+".signature")}}
}

// mine reports whether a dialect is among own.
func mine(d string, own []string) bool {
	for _, o := range own {
		if o != "" && o == d {
			return true
		}
	}
	return false
}

// set writes the collected fields.
func (o *reasoningOut) set(b *wirejson.Builder) {
	for _, f := range o.order {
		b.Set(f, o.strings[f])
	}
	if len(o.details) > 0 {
		b.Set(fieldDetails, o.details)
	}
}

// reasoningFields are the fields ResponseOptions.ReasoningField may name.
var reasoningFields = map[string]bool{fieldReasoningContent: true, fieldReasoning: true, fieldDetails: true}

// forcedField is the reasoning field a response encoder writes every reasoning part in (opt.ReasoningField),
// or an error for a field Chat Completions has no reasoning in.
func forcedField(field string) (string, error) {
	if field != "" && !reasoningFields[field] {
		return "", fmt.Errorf("%s: no reasoning field %q (reasoning_content, reasoning, reasoning_details)", Name, field)
	}
	return field, nil
}

// replayField is the assistant-message field the catalog says the API carries reasoning in, and reads
// it back from (thinking.replay.field of the model viewed for this dialect); empty without a catalog
// model or that fact.
func replayField(m *catalog.Model) string {
	if m == nil || m.Thinking == nil || m.Thinking.Replay == nil {
		return ""
	}
	return m.Thinking.Replay.Field
}
