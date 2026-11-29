package generatecontent

import (
	"bytes"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A stream's citations are the body's: the stream decoder places a grounding support or a citation source
// on a text part as the body's decoder places it on the assembled answer. A support naming no part
// (segment.partIndex absent, as proto3 JSON leaves out 0) and a citation source go to the answer's one text
// part, so to none where the answer has several, whatever the stream had when they came.
func TestStreamCitationsAgreeWithBody(t *testing.T) {
	web := `"groundingChunks":[{"web":{"uri":"https://example.com/a","title":"a"}}]`
	support := func(partIndex string) string {
		return `"groundingSupports":[{"segment":{` + partIndex + `"startIndex":0,"endIndex":1,"text":"A"},"groundingChunkIndices":[0]}]`
	}
	chunk := func(parts, extra string) string {
		c := `{"candidates":[{"content":{"parts":[` + parts + `],"role":"model"},"index":0` + extra + `}],"modelVersion":"m","responseId":"r"}`
		return "data: " + c + "\n\n"
	}
	code := `{"executableCode":{"language":"PYTHON","code":"print(1)"}}`
	stop := `,"finishReason":"STOP"`
	for _, c := range []struct {
		name   string
		stream string
		cited  []int // citations per text part, in order
	}{
		{"unindexed support, several text parts",
			chunk(`{"text":"A"}`, "") + chunk(code, `,"groundingMetadata":{`+web+`,`+support("")+`}`) + chunk(`{"text":"B"}`, stop),
			[]int{0, 0}},
		{"citation source, several text parts",
			chunk(`{"text":"A"}`, "") + chunk(code, `,"citationMetadata":{"citationSources":[{"startIndex":0,"endIndex":1,"uri":"https://example.com/c"}]}`) + chunk(`{"text":"B"}`, stop),
			[]int{0, 0}},
		{"support naming its part, closed by a later part",
			chunk(`{"text":"A"}`, "") + chunk(code, `,"groundingMetadata":{`+web+`,`+support(`"partIndex":0,`)+`}`) + chunk(`{"text":"B"}`, stop),
			[]int{1, 0}},
		{"unindexed support, the one text part closed within the final chunk",
			chunk(`{"text":"A"}`, "") + chunk(`{"functionCall":{"name":"f","args":{}}}`, `,"groundingMetadata":{`+web+`,`+support("")+`}`+stop),
			[]int{1}},
		{"unindexed support, a second text part opened within the final chunk",
			chunk(`{"text":"A"}`, "") + chunk(code+`,{"text":"B"}`, `,"groundingMetadata":{`+web+`,`+support("")+`}`+stop),
			[]int{0, 0}},
		{"unindexed support, one text part",
			chunk(`{"text":"A"}`, `,"groundingMetadata":{`+web+`,`+support("")+`}`) + chunk(`{"text":"B"}`, stop),
			[]int{1}},
	} {
		raw := GenerateContent.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(c.stream))})
		rr, err := GenerateContent.AssembleRaw(raw)
		raw.Close()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		body, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: rr.Body()})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var acc neutral.Accumulator
		for _, e := range dialecttest.Events(t, codec_(t), bytes.NewReader([]byte(c.stream))) {
			if err := acc.Add(e); err != nil {
				t.Fatal(err)
			}
		}
		stream, _ := acc.Response()
		for name, r := range map[string]*neutral.Response{"body": body, "stream": stream} {
			var got []int
			for _, p := range r.Parts {
				if p.Type == neutral.PartText {
					got = append(got, len(p.Citations))
				}
			}
			if !reflect.DeepEqual(got, c.cited) {
				t.Errorf("%s: %s citations %v, want %v", c.name, name, got, c.cited)
			}
		}
		if !reflect.DeepEqual(citationsOf(body), citationsOf(stream)) {
			t.Errorf("%s: body %+v\nstream %+v", c.name, citationsOf(body), citationsOf(stream))
		}
	}
}

func citationsOf(r *neutral.Response) [][]string {
	var out [][]string
	for _, p := range r.Parts {
		var urls []string
		for _, c := range p.Citations {
			urls = append(urls, c.URL+" "+string(c.Raw))
		}
		out = append(out, urls)
	}
	return out
}
