package crosstest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// A key is a key whatever escapes it is written with: every stream sample with its usage, model and
// count keys written with an escape (the first letter as \u00XX) reads as the sample does: the same
// facts on every event and the same usage.
func TestEscapedKeys(t *testing.T) {
	keys := []string{"usage", "usageMetadata", "model", "modelVersion", "prompt_tokens", "completion_tokens",
		"input_tokens", "output_tokens", "promptTokenCount", "candidatesTokenCount", "type", "finish_reason", "finishReason"}
	for _, d := range chats(t) {
		if d.streams == nil {
			continue
		}
		a, err := dialect.Lookup[rawReading](d.name)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range d.chatDialect.streams {
			text := read(t, s.file)
			esc := text
			for _, k := range keys {
				esc = bytes.ReplaceAll(esc, []byte(`"`+k+`"`), []byte(fmt.Sprintf(`"\u%04x%s"`, k[0], k[1:])))
			}
			if bytes.Equal(esc, text) {
				continue
			}
			want, wr := rawFacts(a, framed(t, s, text))
			got, gr := rawFacts(a, framed(t, s, esc))
			if len(got) != len(want) {
				t.Errorf("%s %s: %d events, want %d", d.name, s.file, len(got), len(want))
				continue
			}
			for i := range got {
				if df := otherFacts(want[i], got[i]); df != "" || want[i].Usage != got[i].Usage || (want[i].Model == nil) != (got[i].Model == nil) {
					t.Errorf("%s %s event %d: %s usage %v/%v model %q/%q", d.name, s.file, i, df, want[i].Usage, got[i].Usage, want[i].Model, got[i].Model)
					break
				}
			}
			if !sameCounts(gr.Usage(), wr.Usage()) || gr.UsageStatus() != wr.UsageStatus() {
				t.Errorf("%s %s: usage %+v %s, want %+v %s", d.name, s.file, gr.Usage(), gr.UsageStatus(), wr.Usage(), wr.UsageStatus())
			}
		}
	}
}

// A whole body with an escaped usage key: its usage is read, and a patch of the usage object reaches it.
func TestEscapedKeysBody(t *testing.T) {
	body := []byte(`{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}],` +
		`"\u0075sage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3,"billing":{"x":1}}}`)
	a, err := dialect.Lookup[interface {
		ScanResponse(body []byte, opts ...dialect.ReadOption) (*dialect.RawResponse, error)
	}]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.ScanResponse(body, dialect.WithPatch(patch.New(patch.Delete(patch.Usage, "billing"))))
	if err != nil {
		t.Fatal(err)
	}
	if u := r.Usage(); u.InputTokens != 2 || u.OutputTokens != 1 || r.UsageStatus() != neutral.UsageReported {
		t.Errorf("usage %+v %s", u, r.UsageStatus())
	}
	if bytes.Contains(r.Body(), []byte("billing")) {
		t.Errorf("the patch missed the usage: %s", r.Body())
	}
}

// A stream event with an escaped usage key: a patch of the usage object reaches it.
func TestEscapedKeysStreamPatch(t *testing.T) {
	stream := `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"\u0075sage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3,"billing":{"x":1}}}` + "\n\n" +
		"data: [DONE]\n\n"
	a, err := dialect.Lookup[rawReading]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	raw := a.NewRawStream(strings.NewReader(stream), dialect.WithPatch(patch.New(patch.Delete(patch.Usage, "billing"))))
	var w bytes.Buffer
	rw := a.(interface {
		NewRawWriter(io.Writer) *dialect.RawWriter
	}).NewRawWriter(&w)
	for raw.Next() {
		if err := rw.WriteEvent(raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil || raw.Usage().InputTokens != 2 || raw.UsageStatus() != neutral.UsageReported {
		t.Fatalf("%v: usage %+v %s", err, raw.Usage(), raw.UsageStatus())
	}
	if bytes.Contains(w.Bytes(), []byte("billing")) {
		t.Errorf("the patch missed the usage: %s", w.Bytes())
	}
}

// Keys whose text needs escapes (a quote, a backslash, a control byte, a backslash that reads as an
// escape) are members of their own, kept as written: an assembled response is valid JSON with each.
func TestEscapedKeysAssembled(t *testing.T) {
	odd := []string{`a\"b`, `a\\b`, `a\u0001`, `\u005cu0069d`, `\u005cu0063ontent`}
	var extra strings.Builder
	for i, k := range odd {
		fmt.Fprintf(&extra, `,"%s":%d`, k, i)
	}
	stream := `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m"` + extra.String() +
		`,"choices":[{"index":0,"delta":{"role":"assistant","content":"A"` + extra.String() + `},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"B"},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	a, err := dialect.Lookup[rawReading]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.(interface {
		AssembleRaw(*dialect.RawStream) (*dialect.RawResponse, error)
	}).AssembleRaw(a.NewRawStream(strings.NewReader(stream)))
	if err != nil {
		t.Fatal(err)
	}
	body := r.Body()
	if !json.Valid(body) || !bytes.Contains(body, []byte(`"content":"AB"`)) {
		t.Fatalf("assembled %s", body)
	}
	for _, k := range odd {
		if n := bytes.Count(body, []byte(`"`+k+`":`)); n != 2 {
			t.Errorf("key %s written %d times, want 2: %s", k, n, body)
		}
	}
}
