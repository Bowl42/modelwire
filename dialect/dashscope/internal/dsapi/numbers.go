package dsapi

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TakeNumber removes a number field of o as a float; when its text is not the one FormatNumber would
// write (5.0 for 5), the text is kept in x as the private marker "@<name>" so it is written back as it
// came.
func TakeNumber(o map[string]json.RawMessage, name string, x *neutral.Extra, dialect string) (float64, bool) {
	raw, ok := o[name]
	if !ok || string(raw) == "null" {
		return 0, false
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return 0, false
	}
	delete(o, name)
	if string(raw) != FormatNumber(v) {
		mediawire.SetMark(x, dialect, name, string(raw))
	}
	return v, true
}

// Amount reads the value of a metered amount (a duration, a number of characters or images), exactly as
// written: a JSON number of 0 or more is an amount stated, its text its value; null (or no value) states
// none; any other value (a string, a negative number, an object) is no amount, and ok is false.
func Amount(v []byte) (d neutral.Decimal, stated, ok bool) {
	if jsonscan.IsNull(v) {
		return "", false, true
	}
	if v[0] == '-' {
		return "", false, false
	}
	d, err := neutral.ParseDecimal(string(v))
	if err != nil {
		return "", false, false
	}
	return d, true, true
}

// ReadDecimal takes a metered amount member of a usage object o (Amount), the count c of the usage:
// name is where the member is from the usage object, its last part the member's key. Read, it is removed
// from o; null, or no amount (left out, recorded in u.Unread under name as standing for c), it stays in o
// as it came, for Rest. It reports whether an amount was read.
func ReadDecimal(u *neutral.Usage, o map[string]json.RawMessage, name string, c neutral.UsageCount) (neutral.Decimal, bool) {
	key := name[strings.LastIndexByte(name, '.')+1:]
	raw, ok := o[key]
	if !ok {
		return "", false
	}
	d, stated, ok := Amount(raw)
	switch {
	case !ok:
		u.AddUnread(name, raw, c)
		return "", false
	case !stated:
		return "", false
	}
	delete(o, key)
	return d, true
}

// ReadCount takes a count member of a usage object o into n, the count c of the usage (wire.ReadCount):
// name is where the member is from the usage object ("prompt_tokens_details.cached_tokens"), its last
// part the member's key. Read, it is removed from o; null, or no count (left out, recorded in u.Unread
// under name as standing for c), it stays in o as it came, for Rest. It reports whether a count was read.
func ReadCount(u *neutral.Usage, o map[string]json.RawMessage, name string, n *int, c neutral.UsageCount) bool {
	key := name[strings.LastIndexByte(name, '.')+1:]
	raw, ok := o[key]
	if !ok || !wire.ReadCount(u, name, raw, n, c) {
		return false
	}
	delete(o, key)
	return true
}

// Number is the JSON number to write for a field read with TakeNumber.
func Number(v float64, name string, x neutral.Extra, dialect string) json.RawMessage {
	if s := mediawire.Mark(x, dialect, name); s != "" {
		if f, err := strconv.ParseFloat(s, 64); err == nil && f == v {
			return json.RawMessage(s)
		}
	}
	return json.RawMessage(FormatNumber(v))
}

// FormatNumber writes a float as JSON, whole numbers without a fraction.
func FormatNumber(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
