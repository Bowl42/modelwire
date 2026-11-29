package wire

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// A count is an integer of 0 or more that fits an int: it is read and reported; null states none; any
// other value is left out (n 0, not reported) and named unread, standing for its count.
func TestReadCount(t *testing.T) {
	for _, c := range []struct {
		v      string
		read   bool
		n      int
		unread bool
	}{
		{"12", true, 12, false}, {"0", true, 0, false}, {"null", false, 7, false},
		{`"12"`, false, 0, true}, {"12.5", false, 0, true}, {"-1", false, 0, true}, {"1e2", false, 0, true},
		{"99999999999999999999", false, 0, true}, {"{}", false, 0, true}, {"[1]", false, 0, true},
	} {
		u := &neutral.Usage{}
		n := 7
		read := ReadCountIn(u, "details", "cached_tokens", []byte(c.v), &n, neutral.CountOf(neutral.UsageCacheReadTokens))
		if read != c.read || n != c.n || u.Reported.Has(neutral.UsageCacheReadTokens) != c.read || (len(u.Unread) == 1) != c.unread {
			t.Errorf("%s: read %v, n %d, usage %+v", c.v, read, n, u)
		}
		if c.unread && (u.Unread[0].Name != "details.cached_tokens" || string(u.Unread[0].Value) != c.v ||
			!strings.Contains(u.UnreadErr().Error(), "details.cached_tokens")) {
			t.Errorf("%s: unread %+v, error %v", c.v, u.Unread, u.UnreadErr())
		}
	}
	u := &neutral.Usage{}
	var n int
	if ReadCount(u, "input_tokens", []byte(`"5"`), &n, neutral.CountOf(neutral.UsageInputTokens)); len(u.Unread) != 1 || u.Unread[0].Name != "input_tokens" {
		t.Errorf("at the top: %+v", u.Unread)
	}
	// a member named twice: the last value is the one read
	u = &neutral.Usage{}
	c := neutral.CountOf(neutral.UsageInputTokens)
	ReadCount(u, "input_tokens", []byte("1"), &n, c)
	ReadCount(u, "input_tokens", []byte(`"a"`), &n, c)
	if n != 0 || u.Reported != 0 || len(u.Unread) != 1 {
		t.Errorf("good then bad: %d %+v", n, u)
	}
	ReadCount(u, "input_tokens", []byte("3"), &n, c)
	if n != 3 || u.Reported != neutral.UsageInputTokens || len(u.Unread) != 0 {
		t.Errorf("bad then good: %d %+v", n, u)
	}
	// a count read costs nothing, its name made only where it is unread
	in, key, v := "input_tokens_details.cache_write_tokens_details", "ttl_30m_tokens", []byte("30")
	if a := testing.AllocsPerRun(100, func() { ReadCountIn(u, in, key, v, &n, neutral.UsageCount{}) }); a != 0 {
		t.Errorf("%v allocations", a)
	}
}
