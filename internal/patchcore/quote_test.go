package patchcore

import (
	"bytes"
	"encoding/json"
	"testing"
)

// Quote writes strings as encoding/json does without HTML escaping, and allocates nothing beyond dst.
func TestQuote(t *testing.T) {
	for _, s := range []string{"", "plain", `a"b\c`, "line\nbreak\r\t\b\f", "\x00\x1f\x7f", "<&>", "日本語",
		"bad \xff utf8", "sep    ", "emoji 🙂"} {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		_ = e.Encode(s)
		if got, want := string(Quote(nil, s)), string(bytes.TrimRight(b.Bytes(), "\n")); got != want {
			t.Errorf("Quote(%q) = %s, want %s", s, got, want)
		}
	}
	dst := make([]byte, 0, 64)
	if n := testing.AllocsPerRun(100, func() { dst = Quote(dst[:0], "a\"b\nc") }); n != 0 {
		t.Errorf("Quote allocates %v times", n)
	}
}
