package embed

// The testdata files are the examples of the TwelveLabs API reference, copied as they are (read
// 2026-11-20):
//   - sync_*: https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/create-embeddings.md
//   - async_*: https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/create-async-embedding-task.md
//   - get_*: https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/retrieve-embeddings.md
//   - list_*: https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/list-async-embedding-tasks.md

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func compact(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func files(t *testing.T, pattern string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join("testdata", pattern))
	if err != nil || len(m) == 0 {
		t.Fatalf("no %s: %v", pattern, err)
	}
	for i := range m {
		m[i] = filepath.Base(m[i])
	}
	return m
}

// Every documented request decodes, checks clean, and encodes back to the same bytes.
func TestRequestExamples(t *testing.T) {
	for _, f := range files(t, "*.request.json") {
		t.Run(f, func(t *testing.T) {
			path := PathSync
			if strings.HasPrefix(f, "async_") {
				path = PathTasks
			}
			body := compact(t, read(t, f)) // values kept as they came keep their spacing: compared compact
			r, err := codec{}.DecodeRequest(&wire.Inbound{Method: http.MethodPost, Path: "/" + path, Body: body})
			if err != nil {
				t.Fatal(err)
			}
			if r.Deferred != (path == PathTasks) {
				t.Errorf("deferred %v", r.Deferred)
			}
			var d wire.Diagnosis
			codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
			for _, is := range d.Issues {
				t.Errorf("issue %+v", is)
			}
			out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if out.Path != path || out.Method != http.MethodPost {
				t.Errorf("%s %s", out.Method, out.Path)
			}
			if got, want := out.Body.Flat(), compact(t, body); !bytes.Equal(got, want) {
				t.Errorf("\n got %s\nwant %s", got, want)
			}
		})
	}
}

// Every documented answer decodes, and encodes back to the same bytes; the body reader gives the same
// records.
func TestResponseExamples(t *testing.T) {
	for _, f := range files(t, "*.response.json") {
		if strings.HasPrefix(f, "list_") {
			continue
		}
		t.Run(f, func(t *testing.T) {
			body := compact(t, read(t, f))
			r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
			if err != nil {
				t.Fatal(err)
			}
			w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := w.Body, compact(t, body); !bytes.Equal(got, want) {
				t.Errorf("\n got %s\nwant %s", got, want)
			}
			br := codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{})
			n := 0
			for {
				v, err := br.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if v.Dimensions != len(r.Vectors[n].Float) {
					t.Errorf("record %d: %d dimensions", n, v.Dimensions)
				}
				n++
			}
			if n != len(r.Vectors) {
				t.Errorf("%d records, %d vectors", n, len(r.Vectors))
			}
		})
	}
}

