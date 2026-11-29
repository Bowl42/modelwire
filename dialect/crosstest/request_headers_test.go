package crosstest

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
)

// RequestHeaders are the headers every request a dialect renders carries, whatever its operation and
// content; a header only some operations send (DashScope's X-DashScope-Async on a job's creation, an
// Accept for streams) is not one. Paths lists at least one path per dialect, relative to its base.
func TestRequestHeadersAndPaths(t *testing.T) {
	json := http.Header{"Accept": {"application/json"}}
	version := http.Header{"Anthropic-Version": {"2023-06-01"}}
	want := map[string]http.Header{
		"anthropic.files": version, "anthropic.messages": version, "anthropic.models": version, "anthropic.count_tokens": version,
		"bedrock.ai21_jamba": json, "bedrock.cohere_embed": json, "bedrock.mistral_chat_completion": json,
		"bedrock.openai_chat_completions": json, "bedrock.stability_images": json,
		"bedrock.titan_multimodal_embeddings": json, "bedrock.titan_text_embeddings": json,
		"bedrock.twelvelabs_pegasus": json, "bedrock.writer_palmyra": json,
		"volcspeech.asr_flash": {"X-Api-Sequence": {"-1"}},
	}
	for _, n := range dialect.Names() {
		d, err := dialect.Lookup[dialect.Dialect](n)
		if err != nil {
			t.Fatal(err)
		}
		got := d.RequestHeaders()
		if w := want[n]; len(got) != len(w) || (len(w) > 0 && !reflect.DeepEqual(got, w)) {
			t.Errorf("%s: %v, want %v", n, got, w)
		}
		got.Set("X-Changed", "1")
		if d.RequestHeaders().Get("X-Changed") != "" {
			t.Errorf("%s: RequestHeaders is shared", n)
		}
		paths := d.Paths()
		if len(paths) == 0 {
			t.Errorf("%s: no paths", n)
		}
		for _, p := range paths {
			if strings.HasPrefix(p, "/") || strings.Contains(p, "?") {
				t.Errorf("%s: path %q", n, p)
			}
		}
	}
}
