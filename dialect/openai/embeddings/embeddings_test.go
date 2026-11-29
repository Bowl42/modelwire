package embeddings

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Fixtures (testdata): response_float.json is the prototype's edge-case answer (OpenRouter's example
// values, then an item with its index first and numbers in other notations: edited). The documented
// examples: request_openai.json and response_openai.json from
// https://developers.openai.com/api/reference/resources/embeddings/methods/create; request_ark.json and
// response_ark.json from https://www.volcengine.com/docs/82379/1302003 (the answer's "[ ... ]" vectors
// are the page's Embedding example value, its masked created the field table's example); request_zhipu.json
// from https://docs.bigmodel.cn/api-reference/模型-api/文本嵌入; request_dashscope.json and
// response_dashscope.json from https://help.aliyun.com/zh/model-studio/embedding-interfaces-compatible-with-openai
// (the vector's "...." left out); response_openrouter.json, request_openrouter_documents.json and
// request_openrouter_multimodal.json from https://openrouter.ai/openapi.json (the multimodal request joins
// the spec's part examples, their base64 cut short with "..." ended before the dots and padded).

func fixture(t testing.TB, name string) []byte {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// base64Body is a response of n vectors of dims float32 values, packed as base64; vector i holds
// i*dims+j at j.
func base64Body(n, dims int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"object":"list","data":[`)
	raw := make([]byte, 0, 4*dims)
	for i := range n {
		if i > 0 {
			buf.WriteByte(',')
		}
		v := make([]float32, dims)
		for j := range v {
			v[j] = float32(i*dims + j)
		}
		raw = wire.AppendLittleEndianFloats(raw[:0], v)
		fmt.Fprintf(&buf, `{"object":"embedding","index":%d,"embedding":"%s"}`, i, base64.StdEncoding.EncodeToString(raw))
	}
	fmt.Fprintf(&buf, `],"model":"text-embedding-3-large","usage":{"prompt_tokens":%d,"total_tokens":%d}}`, 4*n, 4*n)
	return buf.Bytes()
}

// numberBody is base64Body with the vectors as JSON numbers.
func numberBody(n, dims int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"object":"list","data":[`)
	for i := range n {
		if i > 0 {
			buf.WriteByte(',')
		}
		v := make([]float32, dims)
		for j := range v {
			v[j] = float32(i*dims+j) / 1e4
		}
		e, _ := json.Marshal(v)
		fmt.Fprintf(&buf, `{"object":"embedding","index":%d,"embedding":%s}`, i, e)
	}
	fmt.Fprintf(&buf, `],"model":"text-embedding-3-large","usage":{"prompt_tokens":%d,"total_tokens":%d}}`, 4*n, 4*n)
	return buf.Bytes()
}

// readAll reads every record of a body, cloned, and the rest.
func readAll(r wire.EmbeddingBodyReader) ([]neutral.Vector, *neutral.EmbeddingResponse, error) {
	var out []neutral.Vector
	for {
		v, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, nil, err
		}
		out = append(out, v.Clone())
	}
	resp, err := r.Response()
	return out, resp, err
}

// The float form: one record per item, the index read after the embedding, the usage read after the
// records with what the wire states.
func TestRecordsOfNumbers(t *testing.T) {
	body := fixture(t, "response_float.json")
	vs, r, err := readAll(codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{}))
	if err != nil {
		t.Fatal(err)
	}
	want := []neutral.Vector{
		{Input: 0, Type: neutral.VectorFloat, Dimensions: 4, Float: []float32{0.0023064255, -0.009327292, 0.015797347, -0.0077780345}},
		{Input: 1, Type: neutral.VectorFloat, Dimensions: 4, Float: []float32{1e-3, -25, 0, math.MaxFloat32}},
	}
	if !reflect.DeepEqual(vs, want) {
		t.Errorf("records\n%+v\nwant\n%+v", vs, want)
	}
	if r.Vectors != nil || r.Model != "text-embedding-3-small" || r.Packing != neutral.PackJSON || r.Extra != nil {
		t.Errorf("response %+v", r)
	}
	if u := r.Usage; u == nil || u.InputTokens != 8 || u.Reported != neutral.UsageInputTokens || string(u.Raw) != "{\n    \"prompt_tokens\": 8,\n    \"total_tokens\": 8\n  }" || u.Extra != nil {
		t.Errorf("usage %+v", r.Usage)
	}
	// the same as encoding/json reads it
	var ref struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &ref); err != nil {
		t.Fatal(err)
	}
	for i, d := range ref.Data {
		if !reflect.DeepEqual(d.Embedding, vs[i].Float) {
			t.Errorf("record %d: %v, encoding/json reads %v", i, vs[i].Float, d.Embedding)
		}
	}
}

