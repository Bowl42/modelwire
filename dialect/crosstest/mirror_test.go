package crosstest

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/patch"
)

// MirrorReasoning writes a delta's reasoning in every member clients read it from, the upstream's bytes
// as they came; a delta without reasoning, or with an empty one, is left as it is.
func TestMirrorReasoning(t *testing.T) {
	a := chatAPI(t, "openai.chat_completions")
	chunk := func(delta string) string {
		return `data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":` + delta + `,"finish_reason":null}]}` + "\n\n"
	}
	for in, want := range map[string]string{
		`{"reasoning_content":"Think \"a\""}`: `{"reasoning_content":"Think \"a\"","reasoning":"Think \"a\"","reasoning_details":[{"type":"reasoning.text","text":"Think \"a\""}]}`,
		`{"reasoning":"b"}`:                   `{"reasoning":"b","reasoning_content":"b","reasoning_details":[{"type":"reasoning.text","text":"b"}]}`,
		`{"reasoning_details":[{"type":"reasoning.text","text":"c","index":0}]}`:       `{"reasoning_details":[{"type":"reasoning.text","text":"c","index":0}],"reasoning_content":"c","reasoning":"c"}`,
		`{"reasoning":"d","reasoning_details":[{"type":"reasoning.text","text":"d"}]}`: `{"reasoning":"d","reasoning_details":[{"type":"reasoning.text","text":"d"}],"reasoning_content":"d"}`,
		`{"content":"e"}`:          `{"content":"e"}`,
		`{"reasoning_content":""}`: `{"reasoning_content":""}`,
	} {
		stream := chunk(in) + chunk(in) + "data: [DONE]\n\n"
		out, _, _, err := rawRead(a, []byte(stream), patch.New(patch.MirrorReasoning()))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(out), `"delta":`+want); got != 2 {
			t.Errorf("%s: got\n%s\nwant delta %s", in, out, want)
		}
		// and as a body
		body := []byte(`{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"message":` + in + `,"finish_reason":"stop"}]}`)
		pb, err := patch.New(patch.MirrorReasoning()).Body(a, nil, body)
		if err != nil || !bytes.Contains(pb, []byte(`"message":`+want)) {
			t.Errorf("%s: body %s (%v)", in, pb, err)
		}
	}
}
