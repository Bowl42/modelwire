package wire

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Foreign reports, as issues of the dialect's scope, the data of a chat request only other dialects
// take, each with the action that removes it: the fields other dialects keep in Extra (codecs' private
// markers aside: no encoder writes another's), signatures, encrypted reasoning, citations, opaque blocks
// and built-in tool records whose Origin is another dialect, and tools defined, configured or constrained
// only in other dialects' shapes. own are the dialects whose data the encoder writes: its own, and the
// one it renders the body for. It changes nothing, and allocates nothing when there is nothing to report.
func Foreign(r *neutral.Request, d *Diagnosis, own ...string) {
	foreignExtra(d, "", r.Extra, own)
	foreignParts(d, "system", r.System, own)
	for i := range r.Messages {
		m := &r.Messages[i]
		if len(m.Extra) > 0 {
			foreignExtra(d, fmt.Sprintf("messages[%d]", i), m.Extra, own)
		}
		if needsForeign(m.Parts, own) {
			foreignParts(d, fmt.Sprintf("messages[%d].parts", i), m.Parts, own)
		}
	}
	for i, t := range r.Tools {
		if len(t.Extra) == 0 && t.Raw == nil && len(t.Config) == 0 && len(t.Grammar) == 0 {
			continue
		}
		path := fmt.Sprintf("tools[%d]", i)
		foreignExtra(d, path, t.Extra, own)
		if t.Raw != nil && !anyOwn(t.Raw, own) {
			d.Add(Unrep("foreign_tool", path, ImpactRemovesTool, "a tool of another API (%s)", joinKeys(t.Raw)))
			continue
		}
		if len(t.Config) > 0 && !anyOwn(t.Config, own) {
			if configRequired[t.Builtin] {
				d.Add(Unrep("foreign_tool", path, ImpactRemovesTool, "built-in tool %s has settings only for another API (%s), and cannot run without them", t.Builtin, joinKeys(t.Config)))
				continue
			}
			d.Add(Unrep("foreign_tool_config", path+".config", ImpactRemovesSetting, "the settings of built-in tool %s are for another API (%s)", t.Builtin, joinKeys(t.Config)))
		}
		if len(t.Grammar) > 0 && !anyOwn(t.Grammar, own) {
			d.Add(Unrep("foreign_tool_grammar", path+".grammar", ImpactRemovesSetting, "the grammar is for another API (%s); without it the tool takes any text", joinKeys(t.Grammar)))
		}
	}
}

func mine(d string, own []string) bool {
	for _, o := range own {
		if o != "" && o == d {
			return true
		}
	}
	return false
}

func anyOwn[V any](m map[string]V, own []string) bool {
	for d := range m {
		if mine(d, own) {
			return true
		}
	}
	return false
}

func joinKeys[V any](m map[string]V) string { return strings.Join(SortedKeys(m), ", ") }

// SortedKeys lists a map's keys in order.
func SortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// ForeignExtra reports the fields of other dialects than own in an Extra at path (empty: the request's).
func ForeignExtra(d *Diagnosis, path string, x neutral.Extra, own ...string) {
	foreignExtra(d, path, x, own)
}

func foreignExtra(d *Diagnosis, path string, x neutral.Extra, own []string) {
	if !foreignIn(x, own) {
		return
	}
	for _, dn := range SortedKeys(x) {
		if mine(dn, own) {
			continue
		}
		for _, k := range SortedKeys(x[dn]) {
			if !wirejson.Private(k) {
				p := fmt.Sprintf("extra[%s][%s]", dn, k)
				if path != "" {
					p = path + "." + p
				}
				d.Add(Unrep("foreign_field", p, ImpactRemovesMetadata, "%s is a field of %s", k, dn))
			}
		}
	}
}

// foreignIn reports whether an Extra holds a field of another dialect than own, private markers aside.
func foreignIn(x neutral.Extra, own []string) bool {
	for dn, fs := range x {
		if mine(dn, own) {
			continue
		}
		for k := range fs {
			if !wirejson.Private(k) {
				return true
			}
		}
	}
	return false
}

// needsForeign reports whether parts hold anything Foreign reports.
func needsForeign(ps []neutral.Part, own []string) bool {
	for _, p := range ps {
		if foreignIn(p.Extra, own) || len(p.Citations) > 0 && !mine(p.Origin, own) {
			return true
		}
		if p.Origin != "" && !mine(p.Origin, own) && (p.Type == neutral.PartOpaque || p.Type == neutral.PartServerToolCall ||
			p.Type == neutral.PartServerToolResult || p.Signature != "" || p.Reasoning != nil && p.Reasoning.Encrypted != "") {
			return true
		}
		if p.ToolResult != nil && needsForeign(p.ToolResult.Content, own) {
			return true
		}
	}
	return false
}

