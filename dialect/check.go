package dialect

import (
	"fmt"
	"slices"
	"sort"
	"strconv"

	"github.com/Bowl42/modelwire/internal/wire"
)

// Checking a request against a target: the library diagnoses, the caller decides, the library applies.
//
//	snap := dialect.NewSnapshot(req)                       // once per request
//	checked, err := api.Check(snap, dialect.WithModel(m))  // per candidate target
//	fixed, err := checked.Apply(actions...)                // the actions the caller chose
//	httpReq, notes, err := api.NewRequest(ctx, fixed, dialect.WithModel(m), dialect.WithBaseURL(u))
//
// Check never changes the request and encodes nothing. Its issues come in two sets: Encoding, the
// dialect's own rules (what its wire format cannot carry, requires, or cannot read), which NewRequest
// enforces; and Compatibility, what the catalog's facts about the model, endpoint and account (and the
// caller's capabilities) say, which NewRequest does not enforce: whether to send a request the catalog
// says the target does not take as asked is the caller's decision. An issue offers the actions that
// would resolve it, as data; Apply makes exactly the actions chosen, on a copy.

// Snapshot is a request as checked: Check reads it for every candidate target, and Apply makes its fixed
// copies from it, without copying or walking more of it than an issue names. It holds the request given,
// not a copy: neither Check nor Apply changes it, and the caller must not while the snapshot is in use.
// It is not tied to a dialect.
type Snapshot[Req any] struct {
	req *Req
}

// NewSnapshot takes a request to check; nil is an error at Check.
func NewSnapshot[Req any](req *Req) *Snapshot[Req] { return &Snapshot[Req]{req: req} }

// Request is the request the snapshot holds (not to be changed).
func (s *Snapshot[Req]) Request() *Req { return s.req }

// Checked is what Check found of a snapshot for one target: the issues, each with the actions that would
// resolve it, and the notes. It is bound to the snapshot and the target it was made for: Apply takes the
// IDs of its own actions only.
type Checked[Req any] struct {
	// Encoding are the issues of the dialect's scope: what its wire format has no place for
	// (Unrepresentable), requires and the request lacks (Required), or cannot read as one request
	// (Invalid). NewRequest renders no request with any.
	Encoding []Issue
	// Compatibility are the issues of the catalog's facts about the model, the endpoint and the account
	// (Unsupported, OverLimit, Required, Invalid, Restricted, Undecided), of what the caller states
	// (Scope caller: Source.Ref RefCaller for WithCapabilities, RefOverlay for the model's overlay), and of a meaning the target gives the request
	// that differs from the one it was written with (Differs: a default of the source context,
	// WithSourceDefaults). NewRequest does not enforce them.
	Compatibility []Issue
	// Notes say how the request is translated where that is not plain; nothing is wrong.
	Notes []Note

	api     string
	snap    *Snapshot[Req]
	actions map[string]Action
	// order is each action's place in the report (issues in order, an issue's actions in order)
	order map[string]int
}

// OK reports whether the request can be sent as it is, as far as the library knows: no issue of either
// set.
func (c *Checked[Req]) OK() bool { return len(c.Encoding) == 0 && len(c.Compatibility) == 0 }

// Encodable reports whether NewRequest renders the request as it is: no issue of the dialect's scope.
func (c *Checked[Req]) Encodable() bool { return len(c.Encoding) == 0 }

// Issues lists every issue: Encoding's, then Compatibility's.
func (c *Checked[Req]) Issues() []Issue {
	return append(append(make([]Issue, 0, len(c.Encoding)+len(c.Compatibility)), c.Encoding...), c.Compatibility...)
}

// Snapshot is the snapshot checked.
func (c *Checked[Req]) Snapshot() *Snapshot[Req] { return c.snap }