// The base64 form decodes to the float32 values packed; read through readers that return a byte at a
// time and half the asked, so that every token and escape crosses a buffer boundary.
func TestRecordsOfBase64(t *testing.T) {
	body := base64Body(5, 7)
	// an escaped slash, as some encoders write it, and an escaped line break, as MIME-wrapped base64 has
	body = bytes.Replace(body, []byte(`"embedding":"`), []byte(`"x":"a\/bA","embedding":"`), 1)
	for name, r := range map[string]func(io.Reader) io.Reader{
		"whole": func(r io.Reader) io.Reader { return r }, "one byte": iotest.OneByteReader, "half": iotest.HalfReader,
		"data error": func(r io.Reader) io.Reader { return iotest.DataErrReader(r) },
	} {
		vs, resp, err := readAll(codec{}.NewEmbeddingBodyReader(r(bytes.NewReader(body)), wire.BodyLimits{}))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(vs) != 5 || resp.Packing != neutral.PackBase64 || resp.Usage.InputTokens != 20 {
			t.Fatalf("%s: %d records, %+v", name, len(vs), resp)
		}
		for i, v := range vs {
			if v.Input != i || v.Dimensions != 7 || v.Float[6] != float32(i*7+6) {
				t.Errorf("%s: record %d: %+v", name, i, v)
			}
		}
		if x := vs[0].Extra.Of(Name)["x"]; string(x) != `"a\/bA"` {
			t.Errorf("%s: an unknown member of an item: %s", name, x)
		}
	}
}

// A record is borrowed: the next one is decoded into the same buffer; Clone is an owned copy.
func TestRecordsAreBorrowed(t *testing.T) {
	for _, body := range [][]byte{base64Body(3, 4), fixture(t, "response_float.json")} {
		r := codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{})
		first, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		kept, borrowed := first.Clone(), first.Float
		want := append([]float32(nil), borrowed...)
		second, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		if &borrowed[0] != &second.Float[0] {
			t.Error("the second record is not decoded into the first's buffer")
		}
		if !reflect.DeepEqual(kept.Float, want) || &kept.Float[0] == &second.Float[0] {
			t.Error("the clone changed with the next record")
		}
	}
}

// A body cut anywhere is an error wrapping wire.ErrTruncated and io.ErrUnexpectedEOF, never records and a
// response read as if whole.
func TestTruncated(t *testing.T) {
	for _, body := range [][]byte{fixture(t, "response_float.json"), base64Body(2, 3)} {
		body = bytes.TrimSpace(body)
		for n := range len(body) {
			_, _, err := readAll(codec{}.NewEmbeddingBodyReader(bytes.NewReader(body[:n]), wire.BodyLimits{}))
			if !errors.Is(err, wire.ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("cut at %d of %d (%q): %v", n, len(body), body[max(0, n-10):n], err)
			}
		}
	}
	// a read error is the error, not a truncation
	failing := io.MultiReader(bytes.NewReader(base64Body(2, 3)[:40]), iotest.ErrReader(errors.New("reset")))
	if _, _, err := readAll(codec{}.NewEmbeddingBodyReader(failing, wire.BodyLimits{})); err == nil || errors.Is(err, wire.ErrTruncated) {
		t.Errorf("a failed read: %v", err)
	}
}

// Malformed bodies are errors.
func TestInvalid(t *testing.T) {
	for _, body := range []string{
		`{"data":[{"embedding":[1,2,]}]}`,
		`{"data":[{"embedding":[01]}]}`,
		`{"data":[{"embedding":[1e]}]}`,
		`{"data":[{"embedding":[1e39]}]}`,
		`{"data":[{"embedding":"AAAA="}]}`,
		`{"data":[{"embedding":"AAA"}]}`,
		`{"data":[{"embedding":"AAAAAAAA"}]}`,
		`{"data":[{"embedding":"AA==AAAA"}]}`,
		"{\"data\":[{\"embedding\":\"AA\nAA\"}]}",
		`{"data":[{"index":0}]}`,
		`{"data":[{"embedding":[1],"embedding":[2]}]}`,
		`{"data":[{"embedding":[1]},{"embedding":"AAAAAA=="}]}`,
		`{"data":[],"model":tru}`,
		`{"data":[]} x`,
		`{"data":[{"embedding":[1]}] "model":"m"}`,
	} {
		if _, _, err := readAll(codec{}.NewEmbeddingBodyReader(strings.NewReader(body), wire.BodyLimits{})); err == nil {
			t.Errorf("%s: read", body)
		}
	}
}