func TestResponseMeaning(t *testing.T) {
	dec := func(f string) *neutral.EmbeddingResponse {
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: read(t, f)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := dec("sync_01_video_clip_embedding_response.response.json")
	if len(r.Vectors) != 3 || r.Job != nil || r.Packing != neutral.PackJSON {
		t.Fatalf("%+v", r)
	}
	v := r.Vectors[1]
	if v.Modality != "audio" || v.Span == nil || *v.Span.StartSeconds != 0 || *v.Span.EndSeconds != 4.2 || v.Dimensions != 4 || v.Float[2] != -0.89 {
		t.Errorf("%+v", v)
	}
	if string(r.Vectors[0].Extra.Of(Name)["embedding_option"]) != `"visual"` || r.Vectors[0].Modality != "" {
		t.Errorf("%+v", r.Vectors[0])
	}

	r = dec("sync_05_multi_input_response_with_embedding_uncertainty_and_token_counts.response.json")
	u := r.Usage
	if u == nil || u.InputTokens != 0 || u.InputByModality["image"] != 1000 || u.Reported.Has(neutral.UsageInputTokens) ||
		string(u.Extra.Of(Name)["truncated"]) != "false" || len(u.Raw) == 0 {
		t.Errorf("%+v", u)
	}
	if u := compact(t, r.Vectors[0].Extra.Of(Name)["embedding_uncertainty"]); string(u) != "[0.005,0.018,0.002,0.011]" {
		t.Errorf("%s", r.Vectors[0].Extra.Of(Name)["embedding_uncertainty"])
	}

	r = dec("async_00_embed_v2_tasks_create_example.response.json")
	if r.Job == nil || r.Job.ID != "64f8d2c7e4a1b37f8a9c5d12" || r.Job.Status != neutral.JobRunning || r.Vectors != nil {
		t.Errorf("%+v", r)
	}
	r = dec("get_02_task_failed.response.json")
	if r.Job == nil || r.Job.Status != neutral.JobFailed || r.Job.Error == nil ||
		r.Job.Error.Message != "The embedding service is temporarily unstable. Please try again later." {
		t.Errorf("%+v", r.Job)
	}
	r = dec("get_03_task_completed_with_fused_embedding.response.json")
	if r.Job.Status != neutral.JobCompleted || len(r.Vectors) == 0 {
		t.Errorf("%+v", r)
	}
	fused := false
	for _, v := range r.Vectors {
		fused = fused || v.Modality == "fusion"
	}
	if !fused {
		t.Errorf("no fused record: %+v", r.Vectors)
	}
	r = dec("get_05_marengo_3_5_pdf_file_whole_page_and_quadrant_embeddings_at_256_dimensions.response.json")
	if q := r.Vectors[1].Extra.Of(Name)["quadrant"]; string(q) != `"top_left"` || r.Extra.Of(Name)["metadata"] == nil {
		t.Errorf("%+v", r.Vectors[1])
	}
}

func TestDecodedRequests(t *testing.T) {
	dec := func(f, path string) *neutral.EmbeddingRequest {
		r, err := codec{}.DecodeRequest(&wire.Inbound{Path: path, Body: read(t, f)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := dec("sync_14_marengo_3_5_multiple_images_with_text_placeholders.request.json", PathSync)
	in := r.Inputs[0]
	if r.Model != "marengo3.5" || len(in.Parts) != 3 || in.Parts[0].Text != "A person wearing <@outfit> and holding <@accessory>" ||
		in.Parts[1].Type != neutral.PartImage || in.Parts[1].Media.URL != "https://user-bucket.com/images/outfit.jpg" ||
		string(in.Parts[1].Extra.Of(Name)["name"]) != `"outfit"` || r.Extra.Of(Name)["@input_type"] != nil {
		t.Errorf("%+v", r)
	}
	r = dec("sync_18_marengo_3_0_text_and_image_via_publicly_accessible_url.request.json", PathSync)
	if len(r.Inputs[0].Parts) != 2 || r.Extra.Of(Name)["@input_type"] != nil {
		t.Errorf("%+v", r)
	}
	r = dec("sync_07_marengo_3_5_text_with_256_dimension_embeddings.request.json", PathSync)
	if r.Dimensions == nil || *r.Dimensions != 256 {
		t.Errorf("%+v", r)
	}
	r = dec("async_04_marengo_3_5_video_fused_with_time_based_metadata_from_a_stats_feed.request.json", PathTasks)
	p := r.Inputs[0].Parts[0]
	if !r.Deferred || p.Type != neutral.PartVideo || p.Media.FileID != "68f4ddaf8aaa60d33df0e801" ||
		string(r.Extra.Of(Name)["embedding_uncertainty"]) != "true" || r.Inputs[0].Extra.Of(Name)["time_based_metadata"] == nil {
		t.Errorf("%+v", r)
	}
	// with no path, a document is the task's
	r = dec("async_09_marengo_3_5_plain_text_file_one_embedding_for_the_entire_file.request.json", "")
	if !r.Deferred || r.Inputs[0].Parts[0].Type != neutral.PartDocument {
		t.Errorf("%+v", r)
	}
}

// The codec's choice of input type, and a decoded choice it would not make, kept by the mark.
func TestInputTypeChoice(t *testing.T) {
	img := neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte{1, 2, 3}}}
	txt := neutral.Part{Type: neutral.PartText, Text: "a dog"}
	enc := func(r *neutral.EmbeddingRequest) string {
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return string(out.Body.Flat())
	}
	got := enc(&neutral.EmbeddingRequest{Model: "marengo3.0", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{txt, img}}}})
	if got != `{"input_type":"text_image","model_name":"marengo3.0","text_image":{"media_source":{"base64_string":"AQID"},"input_text":"a dog"}}` {
		t.Error(got)
	}
	got = enc(&neutral.EmbeddingRequest{Model: "marengo3.5", Truncate: "auto", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{img, txt}}}})
	if got != `{"input_type":"multi_input","model_name":"marengo3.5","auto_truncate":true,"multi_input":{"input_text":"a dog","media_sources":[{"media_type":"image","base64_string":"AQID"}]}}` {
		t.Error(got)
	}
	// marengo3.0 with an image as multi_input (which Marengo 3.0 also takes): read back, written back
	body := []byte(`{"input_type":"multi_input","model_name":"marengo3.0","multi_input":{"media_sources":[{"media_type":"image","url":"https://e.com/a.jpg"}]}}`)
	r, err := codec{}.DecodeRequest(&wire.Inbound{Path: PathSync, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if inputMark(r) != "multi_input" {
		t.Errorf("mark %q", inputMark(r))
	}
	if got := enc(r); got != string(body) {
		t.Error(got)
	}
	// a media_source's null members are kept
	body = []byte(`{"input_type":"image","model_name":"marengo3.0","image":{"media_source":{"asset_id":"x","url":null}}}`)
	if r, err = (codec{}).DecodeRequest(&wire.Inbound{Path: PathSync, Body: body}); err != nil {
		t.Fatal(err)
	}
	if got := enc(r); got != string(body) {
		t.Error(got)
	}
}

func TestDecodeRequestStrict(t *testing.T) {
	for _, b := range []string{
		`{"input_type":"text","model_name":"a","model_name":"b","text":{"input_text":"x"}}`,
		`{"input_type":"text","model_name":"a"}`,
		`{"input_type":"image","model_name":"a","image":{"media_source":{"url":"u","asset_id":"v"}}}`,
		`{"input_type":"multi_input","model_name":"a","multi_input":{"media_sources":[{"media_type":"pdf","url":"u"}]}}`,
	} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: PathSync, Body: []byte(b)}); err == nil {
			t.Errorf("no error for %s", b)
		}
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: PathTasks, Body: []byte(`{"input_type":"text","model_name":"a","text":{"input_text":"x"}}`)}); err == nil {
		t.Error("a task of text")
	}
	p, err := codec{}.Peek(&wire.Inbound{Body: read(t, "sync_06_marengo_3_5_text.request.json")})
	if err != nil || p.Model != "marengo3.5" {
		t.Errorf("%+v %v", p, err)
	}
}

