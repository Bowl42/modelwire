package wire

import (
	"encoding/json"
	"testing"
	"unicode"
)

// VisibleText decides on text as written as VisibleString does on it decoded.
func TestVisibleText(t *testing.T) {
	for text, want := range map[string]bool{
		``: false, ` `: false, `\n\t\r\b\f`: false, `\u0020\u00a0\u2028\u3000`: false, `\u200b`: false,
		`\ufeff`: false, `\u200d\u2060\u00ad`: false, `\u0000\u001f\u007f\u0085`: false, `\udb40\udc01`: false,
		"\u200b \ufeff": false, "\u00a0\u3000": false, "\x7f": false,
		`a`: true, `\"`: true, `\\`: true, `\/`: true, "é": true, `\u00e9`: true, `\u00E9`: true, `\ud83d\ude00`: true,
		"\U0001F600": true, `\ud800`: true, `\udc00 `: true, ` \n\u200b.`: true, `\u200bx`: true,
		"\xff": true, `\`: true, `\x`: true, `\u12`: true, `\uzzzz`: true,
	} {
		if got := VisibleText([]byte(text)); got != want {
			t.Errorf("VisibleText(%q) = %v, want %v", text, got, want)
		}
		var s string
		if json.Unmarshal([]byte(`"`+text+`"`), &s) == nil {
			if got := VisibleString(s); got != want {
				t.Errorf("VisibleString(%q) (decoded from %q) = %v, want %v", s, text, got, want)
			}
		}
	}
}

// shown's ranges decided without a lookup agree with the definition, for every character.
func TestShownEveryRune(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		want := !unicode.IsSpace(r) && !unicode.IsControl(r) && !unicode.Is(unicode.Cf, r)
		if shown(r) != want {
			t.Fatalf("shown(%U) = %v, want %v", r, !want, want)
		}
	}
}

func TestVisibleTextAllocates(t *testing.T) {
	b := []byte(`\u200b \n\ud83d\ude00`)
	if n := testing.AllocsPerRun(100, func() { VisibleText(b) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

func BenchmarkVisibleText(b *testing.B) {
	for name, text := range map[string]string{"ascii": "Hello", "newline": `\n\nHello`, "zwsp": `\u200b\u200b\u200b`} {
		d := []byte(text)
		b.Run(name, func(b *testing.B) {
			for range b.N {
				VisibleText(d)
			}
		})
	}
}
