package wire

import (
	"encoding/json"
	"fmt"
)

// The library diagnoses, the caller decides, the library applies. A codec's encoding and the catalog
// checker report Issues (what keeps a request from being sent as it is to a target, each with the actions
// that would resolve it) and Notes (how a request is translated); they never change a request. Package
// dialect binds the issues to a snapshot of the request (Check), applies the actions the caller chooses
// (Checked.Apply), and refuses to render a request that still has an issue of the dialect's own
// (NewRequest).

// Kind is what is wrong.
type Kind uint8

const (
	// Unrepresentable: the target's wire format has no place for it (data only another dialect takes, a
	// part type it has no block for, a setting it has no field for).
	Unrepresentable Kind = iota + 1
	// Unsupported: the catalog states the model, endpoint or account does not take it (or the caller
	// learned so: Scope caller).
	Unsupported
	// OverLimit: the catalog states a limit the value exceeds.
	OverLimit
	// Required: a value the target requires is missing (Scope dialect: the wire schema requires it; model:
	// the catalog does).
	Required
	// Invalid: the request is malformed or inconsistent in itself (a reference to nothing, two settings
	// that exclude each other).
	Invalid
	// Restricted: only some accounts may use it (Status says whether the account given satisfies that).
	Restricted
	// Undecided: whether it holds is not known: the catalog's facts conflict, or a boundary's side is
	// unstated.
	Undecided
	// Differs: the target takes the request as it is, but gives it another meaning than the one it was
	// written with: a field the request leaves out has another default on the target than in the
	// request's source context (dialect.WithSourceDefaults). The action sets the source's meaning.
	Differs
)

func (k Kind) String() string {
	switch k {
	case Unrepresentable:
		return "unrepresentable"
	case Unsupported:
		return "unsupported"
	case OverLimit:
		return "over_limit"
	case Required:
		return "required"
	case Invalid:
		return "invalid"
	case Restricted:
		return "restricted"
	case Undecided:
		return "undecided"
	case Differs:
		return "differs"
	}
	return "unknown"
}

// Scope is whose rule an issue applies: the dialect's wire schema, the model's facts, the endpoint's,
// the account's, or what the caller states (WithCapabilities, an overlay), apart from published facts.
type Scope uint8

const (
	ScopeDialect Scope = iota + 1
	ScopeModel
	ScopeEndpoint
	ScopeAccount
	ScopeCaller
)

func (s Scope) String() string {
	switch s {
	case ScopeDialect:
		return "dialect"
	case ScopeModel:
		return "model"
	case ScopeEndpoint:
		return "endpoint"
	case ScopeAccount:
		return "account"
	case ScopeCaller:
		return "caller"
	}
	return "unknown"
}

// Status is whether a Restricted issue's condition holds for the account given.
type Status uint8

const (
	StatusUnknown Status = iota
	StatusSatisfied
	StatusUnsatisfied
)

// Impact says, in words a policy keys on, what taking an action does to the request.
type Impact string

const (
	// ImpactRemovesInput: input the model was to read is removed (a media part, a message, a document).
	ImpactRemovesInput Impact = "removes_input"
	// ImpactRemovesHistory: part of the conversation's history is removed (a past reasoning block, a
	// record of a tool another API ran, a signature).
	ImpactRemovesHistory Impact = "removes_history"
	// ImpactRemovesSetting: a setting is removed; the default applies (a sampling field, a service mode).
	ImpactRemovesSetting Impact = "removes_setting"
	// ImpactChangesGenerationControl: how the model generates changes (thinking, output format, tool
	// choice).
	ImpactChangesGenerationControl Impact = "changes_generation_control"
	// ImpactRemovesTool: a tool the model could call is removed.
	ImpactRemovesTool Impact = "removes_tool"
	// ImpactChangesToolIdentity: a tool's name or a call's id changes (every reference with it).
	ImpactChangesToolIdentity Impact = "changes_tool_identity"
	// ImpactInsertsLimit: a limit or budget the request did not set is set.
	ImpactInsertsLimit Impact = "inserts_limit"
	// ImpactChangesRepresentation: the same content is carried in another form (a refusal as text).
	ImpactChangesRepresentation Impact = "changes_representation"
	// ImpactRemovesMetadata: data that does not reach the model is removed (metadata, a cache breakpoint,
	// another API's private fields).
	ImpactRemovesMetadata Impact = "removes_metadata"
	// ImpactChangesOutputFormat: the format of what comes back changes (an audio format, sample rate or
	// bitrate; a transcript's representation; a vector's dimensions, type or packing).
	ImpactChangesOutputFormat Impact = "changes_output_format"
	// ImpactChangesOutputCount: how many results come back changes (one fused embedding of a
	// multi-part input becomes one embedding per part).
	ImpactChangesOutputCount Impact = "changes_output_count"
)

// Op is what an edit does.
type Op uint8

const (
	// OpRemove removes the value at the path: a member is unset, an element leaves its list, a key its map.
	OpRemove Op = iota + 1
	// OpSet sets the value at the path to After.
	OpSet
	// OpInsert inserts After into a list before the element the path names in the request as checked
	// (list[k]; k the list's length: at its end). Inserts before one element go in the order given.
	OpInsert
)

func (o Op) String() string {
	switch o {
	case OpSet:
		return "set"
	case OpInsert:
		return "insert"
	}
	return "remove"
}

// Edit is one change of a request, at a path of the request as checked (its JSON names; [i] an element
// of a list, [key] a key of a map).
type Edit struct {
	Path string
	Op   Op
	// Before is the value at Path in the request checked (nil where it has none); package dialect fills
	// it in.
	Before any
	// After is the value OpSet sets or OpInsert inserts, as JSON.
	After json.RawMessage
}

