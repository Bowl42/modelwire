package pricing

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
)

// amount reads a catalog amount (common.schema.json $defs.amount): a count, or an ISO 8601 duration in
// seconds. A duration with years or months has no fixed length and is an error.
func amount(a catalog.Amount) (*big.Rat, error) {
	s := string(a)
	if !strings.HasPrefix(s, "P") {
		r, ok := new(big.Rat).SetString(s)
		if !ok {
			return nil, fmt.Errorf("bad amount %q", s)
		}
		return r, nil
	}
	total := new(big.Rat)
	inTime := false
	num := ""
	for _, c := range s[1:] {
		switch {
		case c == 'T':
			inTime = true
		case c >= '0' && c <= '9' || c == '.':
			num += string(c)
		default:
			v, ok := new(big.Rat).SetString(num)
			if !ok {
				return nil, fmt.Errorf("bad duration %q", s)
			}
			var secs int64
			switch {
			case c == 'W' && !inTime:
				secs = 7 * 86400
			case c == 'D' && !inTime:
				secs = 86400
			case c == 'H' && inTime:
				secs = 3600
			case c == 'M' && inTime:
				secs = 60
			case c == 'S' && inTime:
				secs = 1
			default:
				return nil, fmt.Errorf("duration %q has no fixed length in seconds", s)
			}
			total.Add(total, v.Mul(v, big.NewRat(secs, 1)))
			num = ""
		}
	}
	if num != "" {
		return nil, fmt.Errorf("bad duration %q", s)
	}
	return total, nil
}

// exactAmount is amount as an exact: a decimal (the common case) read directly, anything else by amount.
func exactAmount(a catalog.Amount) (exact, error) {
	if x, ok := decimal(string(a)); ok {
		return x, nil
	}
	r, err := amount(a)
	if err != nil {
		return exact{}, err
	}
	return exactOf(r), nil
}

// decimal reads digits with an optional fraction ("1000000", "0.5"); false for anything else or anything
// beyond 18 digits, which amount reads instead.
func decimal(s string) (exact, bool) {
	var n, d int64 = 0, 1
	digits, point := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			if digits++; digits > 18 {
				return exact{}, false
			}
			n = n*10 + int64(c-'0')
			if point {
				d *= 10
			}
		case c == '.' && !point && digits > 0 && i+1 < len(s):
			point = true
		default:
			return exact{}, false
		}
	}
	if digits == 0 {
		return exact{}, false
	}
	return small(n, d), true
}

// Format writes an exact rational as a decimal where it terminates (0.0025), else as a fraction (1/3).
func Format(r *big.Rat) string {
	if r == nil {
		return ""
	}
	d := new(big.Int).Set(r.Denom())
	n := 0
	for _, p := range []int64{2, 5} {
		bp := big.NewInt(p)
		m := new(big.Int)
		for {
			q, rem := new(big.Int).QuoRem(d, bp, m)
			if rem.Sign() != 0 {
				break
			}
			d = q
			n++
		}
	}
	if d.Cmp(big.NewInt(1)) != 0 {
		return r.RatString()
	}
	s := r.FloatString(n)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}
