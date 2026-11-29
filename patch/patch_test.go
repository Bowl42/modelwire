package patch_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openrouter"
	"github.com/Bowl42/modelwire/patch"
)

// orBody is an OpenRouter Chat Completions answer: its ids, provider stamp, reasoning and usage cost.
var orBody = []byte(`{"id":"gen-123","provider":"Upstream","model":"upstream/model","object":"chat.completion",` +
	`"choices":[{"index":0,"native_finish_reason":"stop","message":{"role":"assistant","content":"Hi","reasoning":"think"},` +
	`"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4,"cost":0.1,"is_byok":false}}`)

// A patch compiled once and bound to a model by WithModel patches exactly as one compiled with the model;
// the patch it was made from stays as it was.
func TestWithModel(t *testing.T) {
	opts := []patch.Option{patch.ID(openrouter.IDs{Prefix: "chatcmpl-"}), openrouter.Unstamp(), patch.MirrorReasoning(),
		patch.Rename(patch.Choice, "logprobs", "lp"), patch.Set(patch.Usage, "charge", []byte(`"0.2"`))}
	base := patch.New(opts...)
	for _, id := range []string{"served-model", `a "quoted" model`, string(bytes.Repeat([]byte("m"), 100))} {
		want, err := patch.New(append(opts, patch.Model(id))...).Body(chat.Completions, nil, orBody)
		if err != nil {
			t.Fatal(err)
		}
		got, err := base.WithModel(id).Body(chat.Completions, nil, orBody)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("WithModel(%q):\n%s\nwant\n%s", id, got, want)
		}
		if !bytes.Contains(got, []byte(`"id":"chatcmpl-123"`)) || bytes.Contains(got, []byte("provider")) || !bytes.Contains(got, []byte(`"charge":"0.2"`)) {
			t.Errorf("WithModel(%q) lost the patch's other changes: %s", id, got)
		}
	}
	// the base keeps the upstream's model; a model bound and then unbound keeps it too
	for name, p := range map[string]*patch.Patch{"base": base, "unbound": base.WithModel("x").WithModel("")} {
		out, err := p.Body(chat.Completions, nil, orBody)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(out, []byte(`"model":"upstream/model"`)) {
			t.Errorf("%s: the model changed: %s", name, out)
		}
	}
	// a nil patch bound to a model only replaces the model
	out, err := (*patch.Patch)(nil).WithModel("m").Body(chat.Completions, nil, orBody)
	if err != nil {
		t.Fatal(err)
	}
	if want := bytes.Replace(orBody, []byte(`"upstream/model"`), []byte(`"m"`), 1); !bytes.Equal(out, want) {
		t.Errorf("nil.WithModel:\n%s\nwant\n%s", out, want)
	}
	// an error New found stays with the patches bound from it
	bad := patch.New(patch.Set(patch.Usage, "x", []byte("{")))
	if bad.WithModel("m").Err() == nil {
		t.Error("WithModel dropped the patch's error")
	}
}

// Edits of several kinds, given interleaved and joined, compile as given: each kind's edits, the later of
// two for one member holding.
func TestNewEdits(t *testing.T) {
	p := patch.New(
		patch.Delete(patch.Usage, "cost"),
		patch.Join(patch.Set(patch.Response, "tier", []byte(`"gold"`)), patch.Join(patch.Delete(patch.Choice, "native_finish_reason"))),
		patch.Rename(patch.Usage, "total_tokens", "total"),
		patch.Set(patch.Response, "tier", []byte(`"silver"`)),
		patch.Delete(patch.Response, "provider"),
		patch.Set(patch.Usage, "is_byok", nil), // a set without a value deletes
	)
	out, err := p.Body(chat.Completions, nil, orBody)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"gen-123","model":"upstream/model","object":"chat.completion",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"Hi","reasoning":"think"},` +
		`"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total":4},"tier":"silver"}`
	if string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
}

// Compiling a gateway's patch takes a few allocations; binding a model to one compiled takes one.
func TestPatchAllocations(t *testing.T) {
	if testing.Short() {
		t.Skip("allocation budgets")
	}
	ids := patch.ID(openrouter.IDs{Prefix: "chatcmpl-"})
	if n := testing.AllocsPerRun(100, func() {
		patch.New(patch.Model("served-model"), ids, openrouter.Unstamp(), patch.MirrorReasoning())
	}); n > 3 {
		t.Errorf("New: %v allocations; budget 3 (the patch, its kinds, its deletes)", n)
	}
	if n := testing.AllocsPerRun(100, func() { patch.New(patch.Model("served-model")) }); n > 1 {
		t.Errorf("New(Model): %v allocations; budget 1", n)
	}
	base := patch.New(ids, openrouter.Unstamp(), patch.MirrorReasoning())
	if n := testing.AllocsPerRun(100, func() { base.WithModel("served-model") }); n > 1 {
		t.Errorf("WithModel: %v allocations; budget 1", n)
	}
}

func BenchmarkPatchPerRequest(b *testing.B) {
	body, err := os.ReadFile("../dialect/openai/chat/testdata/response_openrouter_reasoning.json")
	if err != nil {
		b.Fatal(err)
	}
	ids := patch.ID(openrouter.IDs{Prefix: "chatcmpl-"})
	var buf []byte
	b.Run("built", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			p := patch.New(patch.Model("served-model"), ids, openrouter.Unstamp(), patch.MirrorReasoning())
			if buf, err = p.Body(chat.Completions, buf, body); err != nil {
				b.Fatal(err)
			}
		}
	})
	base := patch.New(ids, openrouter.Unstamp(), patch.MirrorReasoning())
	b.Run("reused", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if buf, err = base.WithModel("served-model").Body(chat.Completions, buf, body); err != nil {
				b.Fatal(err)
			}
		}
	})
}
