package pricing

import (
	"math"
	"math/big"
	"testing"
)

// exact's arithmetic, its int64 paths and its fallback to math/big on overflow, agrees with math/big.
func TestExact(t *testing.T) {
	huge, _ := new(big.Rat).SetString("123456789012345678901234567890/7")
	vals := []*big.Rat{huge, new(big.Rat).Neg(huge)}
	for _, n := range []int64{0, 1, -1, 2, 7, 1000000, -999999937, 1 << 40, math.MaxInt64, -math.MaxInt64, math.MinInt64} {
		for _, d := range []int64{1, 3, 625, 1 << 31, math.MaxInt64} {
			vals = append(vals, big.NewRat(n, d))
		}
	}
	var nums arena
	nums.block = 4
	check := func(op string, x, y *big.Rat, got exact, want *big.Rat) {
		t.Helper()
		r := nums.rat(got)
		if r.Cmp(want) != 0 || r.String() != want.String() {
			t.Errorf("%v %s %v = %v, want %v", x, op, y, r, want)
		}
	}
	for _, x := range vals {
		ex := exactOf(x)
		check("=", x, x, ex, x)
		c := new(big.Int).Quo(x.Num(), x.Denom())
		if new(big.Rat).SetInt(c).Cmp(x) < 0 {
			c.Add(c, big.NewInt(1))
		}
		check("ceil", x, x, ex.ceil(), new(big.Rat).SetInt(c))
		if ex.sign() != x.Sign() {
			t.Errorf("sign of %v: %d", x, ex.sign())
		}
		for _, y := range vals {
			ey := exactOf(y)
			check("+", x, y, ex.add(ey), new(big.Rat).Add(x, y))
			check("-", x, y, ex.sub(ey), new(big.Rat).Sub(x, y))
			check("*", x, y, ex.mul(ey), new(big.Rat).Mul(x, y))
			if y.Sign() != 0 {
				check("/", x, y, ex.quo(ey), new(big.Rat).Quo(x, y))
			}
			if got, want := ex.cmp(ey), x.Cmp(y); got != want {
				t.Errorf("cmp(%v, %v) = %d, want %d", x, y, got, want)
			}
		}
	}
	for _, s := range []string{"0", "7", "1000000", "0.5", "0.0025", "12.50", "007", "999999999999999999", "9999999999999999999",
		"1.", ".5", "1e6", "1/3", "-1", "", "PT1H"} {
		got, ok := decimal(s)
		want, wok := new(big.Rat).SetString(s)
		if ok && (!wok || nums.rat(got).Cmp(want) != 0) {
			t.Errorf("decimal(%q) = %v, want %v", s, nums.rat(got), want)
		}
	}
}
