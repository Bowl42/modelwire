package pricing

import (
	"testing"

	"github.com/Bowl42/modelwire/catalog"
)

// quotes is a Source of fixed quotes: Assess's own work, without a catalog evaluation.
type quotes map[string][]catalog.Quote

func (q quotes) Price(meter string, _ catalog.Attrs) ([]catalog.Quote, error) { return q[meter], nil }

// The allocations of the chat call of BenchmarkAssessChatPrepared, pinned exactly: a change either way
// must update the constant. own is Assess's share (the source's quotes fixed), all with the catalog's
// evaluation of the prepared model.
func TestAssessAllocs(t *testing.T) {
	if race {
		t.Skip("the race detector changes allocation counts")
	}
	const own, all = 16, 33
	m := model(t, "claude-opus-5-5")
	src := Prepare(m)
	qs, err := Quantities(chatUsage, m)
	if err != nil {
		t.Fatal(err)
	}
	a := UsageAttrs(chatUsage, attrs())
	fixed := quotes{}
	for _, q := range qs {
		if fixed[q.Meter], err = src.Price(q.Meter, a); err != nil {
			t.Fatal(err)
		}
	}
	var fixedSrc Source = fixed // converted once, outside the measured call
	for _, c := range []struct {
		name string
		src  Source
		want float64
	}{{"own", fixedSrc, own}, {"all", src, all}} {
		got := testing.AllocsPerRun(100, func() {
			if _, err := Assess(c.src, qs, a); err != nil {
				t.Fatal(err)
			}
		})
		if got != c.want {
			t.Errorf("%s: Assess allocates %v times per call, pinned at %v: update the constant", c.name, got, c.want)
		}
	}
}