func foreignParts(d *Diagnosis, path string, ps []neutral.Part, own []string) {
	if !needsForeign(ps, own) {
		return
	}
	for j, p := range ps {
		if !needsForeign(ps[j:j+1], own) {
			continue
		}
		pp := fmt.Sprintf("%s[%d]", path, j)
		foreignExtra(d, pp, p.Extra, own)
		if p.ToolResult != nil {
			foreignParts(d, pp+".tool_result.content", p.ToolResult.Content, own)
		}
		if len(p.Citations) > 0 && !mine(p.Origin, own) {
			// a request carries citations back in the form of the API that made them only
			who := p.Origin
			if who == "" {
				who = "the caller"
			}
			d.Add(Unrep("foreign_citations", pp+".citations", ImpactRemovesMetadata, "citations go back only as the API that made them wrote them; these are %s's", who))
		}
		if p.Origin == "" || mine(p.Origin, own) {
			continue
		}
		switch p.Type {
		case neutral.PartOpaque:
			d.Add(Unrep("foreign_block", pp, ImpactRemovesHistory, "a content block of %s: no other API takes it", p.Origin))
			continue
		case neutral.PartServerToolCall, neutral.PartServerToolResult:
			d.Add(Unrep("foreign_tool_record", pp, ImpactRemovesHistory, "a record of a built-in tool %s ran: no other API takes it", p.Origin))
			continue
		}
		if p.Signature != "" {
			if p.Type == neutral.PartReasoning && (p.Reasoning == nil || p.Reasoning.Text == "" && p.Reasoning.Encrypted == "") {
				d.Add(Unrep("foreign_signature", pp, ImpactRemovesHistory, "reasoning %s showed only as a signature is valid only there", p.Origin))
				continue
			}
			d.Add(Unrep("foreign_signature", pp+".signature", ImpactRemovesHistory, "the signature %s gave the part is valid only there", p.Origin))
		}
		if p.Reasoning != nil && p.Reasoning.Encrypted != "" {
			if p.Reasoning.Text == "" {
				d.Add(Unrep("foreign_encrypted_reasoning", pp, ImpactRemovesHistory, "reasoning %s returned encrypted can be sent back only there", p.Origin))
				continue
			}
			d.Add(Unrep("foreign_encrypted_reasoning", pp+".reasoning.encrypted", ImpactRemovesHistory, "reasoning %s returned encrypted can be sent back only there", p.Origin))
		}
	}
}

// ForeignPart reports whether Foreign reports a part as a whole (its own path, an action removing it): a
// block, a built-in tool record, or reasoning shown only as a signature or encrypted, that only another
// dialect than own takes. A codec's check leaves such a part to Foreign.
func ForeignPart(p neutral.Part, own ...string) bool {
	if p.Origin == "" || mine(p.Origin, own) {
		return false
	}
	switch p.Type {
	case neutral.PartOpaque, neutral.PartServerToolCall, neutral.PartServerToolResult:
		return true
	}
	if p.Signature != "" && p.Type == neutral.PartReasoning && (p.Reasoning == nil || p.Reasoning.Text == "" && p.Reasoning.Encrypted == "") {
		return true
	}
	return p.Reasoning != nil && p.Reasoning.Encrypted != "" && p.Reasoning.Text == ""
}

// UnsentMedia reports, as issues of the dialect's scope, each field of a media item that is set but not
// among sent (JSON names: mime_type, filename, title, context, detail, citations, ...): what an encoder
// that writes only those has no place for. at is the path of the item holding the media (a part, an input:
// the fields are at at()+".media.<field>"; called only to report one: a check that finds nothing
// allocates nothing); what names the dialect's form of the item ("a Chat Completions image"). The media
// type of an item sent by URL or file id is not reported: the API reads it from the file it fetches.
func UnsentMedia(d *Diagnosis, at func() string, what string, m *neutral.Media, sent ...string) {
	unsentMedia(d, at, ".media.", what, m, sent)
}

// UnsentMediaAt is UnsentMedia for a media value that is itself the request's field (a transcription's
// audio): path is the media's own path, and the fields are at path()+".<field>".
func UnsentMediaAt(d *Diagnosis, path func() string, what string, m *neutral.Media, sent ...string) {
	unsentMedia(d, path, ".", what, m, sent)
}

