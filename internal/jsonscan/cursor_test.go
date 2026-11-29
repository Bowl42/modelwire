package jsonscan

import "testing"

// A Cursor over input cut anywhere never hands out a value start past the input, and a value it cannot
// skip spans nothing: callers index and slice the input with what it returns.
func TestCursorCutInput(t *testing.T) {
	in := `{"a": [1, {"b": "x\"y"}, [true, null]], "c" : {"d": -1.5e3}, "e": "", "f": [ ]}`
	for n := range len(in) + 1 {
		b := []byte(in[:n])
		var walk func(c *Cursor, depth int) error
		walk = func(c *Cursor, depth int) error {
			for {
				_, at, ok := c.Next()
				if !ok {
					return c.Err()
				}
				if at >= len(b) {
					t.Fatalf("cut at %d: a value starts at %d", n, at)
				}
				if (b[at] == '{' || b[at] == '[') && depth < 4 {
					var in Cursor
					in.Reset(b, at)
					if err := walk(&in, depth+1); err != nil {
						return err
					}
					c.Past(in.End())
					continue
				}
				if end := c.Skip(); end < at || end > len(b) {
					t.Fatalf("cut at %d: the value at %d ends at %d", n, at, end)
				}
			}
		}
		var c Cursor
		c.Reset(b, 0)
		if err := walk(&c, 0); (err == nil) != (n == len(in)) {
			t.Errorf("cut at %d: error %v", n, err)
		}
	}
}
