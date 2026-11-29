package wire

import (
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

// ReadCount reads the value v of a count member a usage states (jsonscan.Count) into n, the count c of
// the usage (c.Field added to u.Reported where it states one). A value that is no count (a string, a
// fraction, a negative number, one past an int) is left out: n is 0, c.Field not Reported, and it is
// recorded in u.Unread under name (where the count is) as standing for c: the usage's other counts are
// read all the same. Read twice (a member named twice), the last value is the one read. It reports
// whether a count was read; null states none.
func ReadCount(u *neutral.Usage, name string, v []byte, n *int, c neutral.UsageCount) bool {
	return ReadCountIn(u, "", name, v, n, c)
}

// ReadCountIn is ReadCount for the count member key of an object at path in: its name is in + "." + key
// (key where in is ""), made only where the count is unread, or read after it was, so that a name built
// from parts costs nothing where the count is read.
func ReadCountIn(u *neutral.Usage, in, key string, v []byte, n *int, c neutral.UsageCount) bool {
	x, stated, ok := jsonscan.Count(v)
	switch {
	case !ok:
		*n = 0
		u.Reported &^= c.Field
		u.AddUnread(countName(in, key), v, c)
		return false
	case !stated:
		return false
	}
	*n = x
	u.Reported |= c.Field
	if len(u.Unread) > 0 {
		Forget(u, countName(in, key)) // the last of a member named twice
	}
	return true
}

// Forget drops the count recorded unread under name from u.Unread (the list replaced, never written into:
// a usage may share it), for readers that read it after all (a member named twice, the last one a count).
func Forget(u *neutral.Usage, name string) {
	for i, c := range u.Unread {
		if c.Name == name {
			u.Unread = append(u.Unread[:i:i], u.Unread[i+1:]...)
			return
		}
	}
}

// countName is the name of the count member key of an object at path in.
func countName(in, key string) string {
	if in == "" {
		return strings.Clone(key)
	}
	return in + "." + key
}

// LossUsageUnstated is the loss of a member the dialect's usage object requires (its official schema
// lists it as required) that the usage does not state: there is no usage, the count is neither Reported
// nor held, or no reader could read it (neutral.Usage.States). The encoder leaves the member out, or
// writes null where the schema lets it be null; it never writes a 0 for it. Refused unless the caller
// allows it (dialect.WithResponseLoss).
const LossUsageUnstated = "usage_unstated"

// UsageUnstated reports the loss of the required usage member at path ("usage.output_tokens") that the
// usage does not state (LossUsageUnstated), to opt.Diag; for a stream encoder, the error to return (a
// *Refused) unless the caller allows the loss, nil where it does. A whole answer's refusal is read from
// the Diag.
func UsageUnstated(opt ResponseOptions, path string) error {
	is := Issue{Code: LossUsageUnstated, Kind: Unrepresentable, Scope: ScopeDialect, Path: path,
		Message: "the dialect's usage requires it, and the usage does not state it: it is left out, never written as 0"}
	if opt.Diag != nil {
		opt.Diag.Add(is)
	}
	if opt.Allowed(LossUsageUnstated) {
		return nil
	}
	return &Refused{Issues: []Issue{is}}
}