// Check diagnoses a request for this API and target (WithModel, WithCapabilities, WithAccount, ...)
// without encoding it and without changing it. It reads the snapshot as it is: checking it for several
// candidate targets copies nothing of it. With WithSourceDefaults it also compares what the fields the
// request leaves out mean where it was written with what they mean on the target. An error is a request the
// API cannot check (none given; a model the API does not serve).
func (a *API[Req, Resp, E]) Check(s *Snapshot[Req], opts ...CheckOption) (*Checked[Req], error) {
	if s == nil || s.req == nil {
		return nil, fmt.Errorf("%s: no request", a.info.name)
	}
	var c encodeConfig
	for _, o := range opts {
		o.applyCheck(&c)
	}
	if err := a.view(&c); err != nil {
		return nil, err
	}
	d := wire.Diagnosis{Check: true}
	a.codec.CheckRequest(s.req, c.enc, &d)
	namespaceIssues(a.codec, s.req, &d)
	videoIssues(a.codec, s.req, &d)
	if c.src != nil {
		if err := a.compareDefaults(s.req, &c, &d); err != nil {
			return nil, err
		}
	}
	out := &Checked[Req]{api: a.info.name, snap: s, Notes: d.Notes}
	if len(d.Issues) == 0 {
		return out, nil
	}
	out.actions, out.order = map[string]Action{}, map[string]int{}
	for _, is := range d.Issues {
		if is.Scope != wire.ScopeDialect && is.Source.Fact != "" {
			if ref := c.statedBy(is.Source.Fact); ref != "" {
				is.Scope, is.Source.Ref = wire.ScopeCaller, ref
			}
		}
		is.Actions = out.bind(is)
		if is.Scope == wire.ScopeDialect {
			out.Encoding = append(out.Encoding, is)
		} else {
			out.Compatibility = append(out.Compatibility, is)
		}
	}
	return out, nil
}

// bind gives an issue's actions their IDs (Code@Path:Key, numbered where two would share one), binds them
// to this check (Apply takes actions of no other), and gives their edits the values they change, as
// copies the caller may keep.
func (c *Checked[Req]) bind(is Issue) []Action {
	if len(is.Actions) == 0 {
		return nil
	}
	out := make([]Action, len(is.Actions))
	for i, x := range is.Actions {
		x.ID = is.Code + "@" + is.Path + ":" + x.Key
		for n := 2; ; n++ {
			old, taken := c.actions[x.ID]
			if !taken || wire.SameEdits(old.Edits, x.Edits) {
				break
			}
			x.ID = is.Code + "@" + is.Path + ":" + x.Key + "#" + strconv.Itoa(n)
		}
		es := make([]Edit, len(x.Edits))
		for j, e := range x.Edits {
			if v, ok := wire.ValueAt(c.snap.req, e.Path); ok {
				e.Before = v
			}
			es[j] = e
		}
		x.Edits = es
		x = wire.Bind(x, c)
		if _, ok := c.order[x.ID]; !ok {
			c.order[x.ID] = len(c.order)
		}
		c.actions[x.ID] = x
		out[i] = handOut(x)
	}
	return out
}

// handOut is a copy of an action the caller may change at will: its edits and their values its own,
// never the check's, which Apply makes.
func handOut(a Action) Action {
	es := make([]Edit, len(a.Edits))
	for i, e := range a.Edits {
		e.After = slices.Clone(e.After)
		es[i] = e
	}
	a.Edits = es
	return a
}

// Action returns the action of this check with an ID (an ID only names an action for display and
// lookup: Apply takes the action), as a copy the caller may change.
func (c *Checked[Req]) Action(id string) (Action, bool) {
	a, ok := c.actions[id]
	if !ok {
		return Action{}, false
	}
	return handOut(a), true
}

// Apply makes actions of this check's issues on a copy of the snapshot's request, and returns it:
// atomically (every edit or none), in any order (every path is the snapshot's, so removing tools[2] and
// changing tools[3] address the elements they named when checked; elements two actions insert at one
// place go in the order of the report, whatever the order given), and never changing the snapshot. Edits
// that contradict each other (two values for one path, or a change inside what another removes) are an
// error; the same action given twice is made once. An action of another check, or of none, is an error,
// whatever its ID. It makes nothing more than the actions say: check the result again to see what
// remains. With no actions it returns the snapshot's request itself.
func (c *Checked[Req]) Apply(actions ...Action) (*Req, error) {
	if len(actions) == 0 {
		return c.snap.req, nil
	}
	chosen := make([]Action, 0, len(actions))
	seen := map[string]bool{}
	for _, a := range actions {
		own, ok := c.actions[a.ID]
		if wire.BoundTo(a) != c || !ok {
			return nil, fmt.Errorf("%s: action %s is not one this check offered", c.api, a.ID)
		}
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		chosen = append(chosen, own) // the check's edits, whatever the copy given says
	}
	sort.Slice(chosen, func(i, j int) bool { return c.order[chosen[i].ID] < c.order[chosen[j].ID] })
	out, err := wire.ApplyEdits(c.snap.req, wire.EditsOf(chosen))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.api, err)
	}
	return out, nil
}

// FirstActions lists the first action of each issue that offers one, leaving out those that would
// contradict an action listed before them (a change inside what another removes): the plain policy of
// taking every issue's first remedy, which Apply then makes together. A policy that resolves only some
// issues collects them (by Code, Kind, Scope, Impact) and passes their chosen actions to Apply instead.
func FirstActions(issues []Issue) []Action { return wire.FirstChoice(issues) }