func has(d *wire.Diagnosis, path, code string) bool {
	for _, is := range d.Issues {
		if is.Path == path && is.Code == code {
			return true
		}
	}
	return false
}

func TestCheck(t *testing.T) {
	url := func(typ neutral.PartType) neutral.Part {
		return neutral.Part{Type: typ, Media: &neutral.Media{URL: "https://e.com/x"}}
	}
	cases := []struct {
		r          neutral.EmbeddingRequest
		path, code string
	}{
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartImage)}}, {Parts: []neutral.Part{url(neutral.PartImage)}}}}, "inputs", "inputs_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Deferred: true, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartAudio), url(neutral.PartVideo)}}}}, "inputs[0]", "input_parts_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Deferred: true, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "x"}}}}}, "inputs[0].parts[0]", "input_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Dimensions: ptr(300), Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartImage)}}}}, "dimensions", "value_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Types: []neutral.VectorType{neutral.VectorInt8}, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartImage)}}}}, "types[0]", "value_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Packing: neutral.PackBase64, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartImage)}}}}, "packing", "field_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Deferred: true, Truncate: "auto", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartImage)}}}}, "truncate", "field_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Truncate: "end", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartImage)}}}}, "truncate", "value_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Purpose: "query", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartImage)}}}}, "purpose", "field_unrepresentable"},
		{neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{url(neutral.PartImage)}}}}, "model", "model_required"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{URL: "u", FileID: "f"}}}}}}, "inputs[0].parts[0]", "media_source_unrepresentable"},
		{neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}, {Type: neutral.PartText, Text: "b"}}}}}, "inputs[0].parts[1]", "input_unrepresentable"},
	}
	many := neutral.EmbeddingRequest{Model: "m", Inputs: []neutral.EmbeddingInput{{}}}
	for range 11 {
		many.Inputs[0].Parts = append(many.Inputs[0].Parts, url(neutral.PartImage))
	}
	cases = append(cases, struct {
		r          neutral.EmbeddingRequest
		path, code string
	}{many, "inputs[0].parts", "count_over_limit"})
	for i, c := range cases {
		var d wire.Diagnosis
		codec{}.CheckRequest(&c.r, wire.EncodeOptions{}, &d)
		if !has(&d, c.path, c.code) {
			t.Errorf("%d: want %s at %s; got %+v", i, c.code, c.path, d.Issues)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// A clean request checks without allocating.
func TestCheckAllocs(t *testing.T) {
	r := &neutral.EmbeddingRequest{Model: "marengo3.5", Dimensions: ptr(256), Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "a dog"}, {Type: neutral.PartImage, Media: &neutral.Media{Data: make([]byte, 4<<20)}}}}}} // a media type would be a note (translation notes may allocate)
	var d wire.Diagnosis
	n := testing.AllocsPerRun(100, func() {
		d.Issues = d.Issues[:0]
		codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
	})
	if n != 0 || len(d.Issues) != 0 {
		t.Errorf("%v allocations, %+v", n, d.Issues)
	}
}

