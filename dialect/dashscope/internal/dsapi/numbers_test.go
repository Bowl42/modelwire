package dsapi

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// TestReadCount: a count is taken out of the object; null and absent state none; a value that is no
// count stays in the object as it came, named in Unread.
func TestReadCount(t *testing.T) {
	for _, tc := range []struct {
		v      string
		read   bool
		n      int
		stays  bool
		unread bool
	}{{"5", true, 5, false, false}, {"0", true, 0, false, false}, {"null", false, 0, true, false},
		{`"5"`, false, 0, true, true}, {"1.5", false, 0, true, true}, {"-1", false, 0, true, true}, {"{}", false, 0, true, true}} {
		o, _ := wirejson.Parse([]byte(`{"cached_tokens":` + tc.v + `}`))
		var u neutral.Usage
		n := 0
		read := ReadCount(&u, o, "prompt_tokens_details.cached_tokens", &n, neutral.CountOf(neutral.UsageCacheReadTokens))
		_, stays := o["cached_tokens"]
		if read != tc.read || n != tc.n || stays != tc.stays || (len(u.Unread) == 1) != tc.unread || u.Reported.Has(neutral.UsageCacheReadTokens) != tc.read {
			t.Errorf("%s: read %v n %d stays %v %+v", tc.v, read, n, stays, u)
		}
		if tc.unread && (u.Unread[0].Name != "prompt_tokens_details.cached_tokens" || string(u.Unread[0].Value) != tc.v) {
			t.Errorf("%s: %+v", tc.v, u.Unread)
		}
	}
}

// TestReadDecimal: an amount of 0 or more is read as written, fractions too; a string, a negative number
// or an object is none, named in Unread and left in the object.
func TestReadDecimal(t *testing.T) {
	for _, tc := range []struct {
		v      string
		d      neutral.Decimal
		unread bool
	}{{"3.5", "3.5", false}, {"0", "0", false}, {"1e3", "1e3", false}, {"null", "", false},
		{`"3"`, "", true}, {"-1", "", true}, {"[1]", "", true}} {
		o, _ := wirejson.Parse([]byte(`{"seconds":` + tc.v + `}`))
		var u neutral.Usage
		d, ok := ReadDecimal(&u, o, "seconds", neutral.CountIn(neutral.UsageUnits, "audio_seconds"))
		_, stays := o["seconds"]
		if d != tc.d || ok != (tc.d != "") || stays == ok || (len(u.Unread) == 1) != tc.unread {
			t.Errorf("%s: %q %v stays %v %+v", tc.v, d, ok, stays, u)
		}
	}
}