// One record over the record bound is an error wrapping ErrEventTooLarge; members over the rest bound,
// ErrBodyTooLarge.
func TestLimits(t *testing.T) {
	body := base64Body(2, 100) // 536 base64 characters a record
	if _, _, err := readAll(codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{Record: 500})); !errors.Is(err, wire.ErrEventTooLarge) {
		t.Errorf("base64 over the bound: %v", err)
	}
	if _, _, err := readAll(codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{Record: 600})); err != nil {
		t.Errorf("base64 within the bound: %v", err)
	}
	nums := fixture(t, "response_float.json")
	if _, _, err := readAll(codec{}.NewEmbeddingBodyReader(bytes.NewReader(nums), wire.BodyLimits{Record: 20})); !errors.Is(err, wire.ErrEventTooLarge) {
		t.Errorf("numbers over the bound: %v", err)
	}
	if _, _, err := readAll(codec{}.NewEmbeddingBodyReader(bytes.NewReader(nums), wire.BodyLimits{Rest: 30})); !errors.Is(err, wire.ErrBodyTooLarge) {
		t.Errorf("the rest over its bound: %v", err)
	}
}

// Reading a body allocates per body, not per record.
func TestRecordAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector allocates")
	}
	per := func(body []byte) float64 {
		return testing.AllocsPerRun(5, func() {
			r := codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{})
			for {
				if _, err := r.Next(); err != nil {
					break
				}
			}
		})
	}
	for _, dims := range []int{8, 3072} {
		for name, body := range map[string]func(n, dims int) []byte{"base64": base64Body, "numbers": numberBody} {
			small, large := per(body(10, dims)), per(body(1000, dims))
			if large > small {
				t.Errorf("%s, %d dimensions: %v allocations for 1000 records, %v for 10: want no allocation per record", name, dims, large, small)
			}
		}
	}
}

// DecodeResponse reads what the reader reads, and EncodeResponse writes it back in either packing.
func TestResponseRoundTrip(t *testing.T) {
	c := codec{}
	for _, body := range [][]byte{fixture(t, "response_float.json"), base64Body(3, 5)} {
		r, err := c.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, err := c.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		back, err := c.DecodeResponse(w)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(back.Vectors, r.Vectors) || back.Packing != r.Packing || back.Model != r.Model || back.Usage.InputTokens != r.Usage.InputTokens {
			t.Errorf("round trip\n%s\n%+v\nwant\n%+v", w.Body, back, r)
		}
	}
}

// Requests: every input form, the settings, and Peek.
func TestRequests(t *testing.T) {
	c := codec{}
	for _, body := range []string{
		`{"model":"m","input":"one"}`,
		`{"model":"m","input":["a","b"],"dimensions":256,"encoding_format":"base64","user":"u"}`,
		`{"model":"m","input":[1,2,3]}`,
		`{"model":"m","input":[[1,2],[3]],"encoding_format":"float","x":1}`,
	} {
		r, err := c.DecodeRequest(&wire.Inbound{Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		var d wire.Diagnosis
		c.CheckRequest(r, wire.EncodeOptions{}, &d)
		if len(d.Issues) > 0 {
			t.Errorf("%s: %+v", body, d.Issues)
		}
		w, err := c.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := string(w.Body.Flat()); got != body {
			t.Errorf("%s written back as %s", body, got)
		}
		if p, err := c.Peek(&wire.Inbound{Body: []byte(body)}); err != nil || p.Model != "m" {
			t.Errorf("peek %+v %v", p, err)
		}
	}
	for _, body := range []string{`{"model":"a","input":"x","model":"b"}`, `{"model":"a","input":"x"} 1`, `{"input":[]}`} {
		if _, err := c.DecodeRequest(&wire.Inbound{Body: []byte(body)}); err == nil {
			t.Errorf("%s decoded", body)
		}
	}
	if _, err := c.Peek(&wire.Inbound{Body: []byte(`{"model":"a","input":"x","model":"b"}`)}); err == nil {
		t.Error("a model named twice peeked")
	}
	var d wire.Diagnosis
	c.CheckRequest(&neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{
		{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}, {Type: neutral.PartText, Text: "b"}}},
		{Tokens: []int{1}},
		{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{FileID: "f"}}}, Title: "t"},
	}, Types: []neutral.VectorType{neutral.VectorInt8}, Purpose: "query"}, wire.EncodeOptions{}, &d)
	var codes []string
	for _, i := range d.Issues {
		codes = append(codes, i.Path+" "+i.Code)
	}
	want := "inputs[2].parts[0] media_source_unrepresentable inputs[2].parts[0].media.file_id media_field_unrepresentable inputs[2].title field_unrepresentable " +
		"inputs inputs_unrepresentable types[0] value_unrepresentable purpose field_unrepresentable"
	if got := strings.Join(codes, " "); got != want {
		t.Errorf("issues\n%s\nwant\n%s", got, want)
	}
}

