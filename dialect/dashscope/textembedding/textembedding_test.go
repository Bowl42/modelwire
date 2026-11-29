package textembedding

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples. request.json, async_request.json, response_flash.json (its usage), the task answers and
// error.json are copied from https://help.aliyun.com/zh/model-studio/text-embedding-synchronous-api and
// https://help.aliyun.com/en/model-studio/text-embedding-batch-api; edits: the vectors' "..." elisions are
// cut, the SDK-object examples are wrapped in output (as the pages say the HTTP JSON is), and
// async_failed.json gets the comma its sample lacks after request_id. request_query.json is request.json
// with the text_type and instruct parameters the page lists. response.json is the HTTP answer quoted in the
// official Java SDK's test (github.com/dashscope/dashscope-sdk-java TestTextEmbedding.java).

func read(t *testing.T, name string) []byte {
	t.Helper()
	return dialecttest.Read(t, "testdata/"+name)
}

func inbound(body []byte, async bool) *wire.Inbound {
	h := http.Header{}
	if async {
		h.Set(dsapi.AsyncHeader, dsapi.Enable)
	}
	return &wire.Inbound{Method: "POST", Path: Path, Headers: h, Body: body}
}

func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file  string
		async bool
		n     int
		check func(*neutral.EmbeddingRequest) bool
	}{
		{"request.json", false, 4, func(r *neutral.EmbeddingRequest) bool {
			return *r.Dimensions == 1024 && reflect.DeepEqual(r.Types, []neutral.VectorType{neutral.VectorFloat})
		}},
		{"request_query.json", false, 1, func(r *neutral.EmbeddingRequest) bool {
			return r.Purpose == "query" && r.Instructions != "" &&
				reflect.DeepEqual(r.Types, []neutral.VectorType{neutral.VectorFloat, neutral.VectorSparse})
		}},
		{"async_request.json", true, 1, func(r *neutral.EmbeddingRequest) bool {
			return r.Deferred && r.Purpose == "query" && r.Inputs[0].Parts[0].Type == neutral.PartDocument &&
				r.Inputs[0].Parts[0].Media.URL != ""
		}},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(inbound(body, tc.async))
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if len(r.Inputs) != tc.n || !tc.check(r) {
			t.Errorf("%s: %+v", tc.file, r)
		}
		w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(tc.file, d.Issues)
		}
		if got := w.Headers.Get(dsapi.AsyncHeader) == dsapi.Enable; got != tc.async || w.Path != Path {
			t.Errorf("%s: async header %v, path %s", tc.file, got, w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
}

// A member named twice, at the top or inside input or parameters, is refused.
func TestStrict(t *testing.T) {
	for _, b := range []string{
		`{"model":"a","model":"b","input":{"texts":["x"]}}`,
		`{"model":"a","input":{"texts":["x"],"texts":["y"]}}`,
		`{"model":"a","input":{"texts":["x"]},"parameters":{"dimension":64,"dimension":128}}`,
	} {
		if _, err := (codec{}).DecodeRequest(inbound([]byte(b), false)); err == nil {
			t.Errorf("%s: no error", b)
		}
	}
	r, err := codec{}.DecodeRequest(inbound([]byte(`{"model":"m","input":{"texts":"one"},"parameters":{"text_type":"other","x":1}}`), false))
	if err != nil {
		t.Fatal(err)
	}
	w, _ := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	jsontest.Same(t, "scalar", []byte(`{"model":"m","input":{"texts":"one"},"parameters":{"text_type":"other","x":1}}`), w.Body.Flat())
}

func TestCheck(t *testing.T) {
	text := func(s string) neutral.EmbeddingInput {
		return neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartText, Text: s}}}
	}
	img := neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://x/a.png"}}}}
	r := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{text("a"), img, {Tokens: []int{1}}, {Parts: append(text("b").Parts, text("c").Parts...)}},
		Types: []neutral.VectorType{neutral.VectorInt8}, Purpose: "clustering", Packing: neutral.PackBase64, Truncate: "end", User: "u"}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, w := range [][2]string{{"inputs[1]", "input_unrepresentable"}, {"inputs[2].tokens", "input_unrepresentable"},
		{"inputs[3]", "input_parts_unrepresentable"}, {"types[0]", "value_unsupported"}, {"purpose", "value_unsupported"},
		{"packing", "field_unrepresentable"}, {"truncate", "field_unrepresentable"}, {"user", "field_unrepresentable"}} {
		if !dialecttest.Has(d, w[0], w[1]) {
			t.Errorf("no %s at %s: %v", w[1], w[0], d.Issues)
		}
	}
	def := &neutral.EmbeddingRequest{Model: "m", Deferred: true, Inputs: []neutral.EmbeddingInput{text("a"), text("b")}, Dimensions: new(int)}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(def, wire.EncodeOptions{}, d)
	for _, w := range [][2]string{{"inputs", "inputs_unrepresentable"}, {"inputs[0]", "input_unrepresentable"}, {"dimensions", "field_unrepresentable"}} {
		if !dialecttest.Has(d, w[0], w[1]) {
			t.Errorf("deferred: no %s at %s: %v", w[1], w[0], d.Issues)
		}
	}
	clean := &neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{text("a"), text("b")}, Purpose: "query",
		Types: []neutral.VectorType{neutral.VectorFloat, neutral.VectorSparse}}
	if n := testing.AllocsPerRun(100, func() { codec{}.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean request's check allocates %v times", n)
	}
}