func unsentMedia(d *Diagnosis, at func() string, sep, what string, m *neutral.Media, sent []string) {
	if m == nil || d == nil {
		return
	}
	v := reflect.ValueOf(m).Elem()
	t := v.Type()
	path := ""
	for i := 0; i < t.NumField(); i++ {
		if v.Field(i).IsZero() {
			continue
		}
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if contains(sent, name) || name == "mime_type" && m.Data == nil {
			continue // the type of media fetched by URL or file id the API reads from the file
		}
		if path == "" {
			path = at()
		}
		d.Add(Unrep("media_field_unrepresentable", path+sep+name, ImpactRemovesMetadata, "%s has no %s", what, strings.ReplaceAll(name, "_", " ")))
	}
}

// UnsentFields reports, as issues of the dialect's scope, each top-level field of a request (any kind:
// chat, image, video) set but not among takes (JSON names): what a dialect whose body has no field for
// them cannot carry. skip are fields left to other checks (the conversation, Extra, thinking, features).
func UnsentFields(d *Diagnosis, dialectName string, r any, takes []string, skip ...string) {
	if d == nil {
		return
	}
	v := reflect.Indirect(reflect.ValueOf(r))
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" || v.Field(i).IsZero() || contains(takes, name) || contains(skip, name) {
			continue
		}
		d.Add(Unrep("field_unrepresentable", name, ImpactRemovesSetting, "%s has no field for it", dialectName))
	}
}

// ChatSkip are the fields of a chat request UnsentFields leaves to other checks: the conversation (model,
// system, messages), Extra (Foreign), thinking (EncodeThinking) and features (FeatureHeaders).
var ChatSkip = []string{"model", "system", "messages", "extra", "thinking", "features"}

// RoleAs reports, as an issue of the dialect's scope, a media input at path that goes in a wire field
// that reads back as another role (an API whose one list of images is the images to edit takes a
// reference image there); the action gives the input the role the field holds.
func RoleAs(d *Diagnosis, path string, in neutral.MediaInput, as neutral.MediaRole, field string) {
	if in.Role != as {
		d.Add(Issue{Code: "input_role_unrepresentable", Kind: Unrepresentable, Scope: ScopeDialect, Path: path + ".role",
			Message: fmt.Sprintf("%s holds %s inputs; this is a %s input", field, as, in.Role),
			Actions: []Action{Set("as_"+string(as), ImpactChangesRepresentation, path+".role", as)}})
	}
}

// AsAsked notes a setting an encoder leaves out because the API does as asked anyway (answers with URLs
// where URLs were asked for, makes the one image that was asked for).
func AsAsked(d *Diagnosis, path, why string) {
	d.Note("as_asked", path, "%s; it is not sent", why)
}

// JoinTexts reports text parts (texts: their indexes in ps; at: the path of part j) that a field holding
// one text (what) takes joined with sep, as an issue of the dialect's scope: joining changes how the
// request is represented. Its action makes the request say what is sent: the first part gets the text of
// all, the others go. Every codec reports joined texts so.
func JoinTexts(d *Diagnosis, at func(j int) string, ps []neutral.Part, texts []int, sep, what string) {
	if len(texts) < 2 || d == nil {
		return
	}
	var all []string
	edits := []Edit{{}}
	for _, j := range texts {
		all = append(all, ps[j].Text)
		if j != texts[0] {
			edits = append(edits, Edit{Path: at(j), Op: OpRemove})
		}
	}
	first := at(texts[0])
	raw, _ := json.Marshal(strings.Join(all, sep))
	edits[0] = Edit{Path: first + ".text", Op: OpSet, After: raw}
	d.Add(Issue{Code: "text_joined", Kind: Unrepresentable, Scope: ScopeDialect, Path: at(texts[1]),
		Message: fmt.Sprintf("%s is one text; the texts of %d parts go joined, as that of %s", what, len(texts), first),
		Actions: []Action{{Key: "join", Impact: ImpactChangesRepresentation, Edits: edits,
			Reason: "the first part takes the text of all, the others go"}}})
}

// EmbeddingForeign reports the fields of other dialects than own an embedding request carries in its
// Extra, its inputs' and their parts': what a codec of own writes nothing of. It allocates nothing for a
// request with none.
func EmbeddingForeign(d *Diagnosis, r *neutral.EmbeddingRequest, own ...string) {
	foreignExtra(d, "", r.Extra, own)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if foreignIn(in.Extra, own) {
			foreignExtra(d, InputPath(i), in.Extra, own)
		}
		for j := range in.Parts {
			if x := in.Parts[j].Extra; foreignIn(x, own) {
				foreignExtra(d, fmt.Sprintf("%s.parts[%d]", InputPath(i), j), x, own)
			}
		}
	}
}