func TestJobs(t *testing.T) {
	out := codec{}.EncodePoll("64f8d2c7e4a1b37f8a9c5d12")
	if out.Method != http.MethodGet || out.Path != "embed-v2/tasks/64f8d2c7e4a1b37f8a9c5d12" {
		t.Errorf("%+v", out)
	}
	if id, ok := (codec{}).DecodePoll(out.Inbound()); !ok || id != "64f8d2c7e4a1b37f8a9c5d12" {
		t.Errorf("%q %v", id, ok)
	}
	if _, ok := (codec{}).DecodePoll(&wire.Inbound{Method: http.MethodGet, Path: PathTasks}); ok {
		t.Error("the list read as a poll")
	}
	q := &neutral.JobQuery{Status: neutral.JobCompleted, Page: &neutral.Page{Number: ptr(2), Limit: ptr(50)},
		Extra: neutral.Extra{Name: {"started_at": json.RawMessage(`"2026-01-01T00:00:00Z"`)}}}
	out = codec{}.EncodeList(q)
	if out.Path != "embed-v2/tasks?page=2&page_limit=50&started_at=2026-01-01T00%3A00%3A00Z&status=ready" {
		t.Error(out.Path)
	}
	back, ok := codec{}.DecodeList(out.Inbound())
	if !ok || back.Status != neutral.JobCompleted || *back.Page.Number != 2 || *back.Page.Limit != 50 ||
		string(back.Extra.Of(Name)["started_at"]) != `"2026-01-01T00:00:00Z"` {
		t.Errorf("%+v", back)
	}
	body := compact(t, read(t, "list_00_embed_v2_tasks_list_example.response.json"))
	pg, err := codec{}.DecodeJobs(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Jobs) != 3 || pg.Total == nil || *pg.Total != 3 || pg.HasMore || pg.Jobs[0].Model != "marengo3.0" ||
		pg.Jobs[0].Status != neutral.JobRunning || pg.Jobs[0].Created != 1727346559 {
		t.Errorf("%+v", pg)
	}
	w, err := codec{}.EncodeJobs(pg)
	if err != nil {
		t.Fatal(err)
	}
	if want := compact(t, body); !bytes.Equal(w.Body, want) {
		t.Errorf("\n got %s\nwant %s", w.Body, want)
	}
}