// Action is one way to resolve an issue: its edits are applied together or not at all.
type Action struct {
	// ID names the action among those of the check that offered it (package dialect sets it: Code@Path:Key):
	// Checked.Apply takes it.
	ID string
	// Key names the action within its issue: remove, clamp, set, set_default, lower, set_limit, as_text,
	// keep_first (a list cut to its first element), as_prefix (a setting written into the input as the
	// text the publisher prints for it), split (one input made several), ...
	Key    string
	Impact Impact
	// Reason says, where it is not plain, why the action resolves the issue (the value set, where it
	// comes from).
	Reason string
	Edits  []Edit

	// report is the check that offered the action (package dialect binds it: Bind); an action of no
	// check, or of another, is applied by none
	report any
}

// Bind binds an action to the check (report) that offered it.
func Bind(a Action, report any) Action {
	a.report = report
	return a
}

// BoundTo is the check an action is bound to; nil for none.
func BoundTo(a Action) any { return a.report }

// Source is the fact behind an issue: the catalog model id and the path of the fact (capability paths:
// request_fields.temperature, modalities.input.image, thinking.levels.high), and a reference to where it
// is stated (the catalog's source, or RefCaller, RefOverlay for what the caller states).
type Source struct {
	Model string
	Fact  string
	Ref   string
}

// The Source.Ref of an issue of ScopeCaller: what WithCapabilities said, or the model's overlay
// (catalog.Catalog.WithOverlay). Neither is a catalog source key.
const (
	RefCaller  = "caller"
	RefOverlay = "overlay"
)

// Issue is something that keeps a request from being sent as it is to a target.
type Issue struct {
	// Code is a stable machine name of the issue (policy keys on it, never on Message).
	Code    string
	Kind    Kind
	Scope   Scope
	Path    string
	Message string
	Source  Source
	// Status is, for a Restricted issue, whether the account given satisfies the condition.
	Status Status
	// Actions are the alternative ways to resolve it; none where the library knows none.
	Actions []Action
}

func (i Issue) String() string { return i.Path + ": " + i.Message }

// Note says how a request is translated where that is not plain (a level the model runs as another, a
// mode sent as fields, a feature sent as a header): nothing is wrong, nothing changes.
type Note struct {
	Code    string
	Path    string
	Message string
}

// Diagnosis collects what a codec and the checker report about a request. A nil Diagnosis takes nothing
// (codec tests that do not look).
type Diagnosis struct {
	Issues []Issue
	Notes  []Note
	// Check: the request is being checked (dialect.Check): issues of the model's, the endpoint's and the
	// account's scope are reported too, and the encoding's bytes are not used. Otherwise it is being
	// rendered (NewRequest), which reports the issues of the dialect's scope and translation notes only.
	Check bool
}

// Add reports an issue.
func (d *Diagnosis) Add(i Issue) {
	if d != nil {
		d.Issues = append(d.Issues, i)
	}
}

// Note reports a translation note.
func (d *Diagnosis) Note(code, path, format string, a ...any) {
	if d != nil {
		d.Notes = append(d.Notes, Note{Code: code, Path: path, Message: fmt.Sprintf(format, a...)})
	}
}

// Checking reports whether issues of the model's, endpoint's and account's scope are asked for.
func (d *Diagnosis) Checking() bool { return d != nil && d.Check }

// Remove is an action removing the value at path.
func Remove(impact Impact, path string) Action {
	return Action{Key: "remove", Impact: impact, Edits: []Edit{{Path: path, Op: OpRemove}}}
}

// Set is an action setting the value at path to v (marshalled).
func Set(key string, impact Impact, path string, v any) Action {
	raw, ok := v.(json.RawMessage)
	if !ok {
		raw, _ = json.Marshal(v)
	}
	return Action{Key: key, Impact: impact, Edits: []Edit{{Path: path, Op: OpSet, After: raw}}}
}

// Unrep is an issue of the dialect's wire format: it has no place for the value at path, which can only
// be removed.
func Unrep(code, path string, impact Impact, format string, a ...any) Issue {
	return Issue{Code: code, Kind: Unrepresentable, Scope: ScopeDialect, Path: path, Message: fmt.Sprintf(format, a...),
		Actions: []Action{Remove(impact, path)}}
}

// Unsup is an issue of the catalog's facts: the model (m, viewed for a dialect) does not take the value
// at path, the fact being fact (a capability path); remove is the action.
func Unsup(code, path string, impact Impact, model, fact string, format string, a ...any) Issue {
	return Issue{Code: code, Kind: Unsupported, Scope: ScopeModel, Path: path, Message: fmt.Sprintf(format, a...),
		Source: Source{Model: model, Fact: fact}, Actions: []Action{Remove(impact, path)}}
}

// Merge adds what another diagnosis holds, every path under prefix (request. for the chat request inside a
// token count).
func (d *Diagnosis) Merge(prefix string, o *Diagnosis) {
	if d == nil || o == nil {
		return
	}
	for _, i := range o.Issues {
		i.Path = prefix + i.Path
		for a := range i.Actions {
			es := make([]Edit, len(i.Actions[a].Edits))
			for e, x := range i.Actions[a].Edits {
				x.Path = prefix + x.Path
				es[e] = x
			}
			i.Actions[a].Edits = es
		}
		d.Issues = append(d.Issues, i)
	}
	for _, n := range o.Notes {
		n.Path = prefix + n.Path
		d.Notes = append(d.Notes, n)
	}
}