// The documented requests decode, check clean, and encode back to the same JSON; their meaning.
func TestDocumentedRequests(t *testing.T) {
	c := codec{}
	for _, name := range []string{"request_openai.json", "request_ark.json", "request_zhipu.json", "request_dashscope.json",
		"request_openrouter_multimodal.json", "request_openrouter_documents.json"} {
		body := fixture(t, name)
		r, err := c.DecodeRequest(&wire.Inbound{Body: body})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var d wire.Diagnosis
		c.CheckRequest(r, wire.EncodeOptions{}, &d)
		if len(d.Issues) > 0 {
			t.Errorf("%s: %+v", name, d.Issues)
		}
		w, err := c.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var a, b any
		json.Unmarshal(body, &a)
		json.Unmarshal(w.Body.Flat(), &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s written back as %s", name, w.Body.Flat())
		}
	}
	r, _ := c.DecodeRequest(&wire.Inbound{Body: fixture(t, "request_openrouter_multimodal.json")})
	if len(r.Inputs) != 2 || r.Inputs[0].Parts[1].Type != neutral.PartImage || r.Inputs[0].Parts[1].Media.MIMEType != "image/png" ||
		r.Inputs[1].Parts[0].Type != neutral.PartAudio || string(r.Inputs[1].Parts[0].Media.Data[:4]) != "RIFF" ||
		string(r.Inputs[1].Parts[0].Extra.Of(Name)["format"]) != `"wav"` || string(r.Extra.Of(Name)["input_type"]) != `"search_query"` {
		t.Errorf("multimodal %+v", r)
	}
	r, _ = c.DecodeRequest(&wire.Inbound{Body: fixture(t, "request_openrouter_documents.json")})
	if len(r.Inputs) != 0 || r.Extra.Of(Name)["input"] == nil {
		t.Errorf("documents of chunks are kept as they came: %+v", r)
	}
}

// Inline media go as base64 written while the body is read.
func TestLazyMedia(t *testing.T) {
	img := bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 500)
	r := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "a"}, {Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: img}}}}}}
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(w.Body.Flat(), []byte("data:image/png;base64,"+base64.StdEncoding.EncodeToString(img))) || int64(len(w.Body.Flat())) != w.Body.Len() {
		t.Errorf("%s", w.Body.Flat()[:120])
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || !bytes.Equal(back.Inputs[0].Parts[1].Media.Data, img) {
		t.Errorf("read back: %v", err)
	}
}

// The documented answers: usage as the wire states it, members of other APIs kept, written back.
func TestDocumentedResponses(t *testing.T) {
	c := codec{}
	for _, name := range []string{"response_openai.json", "response_ark.json", "response_dashscope.json", "response_openrouter.json"} {
		body := fixture(t, name)
		r, err := c.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var d wire.Diagnosis
		w, err := c.EncodeResponse(r, wire.ResponseOptions{Diag: &d})
		if err != nil {
			t.Fatal(err)
		}
		// float32 values: compared as read, the rest as JSON
		back, err := c.DecodeResponse(w)
		if err != nil {
			t.Fatal(err)
		}
		if back.Usage != nil {
			back.Usage.Raw, r.Usage.Raw = nil, nil
		}
		if !reflect.DeepEqual(back, r) {
			t.Errorf("%s written back as %s", name, w.Body)
		}
		if len(d.Issues) > 0 {
			t.Errorf("%s: losses %+v", name, d.Issues)
		}
	}
	r, _ := c.DecodeResponse(wire.JSONResponse(fixture(t, "response_dashscope.json")))
	if u := r.Usage; u.Reported != 0 || u.InputTokens != 0 || string(u.Extra.Of(Name)["total_tokens"]) != "23" || string(r.Extra.Of(Name)["id"]) == "" {
		t.Errorf("a total alone is not input tokens: %+v", u)
	}
	u, err := decodeUsage([]byte(`{"prompt_tokens":10,"completion_tokens":0,"total_tokens":10,"cost":0.0001,"is_byok":false,"prompt_tokens_details":{"text_tokens":8,"image_tokens":258}}`))
	if err != nil || u.Reported != neutral.UsageInputTokens|neutral.UsageOutputTokens || u.Cost.Amount != "0.0001" || u.Cost.Currency != "credits" ||
		u.InputByModality["image"] != 258 || string(u.Extra.Of(Name)["is_byok"]) != "false" {
		t.Errorf("usage %+v %v", u, err)
	}
}