// An error body: {code, message}, with a code of the error-codes page and its documented message (the
// pages show the members, not a whole body).
func TestErrors(t *testing.T) {
	body := []byte(`{"code":"workload_allowance_exhausted","message":"Your plan has used up its Workload allowance."}`)
	e := codec{}.DecodeError(&wire.Response{Status: 422, Body: body, Headers: http.Header{"Retry-After": {"7"}}})
	if e.Kind != neutral.ErrPayment || e.Reason != neutral.ReasonQuotaExhausted || e.Code != "workload_allowance_exhausted" || e.RetryAfter == 0 {
		t.Errorf("%+v", e)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 422 || !bytes.Equal(w.Body, body) {
		t.Errorf("%d %s", w.Status, w.Body)
	}
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 429, Body: []byte(`{"code":"too_many_requests","message":"slow down"}`)}); err == nil {
		t.Error("no error")
	} else if ne := new(neutral.Error); !errors.As(err, &ne) || ne.Kind != neutral.ErrRateLimit {
		t.Errorf("%v", err)
	}
	w = codec{}.EncodeError(&neutral.Error{Kind: neutral.ErrNotFound, Message: "gone", Origin: "openai.embeddings"})
	if w.Status != 404 || string(w.Body) != `{"code":"resource_not_exists","message":"gone"}` {
		t.Errorf("%d %s", w.Status, w.Body)
	}
}

func TestTruncated(t *testing.T) {
	body := read(t, "get_01_task_completed_with_results.response.json")
	cut := body[:len(body)/2]
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 200, Body: cut}); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("%v", err)
	}
}

func TestPassthrough(t *testing.T) {
	body := read(t, "get_09_marengo_3_5_image_single_asset_scope_visual_embedding_with_uncertainty.response.json")
	sc, err := codec{}.ScanBody(body)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Usage == nil || sc.Usage.InputTokens != 0 || sc.Usage.InputByModality["image"] != 1024 || len(sc.Usage.Raw) == 0 {
		t.Errorf("%+v", sc.Usage)
	}
	sc, err = codec{}.ScanBody(read(t, "sync_00_text_embedding_response.response.json"))
	if err != nil || sc.Usage != nil {
		t.Errorf("%+v %v", sc, err)
	}
}

// A usage of another dialect: the counts per content type are written; a total the wire has no place for
// is lost (reported, never split into a type).
func TestUsageOfOtherDialect(t *testing.T) {
	r := &neutral.EmbeddingResponse{Vectors: []neutral.Vector{{Type: neutral.VectorFloat, Float: []float32{0.5}, Dimensions: 1, Modality: "image"}},
		Usage: &neutral.Usage{InputTokens: 30, InputByModality: map[string]int{"image": 10}, Reported: neutral.UsageInputTokens}}
	d := &wire.Diagnosis{}
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: d, ListLoss: true})
	if err != nil {
		t.Fatal(err)
	}
	if string(w.Body) != `{"data":[{"embedding":[0.5],"embedding_option":"visual"}],"usage":{"input_tokens":{"image":10}}}` {
		t.Error(string(w.Body))
	}
	lost := false
	for _, is := range d.Issues {
		lost = lost || strings.Contains(is.Path, "usage.input_tokens")
	}
	if !lost {
		t.Errorf("the total is not reported lost: %v", d.Issues)
	}
}
