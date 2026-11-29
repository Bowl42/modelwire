package generatecontent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
)

// sameJSON reports whether two JSON texts are the same value, members in any order.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("%v: %s", err, a)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return reflect.DeepEqual(x, y)
}

func assemble(t *testing.T, stream []byte) ([]byte, error) {
	t.Helper()
	r, err := GenerateContent.AssembleRaw(GenerateContent.NewRawStream(bytes.NewReader(stream)))
	if err != nil {
		return nil, err
	}
	return r.Body(), nil
}

// events writes chunks as server-sent events (alt=sse).
func events(chunks ...string) []byte {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString("data: " + c + "\n\n")
	}
	return []byte(b.String())
}

// The sample streams assemble into the GenerateContentResponse a call that does not stream answers with,
// as the reference gives it. No sample of a whole answer is the same answer as a sample stream, so the
// bodies are written out: the text pieces of each part joined, the grounding chunks and supports of every
// chunk, the last usage. Both framings (alt=sse, and the JSON array without it) assemble alike.
func TestAssembledSamples(t *testing.T) {
	for _, c := range []struct{ file, want string }{
		{"testdata/stream.sse", `{"candidates":[{"content":{"role":"model","parts":[
			{"text":"**Planning the lookup**\n\nThe user asks for weather in two cities. I will call the tool for each.","thought":true},
			{"text":"Let me check both cities.","thoughtSignature":"EqQBCqEBAdHtim9"},
			{"functionCall":{"id":"7xq2p9ab","name":"get_weather","args":{"city":"Paris"}},"thoughtSignature":"CiIBAdHtim8kX"},
			{"functionCall":{"id":"k3m8z1cd","name":"get_weather","args":{"city":"Berlin"}}}]},
			"finishReason":"STOP","index":0}],
			"usageMetadata":{"promptTokenCount":87,"candidatesTokenCount":41,"totalTokenCount":243,"thoughtsTokenCount":115,
			"promptTokensDetails":[{"modality":"TEXT","tokenCount":87}]},
			"modelVersion":"gemini-3.6-flash","responseId":"x2Uh7aBcD"}`},
		{"testdata/stream_grounding.sse", `{"candidates":[{"content":{"role":"model","parts":[{"text":"Spain won Euro 2024, beating England 2-1."}]},
			"index":0,"finishReason":"STOP","finishMessage":"Model generated a complete answer.",
			"safetyRatings":[{"category":"HARM_CATEGORY_HATE_SPEECH","probability":"NEGLIGIBLE"}],
			"citationMetadata":{"citationSources":[{"startIndex":0,"endIndex":20,"uri":"https://example.com/euro"}]},
			"groundingMetadata":{"webSearchQueries":["UEFA Euro 2024 winner","euro 2024 final score"],
				"searchEntryPoint":{"renderedContent":"<div>search</div>"},
				"groundingChunks":[{"web":{"uri":"https://vertexaisearch.cloud.google.com/grounding-api-redirect/1","title":"uefa.com"}},
					{"web":{"uri":"https://vertexaisearch.cloud.google.com/grounding-api-redirect/2","title":"bbc.com"}}],
				"groundingSupports":[{"segment":{"startIndex":0,"endIndex":20,"text":"Spain won Euro 2024,"},"groundingChunkIndices":[0]},
					{"segment":{"startIndex":21,"endIndex":41,"text":"beating England 2-1."},"groundingChunkIndices":[1]}]}}],
			"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":11,"toolUsePromptTokenCount":140,"totalTokenCount":163},
			"modelVersion":"gemini-2.5-flash","responseId":"gR0uNdEd"}`},
	} {
		t.Run(c.file, func(t *testing.T) {
			b, err := os.ReadFile(c.file)
			if err != nil {
				t.Fatal(err)
			}
			got, err := assemble(t, b)
			if err != nil {
				t.Fatal(err)
			}
			if !sameJSON(t, got, []byte(c.want)) {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
			// the same chunks as one JSON array
			var chunks []string
			for _, l := range strings.Split(string(b), "\n") {
				if d, ok := strings.CutPrefix(l, "data: "); ok {
					chunks = append(chunks, d)
				}
			}
			arr, err := assemble(t, []byte("["+strings.Join(chunks, ",\n")+"]"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(arr, got) {
				t.Errorf("as a JSON array:\n%s\nas events:\n%s", arr, got)
			}
		})
	}
}

// Text pieces join as the stream decoder joins them: a piece continues the text part before it of the
// same kind, unless both are signed; any other part, or a text part with members of its own, stands
// alone. Candidates are merged by their index, a null does not replace a value, usage is the last chunk's.
func TestAssembledChunks(t *testing.T) {
	for _, c := range []struct {
		name   string
		chunks []string
		want   string
	}{
		{"signed pieces start parts; a thought and a text are two", []string{
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"a","thought":true,"thoughtSignature":"s1"}]}}]}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"b","thought":true,"thoughtSignature":"s2"}]}}]}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"c"},{"text":"d","thoughtSignature":"s3"}]},"finishReason":"STOP"}]}`,
		}, `{"candidates":[{"content":{"role":"model","parts":[{"text":"a","thought":true,"thoughtSignature":"s1"},
			{"text":"b","thought":true,"thoughtSignature":"s2"},{"text":"cd","thoughtSignature":"s3"}]},"finishReason":"STOP"}]}`},
		{"a text part with members of its own, and code, stand alone", []string{
			`{"candidates":[{"content":{"parts":[{"text":"a"},{"text":"b","thought":false}]}}]}`,
			`{"candidates":[{"content":{"parts":[{"executableCode":{"language":"PYTHON","code":"1"}},{"text":"c"}]}}]}`,
			`{"candidates":[{"content":{"parts":[{"text":"d"}]},"finishReason":"STOP"}]}`,
		}, `{"candidates":[{"content":{"parts":[{"text":"a"},{"text":"b","thought":false},{"executableCode":{"language":"PYTHON","code":"1"}},
			{"text":"cd"}]},"finishReason":"STOP"}]}`},
		{"candidates by index; null kept out; the last usage", []string{
			`{"candidates":[{"index":1,"content":{"parts":[{"text":"x"}]}},{"index":0,"content":{"parts":[{"text":"a"}]},"finishReason":null}],"usageMetadata":{"promptTokenCount":1,"totalTokenCount":1}}`,
			`{"candidates":[{"index":0,"content":{"parts":[{"text":"b"}]},"finishReason":"STOP"},{"index":1,"content":{"parts":[{"text":"y"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":4,"totalTokenCount":5}}`,
		}, `{"candidates":[{"index":0,"content":{"parts":[{"text":"ab"}]},"finishReason":"STOP"},{"index":1,"content":{"parts":[{"text":"xy"}]},"finishReason":"MAX_TOKENS"}],
			"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":4,"totalTokenCount":5}}`},
		{"a blocked prompt", []string{
			`{"promptFeedback":{"blockReason":"SAFETY","safetyRatings":[{"category":"HARM_CATEGORY_HARASSMENT","probability":"HIGH"}]},"usageMetadata":{"promptTokenCount":4,"totalTokenCount":4},"modelVersion":"m"}`,
		}, `{"promptFeedback":{"blockReason":"SAFETY","safetyRatings":[{"category":"HARM_CATEGORY_HARASSMENT","probability":"HIGH"}]},"usageMetadata":{"promptTokenCount":4,"totalTokenCount":4},"modelVersion":"m"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := assemble(t, events(c.chunks...))
			if err != nil {
				t.Fatal(err)
			}
			if !sameJSON(t, got, []byte(c.want)) {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

// A stream that ends before a finish reason has no body.
func TestAssembledCut(t *testing.T) {
	_, err := assemble(t, events(`{"candidates":[{"content":{"parts":[{"text":"a"}]}}]}`))
	if !errors.Is(err, dialect.ErrTruncated) {
		t.Errorf("%v, want ErrTruncated", err)
	}
}
