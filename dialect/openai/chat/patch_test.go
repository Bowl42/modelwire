package chat

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/patch"

	"github.com/Bowl42/modelwire/internal/dialecttest"
)

func TestPassthrough(t *testing.T) {
	c := codec{}
	for _, f := range []string{"response.json", "response_deepseek.json", "response_openrouter_reasoning.json", "response_choices.json"} {
		t.Run(f, func(t *testing.T) { dialecttest.PatchedBody(t, c, dialecttest.Read(t, "testdata/"+f)) })
	}
	for _, f := range []string{"stream.sse", "stream_deepseek.sse", "stream_openrouter_reasoning.sse"} {
		t.Run(f, func(t *testing.T) { dialecttest.PatchedStream(t, c, dialecttest.Read(t, "testdata/"+f)) })
	}
}

// idMapper maps gen- ids to resp- ids.
type idMapper struct{}

func (idMapper) Map(dst, id []byte) []byte {
	if rest, ok := bytes.CutPrefix(id, []byte("gen-")); ok {
		return append(append(dst, "resp-"...), rest...)
	}
	return append(dst, id...)
}

// A caller's own policy, with the generic tools: the model renamed, ids mapped, a reported cost and its
// details removed from the usage, a member set on every chunk, a member renamed, and an extension written
// into the final usage only.
func TestPassthroughEdits(t *testing.T) {
	stream := dialecttest.Read(t, "testdata/stream_openrouter_reasoning.sse")
	p := patch.New(patch.Model("my-model"), patch.ID(idMapper{}),
		patch.Delete(patch.Usage, "cost"), patch.Delete(patch.Usage, "cost_details"),
		patch.Set(patch.Response, "system_fingerprint", []byte(`"fp_1"`)),
		patch.Rename(patch.Message, "reasoning", "reasoning_content"))
	var out bytes.Buffer
	raw := Completions.ReadRaw(&http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(stream))}, dialect.WithPatch(p))
	w := Completions.NewRawWriter(&out)
	for raw.Next() {
		if raw.Facts().FinalUsage {
			u := raw.Usage()
			if err := raw.AddUsage(patch.Member{Name: "charged", Value: fmt.Appendf(nil, `{"tokens":%d}`, u.InputTokens+u.OutputTokens)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Write(raw.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, bad := range []string{`"gen-1"`, `"cost"`, `"cost_details"`, `"anthropic/claude"`, `"reasoning":`} {
		if strings.Contains(got, bad) {
			t.Errorf("%s is still there:\n%s", bad, got)
		}
	}
	for want, n := range map[string]int{`"resp-1"`: 5, `"model":"my-model"`: 5, `"system_fingerprint":"fp_1"`: 5,
		`"charged":{"tokens":196}`: 1, `"reasoning_content":`: 2} {
		if c := strings.Count(got, want); c != n {
			t.Errorf("%s is there %d times, want %d:\n%s", want, c, n, got)
		}
	}
}
