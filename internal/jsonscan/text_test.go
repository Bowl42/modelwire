package jsonscan

import "testing"

// SameText compares text decoded: escapes, surrogate pairs and raw UTF-8 alike, allocating nothing.
func TestSameText(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{`content`, `content`, true}, {`content`, `contents`, false}, {`a`, `b`, false},
		{`\u0063`, `c`, true}, {`\u0063`, `C`, false}, {`\/`, `/`, true}, {`\n`, "\n", true},
		{`\ud83d\udc4b`, `👋`, true}, {`\ud83d\udc4b`, `\uD83D\uDC4B`, true}, {`é`, `\u00e9`, true},
		{`\u00e9`, `\u00e8`, false}, {`\x`, `\x`, true}, {`\x`, `x`, false}, {`\u12`, `\u12`, true},
		{`ab\u0063`, `ab`, false},
	} {
		if got := SameText([]byte(c.a), []byte(c.b)); got != c.same {
			t.Errorf("%s, %s: %v", c.a, c.b, got)
		}
		if got := SameText([]byte(c.b), []byte(c.a)); got != c.same {
			t.Errorf("%s, %s: %v", c.b, c.a, got)
		}
	}
	a, b := []byte(`\u0063ontent\ud83d\udc4b`), []byte(`content👋`)
	if n := testing.AllocsPerRun(100, func() { _ = SameText(a, b) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

// IsName reads escapes in the key; Is compares as written.
func TestIsName(t *testing.T) {
	for key, want := range map[string]bool{`content`: true, `\u0063ontent`: true, `cont\u0065nt`: true,
		`contents`: false, `\u0063ontents`: false, `conten`: false, `\u0043ontent`: false} {
		if got := IsName([]byte(key), "content"); got != want {
			t.Errorf("%s: %v", key, got)
		}
	}
	if Is([]byte(`\u0063ontent`), "content") {
		t.Error("Is read an escape")
	}
	key := []byte(`\u0063ontent`)
	if n := testing.AllocsPerRun(100, func() { _ = IsName(key, "content") }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}