func decode(t *testing.T, name string) *neutral.EmbeddingResponse {
	t.Helper()
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: read(t, name)})
	if err != nil {
		t.Fatal(name, err)
	}
	return r
}

func TestResponses(t *testing.T) {
	r := decode(t, "response_sparse.json")
	if len(r.Vectors) != 4 || r.Usage.InputTokens != 27 || !r.Usage.Reported.Has(neutral.UsageInputTokens) {
		t.Fatalf("%+v", r)
	}
	if v := r.Vectors[0]; v.Type != neutral.VectorSparse || v.Input != 0 || v.Sparse[1].Token != "mournfully" || v.Sparse[1].Index != 111290 {
		t.Errorf("sparse record %+v", v)
	}
	if v := r.Vectors[3]; v.Type != neutral.VectorFloat || v.Input != 1 || v.Dimensions != 2 {
		t.Errorf("dense record %+v", v)
	}
	r = decode(t, "response.json")
	if len(r.Vectors) != 4 || r.Vectors[3].Input != 3 || r.Vectors[3].Dimensions != 5 || r.Usage.InputTokens != 26 {
		t.Errorf("%+v", r)
	}
	r = decode(t, "response_flash.json")
	if r.Usage.InputTokens != 27 || string(r.Usage.Extra.Of(Name)["prompt_tokens"]) != "27" {
		t.Errorf("flash usage %+v", r.Usage)
	}
	for _, name := range []string{"response_sparse.json", "response.json", "response_flash.json", "async_start.json", "async_succeeded.json", "async_failed.json"} {
		r := decode(t, name)
		d := &wire.Diagnosis{}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: d})
		if err != nil {
			t.Fatal(name, err)
		}
		if len(d.Issues) > 0 {
			t.Errorf("%s: losses %v", name, d.Issues)
		}
		back, err := codec{}.DecodeResponse(w)
		if err != nil {
			t.Fatal(name, err)
		}
		if !sameResponse(r, back) {
			t.Errorf("%s: read back otherwise:\n%s", name, w.Body)
		}
	}
}

