package jsonscan

import (
	"encoding/json"
	"strings"
	"testing"
)

// OneValue is encoding/json's Valid but for escapes in strings, which it does not check.
func TestOneValue(t *testing.T) {
	for _, s := range []string{
		`{}`, `[]`, ` {"a":1} `, `{"a":[1,2,{"b":null}],"c":"x\"y","d":-0.5e+3,"e":true,"f":false}`, `[DONE]`, `"s"`, `0`, `[[[]]]`,
		`{}{}`, `{"a":1}{}`, `{"x":0"}{"}`, `{"a":1,}`, `{"a"}`, `{"a":}`, `[1,]`, `{"a":1]`, `[1}`, `01`, `1.`, `-`, `1e`, `tru`, `nul`,
		`{"a":1 "b":2}`, `{,}`, `[,1]`, ``, ` `, `{"a":"`, `{"a":1`, `[` + `"x"` + `]`, `{"a":"\\"}`, `{"a":"\\\"}"}`,
	} {
		want := json.Valid([]byte(s))
		if s == `[DONE]` {
			want = false
		}
		if got := OneValue([]byte(s)); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
	deep := make([]byte, 0, 400)
	for range 200 {
		deep = append(deep, '[')
	}
	for range 200 {
		deep = append(deep, ']')
	}
	if !OneValue(deep) || OneValue(deep[:399]) {
		t.Error("nesting past the frame's stack")
	}
}

func FuzzOneValue(f *testing.F) {
	for _, s := range []string{`{"a":[1,{"b":"c"}]}`, `{"x":0"}{"}`, `[1,2]`, `{}{}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if OneValue([]byte(s)) && !json.Valid([]byte(s)) && !strings.ContainsFunc(s, func(r rune) bool { return r == '\\' || r < 0x20 }) {
			// escapes and control characters in strings are not checked; anything else is
			t.Errorf("%q: one value, but not JSON", s)
		}
		if !OneValue([]byte(s)) && json.Valid([]byte(s)) {
			t.Errorf("%q: valid JSON refused", s)
		}
	})
}

// A string is read to its closing quote wherever an escape falls: before, across and after each 8-byte
// word and the 64 bytes read word by word, as encoding/json reads it.
func TestOneValueStringBoundaries(t *testing.T) {
	for _, esc := range []string{`\\`, `\"`, `\n`, `\u0022`, `\\\"`} {
		for n := 0; n < 80; n++ {
			// an input cut after the escape or within it, the string unterminated
			for _, cut := range []string{`"` + strings.Repeat("a", n) + esc, `"` + strings.Repeat("a", n) + `\`} {
				if OneValue([]byte(`{"k":`+cut)) || OneValue([]byte(`[`+cut)) {
					t.Errorf("%q: an unterminated string read as one value", cut)
				}
			}
			for _, tail := range []string{"", "x", `\`, `"`} {
				str := `"` + strings.Repeat("a", n) + esc + tail + `"`
				for _, doc := range []string{"{" + str + ":1}", `{"k":` + str + `}`, "[" + str + "]"} {
					if got, want := OneValue([]byte(doc)), json.Valid([]byte(doc)); got != want {
						t.Errorf("%q: one value %v, valid %v", doc, got, want)
					}
				}
			}
		}
	}
}

// oneValueEvents are events a stream commits on: a Chat Completions finish chunk and usage chunk, a
// Messages message_delta.
var oneValueEvents = [][]byte{
	[]byte(`{"id":"chatcmpl-B9MHDbslfkBeAs8l4bebGdFOJ6PeG","object":"chat.completion.chunk","created":1741570283,"model":"gpt-4o-2024-08-06","service_tier":"default","system_fingerprint":"fp_eb9dce56a8","choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}],"usage":null}`),
	[]byte(`{"id":"chatcmpl-B9MHDbslfkBeAs8l4bebGdFOJ6PeG","object":"chat.completion.chunk","created":1741570283,"model":"gpt-4o-2024-08-06","service_tier":"default","system_fingerprint":"fp_eb9dce56a8","choices":[],"usage":{"prompt_tokens":1117,"completion_tokens":46,"total_tokens":1163,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}}}`),
	[]byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"input_tokens":10,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":290}}`),
}

// BenchmarkOneValue reads the events by JSON's grammar, as a stream reads each event it commits on.
func BenchmarkOneValue(b *testing.B) {
	n := 0
	for _, e := range oneValueEvents {
		n += len(e)
	}
	b.SetBytes(int64(n))
	for b.Loop() {
		for _, e := range oneValueEvents {
			if !OneValue(e) {
				b.Fatal("not one")
			}
		}
	}
}

// Find reads a member named twice as a decoder does: the last.
func TestFindLast(t *testing.T) {
	for b, want := range map[string]string{`{"a":1,"a":2}`: "2", `{"a":1,"b":0,"a":null}`: "null", `{"a":1}`: "1"} {
		if v, ok := Find([]byte(b), "a"); !ok || string(v) != want {
			t.Errorf("%s: %s %v", b, v, ok)
		}
	}
}
