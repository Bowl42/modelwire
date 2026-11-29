package queue

import (
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread: a billable units header that is no decimal number of 0 or more leaves the units out
// (never 0), names the header in the usage's Unread, and is written again as it came.
func TestUsageUnread(t *testing.T) {
	for _, tc := range []struct {
		header string
		units  neutral.Decimal // "" where unread
	}{{"8", "8"}, {" 0.061 ", "0.061"}, {"0", "0"}, {"eight", ""}, {"-1", ""}, {"1.", ""}, {`"8"`, ""}} {
		w := &wire.Response{Headers: http.Header{}}
		w.Headers.Set(BillableUnitsHeader, tc.header)
		u := Usage(w)
		if u == nil {
			t.Fatal(tc.header)
		}
		if tc.units != "" {
			if u.Units[Meter] != tc.units || len(u.Unread) != 0 {
				t.Errorf("%q: %+v", tc.header, u)
			}
			continue
		}
		if _, ok := u.Units[Meter]; ok || len(u.Unread) != 1 || u.Unread[0].Name != BillableUnitsHeader ||
			u.Unread[0].Count != neutral.CountIn(neutral.UsageUnits, Meter) {
			t.Errorf("%q: %+v", tc.header, u)
		}
		out := &wire.Response{Headers: http.Header{}}
		WriteUsage(out, u)
		if out.Headers.Get(BillableUnitsHeader) != tc.header {
			t.Errorf("%q written as %q", tc.header, out.Headers.Get(BillableUnitsHeader))
		}
	}
	if Usage(&wire.Response{Headers: http.Header{}}) != nil {
		t.Error("usage without the header")
	}
	// a usage that states the units (a later report read them) writes them, never the unread value; one
	// whose unread entry stands for another count writes no header
	u := &neutral.Usage{Units: map[string]neutral.Decimal{Meter: "3"}}
	u.AddUnread(BillableUnitsHeader, []byte(`"x"`), neutral.CountIn(neutral.UsageUnits, Meter))
	out := &wire.Response{Headers: http.Header{}}
	WriteUsage(out, u)
	if out.Headers.Get(BillableUnitsHeader) != "3" {
		t.Errorf("stated units written as %q", out.Headers.Get(BillableUnitsHeader))
	}
	u = &neutral.Usage{}
	u.AddUnread(BillableUnitsHeader, []byte(`"x"`), neutral.CountOf(neutral.UsageInputTokens))
	out = &wire.Response{Headers: http.Header{}}
	WriteUsage(out, u)
	if v := out.Headers.Get(BillableUnitsHeader); v != "" {
		t.Errorf("an unread entry of another count written as %q", v)
	}
}

// The header is written where the usage states the meter (a key of Units), never as a negative number;
// a usage that states it not writes none.
func TestWriteUsageStates(t *testing.T) {
	for _, c := range []struct {
		units map[string]neutral.Decimal
		want  string
	}{
		{map[string]neutral.Decimal{Meter: "0"}, "0"},
		{map[string]neutral.Decimal{Meter: "1.5"}, "1.5"},
		{map[string]neutral.Decimal{Meter: "-1"}, ""},
		{nil, ""},
	} {
		w := &wire.Response{Headers: http.Header{}}
		WriteUsage(w, &neutral.Usage{Units: c.units})
		if got := w.Headers.Get(BillableUnitsHeader); got != c.want {
			t.Errorf("%v: %q, want %q", c.units, got, c.want)
		}
	}
}
