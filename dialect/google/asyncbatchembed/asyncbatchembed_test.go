package asyncbatchembed

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// createRef is the REST sample of https://aistudio.google.com/api-reference/batch-api/async-batch-embed-content.md,
// its "string" placeholders filled in (model, displayName, fileName).
const createRef = `{
  "batch": {
    "model": "models/gemini-embedding-2",
    "displayName": "my-embeddings",
    "inputConfig": {
      "fileName": "files/abc-123"
    }
  }
}`

// operation is an Operation as the async-batch-embed-content reference describes its answer (name,
// metadata an EmbedContentBatch, done, response {output {responsesFile}}); the page shows no filled
// example, so the members are the reference's, with values of the documented types. The state word is
// the guide's (https://aistudio.google.com/docs/batch-mode.md), JOB_STATE_SUCCEEDED.
const operation = `{"name":"batches/123456","metadata":{"name":"batches/123456","model":"models/gemini-embedding-2","displayName":"my-embeddings","inputConfig":{"fileName":"files/abc-123"},"createTime":"2026-11-20T08:00:00.123456Z","endTime":"2026-11-20T09:00:00Z","updateTime":"2026-11-20T09:00:00Z","batchStats":{"requestCount":"3","successfulRequestCount":"2","failedRequestCount":"1","pendingRequestCount":"0"},"state":"JOB_STATE_SUCCEEDED"},"done":true,"response":{"output":{"responsesFile":"files/out-1"}}}`

func in(method, path, body string) *wire.Inbound {
	return &wire.Inbound{Method: method, Path: path, Body: []byte(body)}
}

