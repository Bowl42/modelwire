package pricing

import (
	"math"
	"math/big"
	"math/bits"
)

// exact is an exact rational: n/d in int64s (lowest terms, d > 0) where the value fits, else r. An
// assessment's arithmetic is done in exacts, so the common case (counts, prices and their products within
// 63 bits) needs neither math/big's allocations nor its normalisation; an operation that would overflow is
// done in math/big instead, so every result is exact either way.
type exact struct {
	n, d int64
	// r is the value where it does not fit in n/d; never modified (it may be the caller's).
	r *big.Rat
}

var zero = exact{d: 1}

func integer(n int64) exact { return exact{n: n, d: 1} }

// small is n/d (d > 0) in lowest terms; |n| <= math.MaxInt64.
func small(n, d int64) exact {
	if n == 0 {
		return zero
	}
	if g := int64(gcd(abs(n), uint64(d))); g > 1 {
		n, d = n/g, d/g
	}
	return exact{n: n, d: d}
}

// exactOf is the value of r, which it does not modify.
func exactOf(r *big.Rat) exact {
	n := r.Num()
	if !n.IsInt64() || n.Int64() == math.MinInt64 {
		return exact{r: r}
	}
	if r.IsInt() {
		return integer(n.Int64())
	}
	d := r.Denom() // a reference: r is not an integer, so its denominator is set
	if !d.IsInt64() {
		return exact{r: r}
	}
	return small(n.Int64(), d.Int64())
}

// rat is the value as a big.Rat, newly allocated unless it is held as one.
func (x exact) rat() *big.Rat {
	if x.r != nil {
		return x.r
	}
	return new(big.Rat).SetFrac64(x.n, x.d)
}

func (x exact) sign() int {
	switch {
	case x.r != nil:
		return x.r.Sign()
	case x.n < 0:
		return -1
	case x.n > 0:
		return 1
	}
	return 0
}

func (x exact) add(y exact) exact {
	if x.r == nil && y.r == nil {
		g := int64(gcd(uint64(x.d), uint64(y.d)))
		a, ok1 := mul(x.n, y.d/g)
		b, ok2 := mul(y.n, x.d/g)
		d, ok3 := mul(x.d, y.d/g)
		if ok1 && ok2 && ok3 {
			if n, ok := sum(a, b); ok {
				return small(n, d)
			}
		}
	}
	return exactOf(new(big.Rat).Add(x.rat(), y.rat()))
}

func (x exact) sub(y exact) exact {
	if y.r == nil {
		return x.add(exact{n: -y.n, d: y.d})
	}
	return exactOf(new(big.Rat).Sub(x.rat(), y.r))
}

func (x exact) mul(y exact) exact {
	if x.r == nil && y.r == nil {
		g1 := int64(gcd(abs(x.n), uint64(y.d)))
		g2 := int64(gcd(abs(y.n), uint64(x.d)))
		n, ok1 := mul(x.n/g1, y.n/g2)
		d, ok2 := mul(x.d/g2, y.d/g1)
		if ok1 && ok2 {
			return small(n, d)
		}
	}
	return exactOf(new(big.Rat).Mul(x.rat(), y.rat()))
}

// quo is x/y; y is not zero.
func (x exact) quo(y exact) exact {
	if y.r == nil {
		if y.n < 0 {
			return x.mul(exact{n: -y.d, d: -y.n})
		}
		return x.mul(exact{n: y.d, d: y.n})
	}
	return exactOf(new(big.Rat).Quo(x.rat(), y.r))
}

func (x exact) cmp(y exact) int {
	if x.r != nil || y.r != nil {
		return x.rat().Cmp(y.rat())
	}
	sx, sy := x.sign(), y.sign()
	if sx != sy || sx == 0 {
		return cmpUint(uint64(sx+1), uint64(sy+1))
	}
	// same sign: compare |x.n|*y.d with |y.n|*x.d in 128 bits
	h1, l1 := bits.Mul64(abs(x.n), uint64(y.d))
	h2, l2 := bits.Mul64(abs(y.n), uint64(x.d))
	if h1 != h2 {
		return cmpUint(h1, h2) * sx
	}
	return cmpUint(l1, l2) * sx
}

// ceil is the least integer at or above x.
func (x exact) ceil() exact {
	if x.r == nil {
		if x.d == 1 {
			return x
		}
		c := x.n / x.d // truncated: the ceiling of a negative x, one below that of a positive one
		if x.n > 0 {
			c++
		}
		return integer(c)
	}
	c := new(big.Int).Quo(x.r.Num(), x.r.Denom())
	if new(big.Rat).SetInt(c).Cmp(x.r) < 0 {
		c.Add(c, big.NewInt(1))
	}
	return exactOf(new(big.Rat).SetInt(c))
}

func abs(n int64) uint64 {
	if n < 0 {
		return uint64(-n) // math.MinInt64 too: its magnitude, 1<<63
	}
	return uint64(n)
}

func gcd(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func cmpUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// mul is a*b, false where its magnitude exceeds math.MaxInt64.
func mul(a, b int64) (int64, bool) {
	hi, lo := bits.Mul64(abs(a), abs(b))
	if hi != 0 || lo > math.MaxInt64 {
		return 0, false
	}
	if (a < 0) != (b < 0) {
		return -int64(lo), true
	}
	return int64(lo), true
}

// sum is a+b, false where its magnitude exceeds math.MaxInt64.
func sum(a, b int64) (int64, bool) {
	s := a + b
	if a > 0 && b > 0 && s < 0 || a < 0 && b < 0 && s >= 0 || s == math.MinInt64 {
		return 0, false
	}
	return s, true
}

// arena makes the big.Rats of one assessment's results from shared blocks: an integer costs no allocation
// of its own, a fraction one (its denominator's, which math/big makes when the Rat is first set).
type arena struct {
	rats  []big.Rat
	words []big.Word
	block int
}

func (a *arena) rat(x exact) *big.Rat {
	if x.r != nil {
		return new(big.Rat).Set(x.r)
	}
	if len(a.rats) == 0 {
		a.rats = make([]big.Rat, a.block)
	}
	r := &a.rats[0]
	a.rats = a.rats[1:]
	if x.n < 0 {
		return r.SetFrac64(x.n, x.d)
	}
	r.Num().SetBits(a.word(uint64(x.n)))
	if x.d != 1 {
		r.Set(r) // gives r a denominator, to which Denom is then a reference
		r.Denom().SetBits(a.word(uint64(x.d)))
	}
	return r
}

// word is v as a natural number's words, capped so that no Rat set from them grows into another's.
func (a *arena) word(v uint64) []big.Word {
	if v == 0 {
		return nil
	}
	n := 1
	if bits.UintSize == 32 && v > math.MaxUint32 {
		n = 2
	}
	if len(a.words) < n {
		a.words = make([]big.Word, 2*a.block)
	}
	w := a.words[:n:n]
	a.words = a.words[n:]
	w[0] = big.Word(v)
	if n == 2 {
		w[1] = big.Word(v >> 32)
	}
	return w
}