// The body reader gives the records DecodeResponse gives, read a byte at a time, and the rest after them.
func TestBodyReader(t *testing.T) {
	for _, name := range []string{"response_sparse.json", "response.json"} {
		want := decode(t, name)
		br := codec{}.NewEmbeddingBodyReader(iotest.OneByteReader(bytes.NewReader(read(t, name))), wire.BodyLimits{})
		var got []neutral.Vector
		for {
			v, err := br.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(name, err)
			}
			got = append(got, v.Clone())
		}
		if !reflect.DeepEqual(got, want.Vectors) {
			t.Errorf("%s: records differ", name)
		}
		rest, err := br.Response()
		if err != nil || rest.Usage.InputTokens != want.Usage.InputTokens || rest.Vectors != nil {
			t.Errorf("%s: rest %+v %v", name, rest, err)
		}
	}
	body := read(t, "response_sparse.json")
	_, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body[:len(body)/2]})
	if !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("a cut body: %v", err)
	}
}

func TestJobs(t *testing.T) {
	r := decode(t, "async_start.json")
	if r.Job == nil || r.Job.ID != "0385dc79-5ff8-4d82-bcb6-xxxxxx" || r.Job.Status != neutral.JobPending {
		t.Errorf("start %+v", r.Job)
	}
	r = decode(t, "async_succeeded.json")
	if r.Job.Status != neutral.JobCompleted || r.Result == nil || r.Result.URL != "<包含输出结果的url>" || r.Usage.InputTokens != 258 {
		t.Errorf("succeeded %+v %+v", r.Job, r.Result)
	}
	r = decode(t, "async_failed.json")
	if r.Job.Status != neutral.JobFailed || r.Job.Error == nil || r.Job.Error.Code != "InvalidFile.TypeNotTxt" {
		t.Errorf("failed %+v", r.Job)
	}
	p := codec{}.EncodePoll("abc")
	if id, ok := (codec{}).DecodePoll(&wire.Inbound{Method: p.Method, Path: p.Path}); !ok || id != "abc" || p.Path != "api/v1/tasks/abc" {
		t.Errorf("poll %+v", p)
	}
}

func TestErrors(t *testing.T) {
	e := codec{}.DecodeError(&wire.Response{Status: 401, Body: read(t, "error.json")})
	if e.Kind != neutral.ErrAuthentication || e.Code != "InvalidApiKey" {
		t.Errorf("%+v", e)
	}
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 401, Body: read(t, "error.json")}); err == nil {
		t.Error("an error status decodes")
	}
}

func TestScanBody(t *testing.T) {
	s, err := codec{}.ScanBody(read(t, "response_sparse.json"))
	if err != nil || s.Usage == nil || s.Usage.InputTokens != 27 || string(s.Usage.Raw) == "" {
		t.Errorf("%+v %v", s, err)
	}
}

// sameResponse compares two answers but their usage's Raw (the bytes read).
func sameResponse(a, b *neutral.EmbeddingResponse) bool {
	x, y := *a, *b
	if x.Usage != nil && y.Usage != nil {
		u, v := *x.Usage, *y.Usage
		u.Raw, v.Raw = nil, nil
		x.Usage, y.Usage = &u, &v
	}
	return reflect.DeepEqual(&x, &y)
}

// Reading a body allocates per body, not per record: 200 dense records cost what 10 do.
func TestBodyReaderAllocs(t *testing.T) {
	body := func(n int) []byte {
		var b bytes.Buffer
		b.WriteString(`{"output":{"embeddings":[`)
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"text_index":` + strconv.Itoa(i) + `,"embedding":[0.1,-0.2,0.3,0.4,0.5,0.6,0.7,0.8]}`)
		}
		b.WriteString(`]},"usage":{"total_tokens":3},"request_id":"r"}`)
		return b.Bytes()
	}
	allocs := func(b []byte) float64 {
		return testing.AllocsPerRun(20, func() {
			br := codec{}.NewEmbeddingBodyReader(bytes.NewReader(b), wire.BodyLimits{})
			for {
				if _, err := br.Next(); err != nil {
					break
				}
			}
		})
	}
	small, large := allocs(body(10)), allocs(body(200))
	if large > small+2 {
		t.Errorf("10 records: %v allocations, 200: %v", small, large)
	}
}