func TestCreateReference(t *testing.T) {
	r, err := codec{}.DecodeRequest(in("POST", "v1beta/models/gemini-embedding-2:asyncBatchEmbedContent", createRef))
	if err != nil {
		t.Fatal(err)
	}
	if r.Operation != neutral.OpCreate || r.Model != "gemini-embedding-2" || r.Name != "my-embeddings" || r.Input.FileID != "files/abc-123" {
		t.Fatalf("%+v", r)
	}
	var d wire.Diagnosis
	codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
	if len(d.Issues) > 0 {
		t.Fatalf("%+v", d.Issues)
	}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"batch":{"model":"models/gemini-embedding-2","displayName":"my-embeddings","inputConfig":{"fileName":"files/abc-123"}}}`
	if string(out.Body.Flat()) != want || out.Path != "v1beta/models/gemini-embedding-2:asyncBatchEmbedContent" {
		t.Fatalf("%s %s", out.Path, out.Body.Flat())
	}
	if p, err := (codec{}).Peek(in("POST", out.Path, createRef)); err != nil || p.Model != "gemini-embedding-2" {
		t.Fatal(p, err)
	}
	if _, err := (codec{}).DecodeRequest(in("POST", out.Path, `{"batch":{"model":"models/a","model":"models/a"}}`)); err == nil {
		t.Fatal("model named twice")
	}
}

func TestOperations(t *testing.T) {
	limit := 10
	for _, c := range []struct {
		r            neutral.BatchRequest
		method, path string
	}{
		{neutral.BatchRequest{Operation: neutral.OpGet, ID: "batches/123456"}, "GET", "v1beta/batches/123456"},
		{neutral.BatchRequest{Operation: neutral.OpCancel, ID: "batches/123456"}, "POST", "v1beta/batches/123456:cancel"},
		{neutral.BatchRequest{Operation: neutral.OpDelete, ID: "batches/123456"}, "DELETE", "v1beta/batches/123456"},
		{neutral.BatchRequest{Operation: neutral.OpList, Page: &neutral.Page{Limit: &limit, After: "tok"}}, "GET", "v1beta/batches?pageSize=10&pageToken=tok"},
		{neutral.BatchRequest{Operation: neutral.OpUpdate, ID: "batches/123456", Name: "renamed"}, "PATCH", "v1beta/batches/123456:updateEmbedContentBatch?updateMask=displayName"},
	} {
		var d wire.Diagnosis
		codec{}.CheckRequest(&c.r, wire.EncodeOptions{}, &d)
		if len(d.Issues) > 0 {
			t.Fatalf("%s: %+v", c.r.Operation, d.Issues)
		}
		out, err := codec{}.EncodeRequest(&c.r, wire.EncodeOptions{})
		if err != nil || out.Method != c.method || out.Path != c.path {
			t.Fatalf("%v %s %s", err, out.Method, out.Path)
		}
		back, err := codec{}.DecodeRequest(out.Inbound())
		if err != nil || back.Operation != c.r.Operation || back.ID != c.r.ID {
			t.Fatalf("%v %+v", err, back)
		}
	}
	// a poll and a cancel are the job interfaces' requests
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("123456").Inbound()); !ok || id != "batches/123456" {
		t.Fatal(id, ok)
	}
	if id, ok := (codec{}).DecodeCancel(codec{}.EncodeCancel("batches/123456").Inbound()); !ok || id != "batches/123456" {
		t.Fatal(id, ok)
	}
	c, err := codec{}.DecodeCancelled(wire.JSONResponse([]byte(`{}`)))
	if err != nil || c.ID != "" {
		t.Fatal(c, err)
	}
}

func TestCheckRequest(t *testing.T) {
	var d wire.Diagnosis
	codec{}.CheckRequest(&neutral.BatchRequest{Operation: neutral.OpCreate, Input: &neutral.Media{URL: "https://x"}, Window: "24h"}, wire.EncodeOptions{}, &d)
	var got []string
	for _, is := range d.Issues {
		got = append(got, is.Path+" "+is.Code)
	}
	want := "model field_required|name field_required|input media_source_unrepresentable|window field_unrepresentable"
	if strings.Join(got, "|") != want {
		t.Fatalf("got %v", got)
	}
	d = wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.BatchRequest{Operation: neutral.OpResume, ID: "x"}, wire.EncodeOptions{}, &d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "operation_unrepresentable" {
		t.Fatalf("%+v", d.Issues)
	}
}

func TestOperationResponse(t *testing.T) {
	r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(operation)))
	if err != nil {
		t.Fatal(err)
	}
	b := r.Batches[0]
	if b.ID != "batches/123456" || b.Status != neutral.JobCompleted || b.Detail != "JOB_STATE_SUCCEEDED" || b.Model != "gemini-embedding-2" ||
		b.Output.FileID != "files/out-1" || b.Counts.Total != 3 || b.Counts.Failed != 1 || b.CreatedAt == 0 || b.CompletedAt == 0 {
		t.Fatalf("%+v", b)
	}
	var d wire.Diagnosis
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: &d})
	if err != nil || len(d.Issues) > 0 {
		t.Fatalf("%v %+v", err, d.Issues)
	}
	back, err := codec{}.DecodeResponse(w)
	if err != nil || back.Batches[0].CreatedAt != b.CreatedAt || back.Batches[0].Output.FileID != "files/out-1" {
		t.Fatalf("%v %s", err, w.Body)
	}
	if !strings.Contains(string(w.Body), `"createTime":"2026-11-20T08:00:00.123456Z"`) || !strings.Contains(string(w.Body), `"pendingRequestCount":"0"`) {
		t.Fatalf("%s", w.Body)
	}
	// a failed operation: the rpc status is the job's error; a cancelled one ends with code 1
	r, err = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"name":"batches/9","done":true,"error":{"code":1,"message":"cancelled"}}`)))
	if err != nil || r.Batches[0].Status != neutral.JobCancelled || r.Batches[0].Error.Type != "CANCELLED" {
		t.Fatalf("%v %+v", err, r)
	}
	// the list (https://aistudio.google.com/api-reference/batch-api/list-batches.md's members)
	r, err = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"operations":[` + operation + `],"nextPageToken":"n"}`)))
	if err != nil || r.Operation != neutral.OpList || len(r.Batches) != 1 || r.Next != "n" || !r.HasMore {
		t.Fatalf("%v %+v", err, r)
	}
	if _, err := (codec{}).EncodeResponse(r, wire.ResponseOptions{Diag: &d}); err != nil || len(d.Issues) > 0 {
		t.Fatalf("%v %+v", err, d.Issues)
	}
	// an update answers the EmbedContentBatch itself; cancel and delete answer nothing
	r, err = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"name":"batches/9","model":"models/gemini-embedding-2","displayName":"renamed","state":"BATCH_STATE_RUNNING"}`)))
	if err != nil || r.Operation != neutral.OpUpdate || r.Batches[0].Status != neutral.JobRunning {
		t.Fatalf("%v %+v", err, r)
	}
	w, _ = codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if string(w.Body) != `{"name":"batches/9","model":"models/gemini-embedding-2","displayName":"renamed","state":"BATCH_STATE_RUNNING"}` {
		t.Fatalf("%s", w.Body)
	}
	r, err = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{}`)))
	if err != nil || len(r.Batches) != 0 {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestInlinedRequests(t *testing.T) {
	dims := 768
	er := &neutral.EmbeddingRequest{Model: "gemini-embedding-001", Purpose: "document", Dimensions: &dims, Inputs: []neutral.EmbeddingInput{
		{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}, Title: "A"},
		{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte{1, 2, 3}}}}},
	}}
	er.Inputs[0].Extra.Set(Name, "metadata", []byte(`{"key":"request-1"}`))
	b := &neutral.BatchRequest{Operation: neutral.OpCreate, Name: "inline"}
	if err := SetInlinedRequests(b, er, wire.EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	var d wire.Diagnosis
	codec{}.CheckRequest(b, wire.EncodeOptions{}, &d)
	if len(d.Issues) > 0 {
		t.Fatalf("%+v", d.Issues)
	}
	out, err := codec{}.EncodeRequest(b, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	body := string(out.Body.Flat())
	if !strings.Contains(body, `{"request":{"model":"models/gemini-embedding-001","content":{"parts":[{"text":"a"}]},"embedContentConfig":{"title":"A","taskType":"RETRIEVAL_DOCUMENT","outputDimensionality":768}},"metadata":{"key":"request-1"}}`) ||
		!strings.Contains(body, `"data":"AQID"`) {
		t.Fatal(body)
	}
	back, err := codec{}.DecodeRequest(out.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	got, err := InlinedRequests(back)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Inputs) != 2 || got.Purpose != "document" || *got.Dimensions != 768 || got.Inputs[0].Title != "A" ||
		!bytes.Equal(got.Inputs[1].Parts[0].Media.Data, []byte{1, 2, 3}) || string(got.Inputs[0].Extra.Of(Name)["metadata"]) != `{"key":"request-1"}` {
		t.Fatalf("%+v", got)
	}
	again, _ := codec{}.EncodeRequest(back, wire.EncodeOptions{})
	if !bytes.Equal(again.Body.Flat(), out.Body.Flat()) {
		t.Fatalf("not byte-equal:\n%s\n%s", out.Body.Flat(), again.Body.Flat())
	}
}

// resultFile has the three line shapes ReadResultFile reads (an EmbedContentResponse, a keyed response,
// a status), built from the reference's members: the pages show no responses file.
const resultFile = `{"embedding":{"values":[0.5,1]},"usageMetadata":{"promptTokenCount":3}}
{"key":"request-2","response":{"embedding":{"values":[2,3]},"usageMetadata":{"promptTokenCount":4}}}
{"code":3,"message":"Request contains an invalid argument."}
`

func TestReadResultFile(t *testing.T) {
	r, err := codec{}.ReadResultFile(strings.NewReader(resultFile), http.Header{}, wire.BodyLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Vectors) != 2 || r.Vectors[1].Input != 1 || r.Vectors[1].Float[0] != 2 || string(r.Vectors[1].Extra.Of(Name)["key"]) != `"request-2"` ||
		len(r.Failures) != 1 || r.Failures[0].Input != 2 || r.Failures[0].Error.Type != "INVALID_ARGUMENT" ||
		r.Usage.InputTokens != 7 || r.Usage.Calls != 3 || len(r.Parts) != 3 {
		t.Fatalf("%+v %+v", r, r.Usage)
	}
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	zw.Write([]byte(resultFile))
	zw.Close()
	if r, err := (codec{}).ReadResultFile(&z, http.Header{"Content-Encoding": {"gzip"}}, wire.BodyLimits{}); err != nil || len(r.Vectors) != 2 {
		t.Fatal(err)
	}
	if _, err := (codec{}).ReadResultFile(strings.NewReader(`{"unknown":1}`), http.Header{}, wire.BodyLimits{}); err == nil {
		t.Fatal("an unknown line")
	}
}

func TestInlinedResponses(t *testing.T) {
	op := `{"name":"batches/1","metadata":{"state":"BATCH_STATE_SUCCEEDED"},"done":true,"response":{"output":{"inlinedResponses":{"inlinedResponses":[
{"response":{"embedding":{"values":[1]},"usageMetadata":{"promptTokenCount":2}},"metadata":{"key":"a"}},
{"error":{"code":3,"message":"bad"}}]}}}}`
	r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(op)))
	if err != nil {
		t.Fatal(err)
	}
	e, err := InlinedResponses(&r.Batches[0])
	if err != nil || len(e.Vectors) != 1 || len(e.Failures) != 1 || e.Failures[0].Input != 1 || string(e.Vectors[0].Extra.Of(Name)["metadata"]) != `{"key":"a"}` {
		t.Fatalf("%v %+v", err, e)
	}
}

func TestErrors(t *testing.T) {
	e := codec{}.DecodeError(&wire.Response{Status: 404, Body: []byte(`{"error":{"code":404,"message":"not found","status":"NOT_FOUND"}}`)})
	if e.Kind != neutral.ErrNotFound || e.Origin != Name {
		t.Fatalf("%+v", e)
	}
}

// Each call's usage object in a result file reads on its own as the file reader read it.
func TestDecodeUsageMatchesResultFile(t *testing.T) {
	r, err := codec{}.ReadResultFile(strings.NewReader(resultFile), http.Header{}, wire.BodyLimits{})
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, u := range r.Parts {
		if u == nil {
			continue
		}
		seen++
		rep, err := AsyncBatchEmbedContent.DecodeUsage(u.Raw)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(rep.Usage.Raw, u.Raw) || !reflect.DeepEqual(rep.Usage, *u) {
			t.Errorf("read in the file %+v, on its own %+v", *u, rep.Usage)
		}
	}
	if seen != 2 {
		t.Fatalf("%d usage objects", seen)
	}
}
