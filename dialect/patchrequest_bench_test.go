package dialect_test

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/patch"
)

// BenchmarkPatchRequest swaps the model of a 1 MB chat request and reads the spliced body once.
func BenchmarkPatchRequest(b *testing.B) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	body := append([]byte(`{"model":"gpt-x","messages":"`), append(bytes.Repeat([]byte("x"), 1<<20), `"}`...)...)
	p := patch.New(patch.Model("gpt-y"))
	buf := make([]byte, 32<<10)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		sp, err := p.Request(a, "application/json", body)
		if err != nil {
			b.Fatal(err)
		}
		r := sp.Reader()
		for {
			if _, err := r.Read(buf); err != nil {
				break
			}
		}
	}
}
