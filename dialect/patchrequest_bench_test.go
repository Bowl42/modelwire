package dialect_test

import (
	"bytes"
	"strconv"
	"strings"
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

// BenchmarkPatchRequestReads patches a 4 KB chat request as a gateway does that leaves its own scan of
// the body to the patch: the model required and swapped, stream_options added where absent, thinking and
// stream captured.
func BenchmarkPatchRequestReads(b *testing.B) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	body := []byte(`{"model":"gpt-x","stream":true,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"` +
		string(bytes.Repeat([]byte("x"), 4<<10)) + `"}]}`)
	p := patch.New(patch.Model("gpt-y"), patch.Require("model"), patch.Capture("thinking"), patch.Capture("stream"),
		patch.SetIfAbsent(patch.Request, "stream_options", []byte(`{"include_usage":true}`)))
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		sp, err := p.Request(a, "application/json", body)
		if err != nil {
			b.Fatal(err)
		}
		if v, ok := sp.Captured("thinking"); !ok || len(v) == 0 {
			b.Fatal("no thinking")
		}
	}
}

// conversation is a chat request as a coding agent sends it each turn: the whole conversation again
// (about size bytes of earlier turns, their text not ASCII), and a short last message.
func conversation(size int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"model":"gpt-x","stream":true,"messages":[`)
	turn := `{"role":"user","content":"` + strings.Repeat("Ünïcödé text of an earlier turn — ", 20) + `"},`
	for b.Len() < size {
		b.WriteString(turn)
	}
	b.WriteString(`{"role":"user","content":"go on"}]}`)
	return b.Bytes()
}

// BenchmarkPatchConversation patches such requests as a gateway does on each: one patch compiled ahead
// (the model required, stream set first, stream_options added first where absent), the model bound per
// request (WithModel).
func BenchmarkPatchConversation(b *testing.B) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	base := patch.New(patch.Require("model"), patch.Set(patch.Request, "stream", []byte("true")).First(),
		patch.SetIfAbsent(patch.Request, "stream_options", []byte(`{"include_usage":true}`)).First())
	for _, size := range []int{4 << 10, 64 << 10, 512 << 10} {
		body := conversation(size)
		b.Run(strconv.Itoa(size>>10)+"KB", func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				sp, err := base.WithModel("gpt-y").Request(a, "application/json", body)
				if err != nil {
					b.Fatal(err)
				}
				if sp.Len() < int64(len(body)) {
					b.Fatal("shorter")
				}
			}
		})
	}
}

// BenchmarkPatchConversationFixed is BenchmarkPatchConversation's cost apart from the body's size: the
// same patch on a request with no messages to skip, the model bound ahead.
func BenchmarkPatchConversationFixed(b *testing.B) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	p := patch.New(patch.Require("model"), patch.Set(patch.Request, "stream", []byte("true")).First(),
		patch.SetIfAbsent(patch.Request, "stream_options", []byte(`{"include_usage":true}`)).First()).WithModel("gpt-y")
	body := []byte(`{"model":"gpt-x","stream":true,"messages":[]}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := p.Request(a, "application/json", body); err != nil {
			b.Fatal(err)
		}
	}
}
