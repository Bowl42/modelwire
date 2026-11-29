package neutral

import (
	"errors"
	"fmt"
	"math/big"
	"strconv"
)

// Decimal is an exact number in JSON number syntax ("3", "5.125", "1e3"), kept as the text an API wrote
// so that no float stands between the wire and a price. It is marshalled as a JSON number. The zero value
// "" is zero.
type Decimal string

// maxExponent bounds a Decimal's exponent, so that reading one never builds an enormous number.
const maxExponent = 1000

// IntDecimal is n as a Decimal.
func IntDecimal(n int) Decimal { return Decimal(strconv.Itoa(n)) }

// ParseDecimal reads s, a JSON number with an exponent within ±1000; s is kept as written.
func ParseDecimal(s string) (Decimal, error) {
	if err := checkNumber(s); err != nil {
		return "", fmt.Errorf("decimal %q: %w", s, err)
	}
	return Decimal(s), nil
}

var errSyntax = errors.New("not a JSON number")

// checkNumber checks the JSON number grammar: -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?.
func checkNumber(s string) error {
	i := 0
	digits := func() int {
		n := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
			n++
		}
		return n
	}
	if i < len(s) && s[i] == '-' {
		i++
	}
	start := i
	if n := digits(); n == 0 || n > 1 && s[start] == '0' {
		return errSyntax
	}
	if i < len(s) && s[i] == '.' {
		i++
		if digits() == 0 {
			return errSyntax
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		e := i
		if digits() == 0 {
			return errSyntax
		}
		if x, err := strconv.Atoi(s[e:i]); err != nil || x > maxExponent {
			return errors.New("exponent out of range")
		}
	}
	if i != len(s) {
		return errSyntax
	}
	return nil
}

// Rat is d's exact value, a new big.Rat; d must be valid (ParseDecimal, IntDecimal, or unmarshalled).
func (d Decimal) Rat() *big.Rat {
	if d == "" {
		return new(big.Rat)
	}
	r, ok := new(big.Rat).SetString(string(d))
	if !ok {
		panic(fmt.Sprintf("neutral: invalid Decimal %q", string(d)))
	}
	return r
}

// Sign is -1, 0 or +1 as d is negative, zero or positive.
func (d Decimal) Sign() int {
	for i := 0; i < len(d); i++ {
		switch c := d[i]; {
		case c == 'e' || c == 'E':
			return 0
		case c >= '1' && c <= '9':
			if d[0] == '-' {
				return -1
			}
			return 1
		}
	}
	return 0
}

// Cmp compares d and e exactly: -1, 0 or +1 as d is less than, equal to or greater than e.
func (d Decimal) Cmp(e Decimal) int {
	if d == e {
		return 0
	}
	return d.Rat().Cmp(e.Rat())
}

// Int is d as an int, where d is a whole number within int's range.
func (d Decimal) Int() (int, bool) {
	if n, err := strconv.Atoi(string(d)); err == nil {
		return n, true
	}
	r := d.Rat()
	if !r.IsInt() || !r.Num().IsInt64() {
		return 0, false
	}
	n := r.Num().Int64()
	if int64(int(n)) != n {
		return 0, false
	}
	return int(n), true
}

// MarshalJSON writes d as a JSON number ("" as 0).
func (d Decimal) MarshalJSON() ([]byte, error) {
	if d == "" {
		return []byte("0"), nil
	}
	if err := checkNumber(string(d)); err != nil {
		return nil, fmt.Errorf("decimal %q: %w", string(d), err)
	}
	return []byte(d), nil
}

// UnmarshalJSON reads a JSON number, keeping its text; null leaves d as it is.
func (d *Decimal) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	v, err := ParseDecimal(string(b))
	if err != nil {
		return err
	}
	*d = v
	return nil
}
