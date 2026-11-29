package catalog

import (
	"math/big"
	"testing"
)

// parseRat reads every number as big.Rat.SetString does, its decimal path included.
func TestParseRat(t *testing.T) {
	for _, s := range []string{"0", "4", "0.2", "0.20", "0.0025", "12.50", "007", "1000000", "999999999999999999",
		"9999999999999999999", "0.000000000000000001", "1.", ".5", "1e6", "1/3", "-1.5", "", "x"} {
		got, ok := parseRat(s)
		want, wok := new(big.Rat).SetString(s)
		if ok != wok || ok && (got.Cmp(want) != 0 || got.String() != want.String()) {
			t.Errorf("parseRat(%q) = %v %v, want %v %v", s, got, ok, want, wok)
		}
	}
}

func TestAboveCmp(t *testing.T) {
	for _, c := range []struct {
		a, b Amount
		want int
	}{{"", "", 0}, {"", "0", -1}, {"200000", "", 1}, {"200000", "1000000", -1}, {"1e3", "999", 1}, {"1000", "1000", 0},
		{"0.5", "0.50", 0}, {"PT1H", "PT5M", -1}} {
		if got := aboveCmp(c.a, c.b); got != c.want {
			t.Errorf("aboveCmp(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// cmpNumber compares exactly, on its 128-bit path and its big.Rat path alike, where float64 cannot.
func TestCmpNumber(t *testing.T) {
	r := func(s string) *big.Rat {
		x, ok := new(big.Rat).SetString(s)
		if !ok {
			t.Fatal(s)
		}
		return x
	}
	for _, c := range []struct {
		n, s string
		want int
	}{
		{"30", "30", 0}, {"300000000000000001/10000000000000000", "30", 1}, {"299999999999999999/10000000000000000", "30", -1},
		{"9007199254740993", "9007199254740992", 1}, {"9007199254740992", "9007199254740993", -1},
		{"9223372036854775807", "999999999999999999", 1}, {"-9223372036854775808", "-999999999999999999", -1},
		{"0", "0.0", 0}, {"0", "-1", 1}, {"-1", "0", -1}, {"-5/2", "-2.5", 0}, {"-5/2", "-2.4", -1}, {"1/3", "0.333333333333333333", 1},
		{"200000", "2e5", 0}, {"200001", "2e5", 1}, {"1", "1/3", 1}, {"30", "30.0000000000000000001", -1},
		{"92233720368547758070", "1", 1}, {"1/92233720368547758070", "0", 1},
	} {
		got, ok := cmpNumber(r(c.n), c.s)
		if !ok || got != c.want {
			t.Errorf("cmpNumber(%s, %s) = %d %v, want %d", c.n, c.s, got, ok, c.want)
		}
	}
	if _, ok := cmpNumber(big.NewRat(1, 1), "x"); ok {
		t.Error("compared with a non-number")
	}
	n, frac := big.NewRat(300001, 1), big.NewRat(61, 2)
	if got := testing.AllocsPerRun(100, func() { cmpNumber(n, "300000"); cmpNumber(frac, "30.5") }); got != 0 {
		t.Errorf("cmpNumber allocates %v times on its int64 path", got)
	}
}
