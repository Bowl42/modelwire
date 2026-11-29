package files

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Test data, checked 2026-11-18: file.json, list.json and deleted.json are the response examples of
// https://developers.openai.com/api/reference/resources/files/methods/create, list and delete, and
// file_upload_nulls.json the null fields the create reference says an upload may return (assembled);
// deepseek_file.json and deepseek_list.json are the examples of https://api-docs.deepseek.com/guides/files_api
// (has_more set true, assembled); the Moonshot files follow the FileObject and FileListResponse schemas of
// https://platform.kimi.ai/docs/openapi.json, which gives no example (assembled).

func roundTrip(t *testing.T, file string) *neutral.FileResponse {
	t.Helper()
	body := dialecttest.Read(t, "testdata/"+file)
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	out, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, file, body, out.Body)
	return r
}

func TestResponses(t *testing.T) {
	r := roundTrip(t, "file.json")
	if f := r.Files[0]; len(r.Files) != 1 || f.ID != "file-abc123" || *f.Bytes != 120000 || f.ExpiresAt != 1680202602 || f.Status != "processed" {
		t.Errorf("%+v", r)
	}
	r = roundTrip(t, "file_upload_nulls.json")
	if f := r.Files[0]; f.Bytes != nil || f.ExpiresAt != 0 || f.Error != nil {
		t.Errorf("%+v", f)
	}
	r = roundTrip(t, "list.json")
	if len(r.Files) != 2 || r.HasMore || r.Next != "" {
		t.Errorf("%+v", r)
	}
	r = roundTrip(t, "deleted.json")
	if !r.Deleted || r.Files[0].ID != "file-abc123" {
		t.Errorf("%+v", r)
	}
	roundTrip(t, "deepseek_file.json")
	r = roundTrip(t, "deepseek_list.json")
	if !r.HasMore || r.Next != "file-api-0a1b2c3d4e5f60718293a4b5c6d7e8f9" {
		t.Errorf("%+v", r)
	}
	r = roundTrip(t, "moonshot_file.json")
	if f := r.Files[0]; f.Status != "error" || f.Error == nil || f.Error.Message != "the file could not be parsed" {
		t.Errorf("%+v", f)
	}
	r = roundTrip(t, "moonshot_list.json")
	if len(r.Files) != 1 {
		t.Errorf("%+v", r)
	}
	// content: Moonshot's extracted text, a JSONL file, a JSON file
	for _, wr := range []*wire.Response{
		{Status: 200, Headers: http.Header{"Content-Type": {"text/plain"}}, Body: []byte("# Report\n\ntext")},
		{Status: 200, Headers: http.Header{"Content-Type": {"application/octet-stream"}}, Body: []byte(`{"custom_id":"a"}` + "\n")},
		wire.JSONResponse([]byte(`{"name":"config","values":[1,2]}`)),
	} {
		r, err := codec{}.DecodeResponse(wr)
		if err != nil || r.Content == nil || !bytes.Equal(r.Content.Data, wr.Body) {
			t.Errorf("%+v %v", r, err)
		}
		out, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if !bytes.Equal(out.Body, wr.Body) || out.Headers.Get("Content-Type") != wr.Headers.Get("Content-Type") {
			t.Errorf("%+v", out)
		}
	}
}

func TestRequests(t *testing.T) {
	secs := 2592000
	up := &neutral.FileRequest{Operation: neutral.OpCreate, Purpose: "fine-tune", ExpiresAfter: &secs,
		File: &neutral.Media{Filename: "mydata.jsonl", MIMEType: "application/jsonl", Data: []byte(`{"prompt":"x"}` + "\n")}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(up, wire.EncodeOptions{}, d)
	w, err := codec{}.EncodeRequest(up, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 || w.Method != "POST" || w.Path != "files" {
		t.Fatalf("%+v %v %v", w, d.Issues, err)
	}
	// purpose before the file
	if bytes.Index(w.Body.Flat(), []byte("name=\"purpose\"")) > bytes.Index(w.Body.Flat(), []byte("filename=")) {
		t.Errorf("the file comes before the purpose:\n%s", w.Body.Flat())
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || back.Purpose != "fine-tune" || *back.ExpiresAfter != secs || back.File.Filename != "mydata.jsonl" || back.Extra != nil {
		t.Fatalf("%+v %v", back, err)
	}
	limit := 20
	for _, tc := range []struct {
		r            neutral.FileRequest
		method, path string
	}{
		{neutral.FileRequest{Operation: neutral.OpList, Purpose: "batch", Page: &neutral.Page{Limit: &limit, After: "file-abc123", Order: "asc"}},
			"GET", "files?after=file-abc123&limit=20&order=asc&purpose=batch"},
		{neutral.FileRequest{Operation: neutral.OpList}, "GET", "files"},
		{neutral.FileRequest{Operation: neutral.OpGet, ID: "file-abc123"}, "GET", "files/file-abc123"},
		{neutral.FileRequest{Operation: neutral.OpDelete, ID: "file-abc123"}, "DELETE", "files/file-abc123"},
		{neutral.FileRequest{Operation: neutral.OpContent, ID: "file-abc123"}, "GET", "files/file-abc123/content"},
	} {
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(&tc.r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(&tc.r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || w.Method != tc.method || w.Path != tc.path {
			t.Errorf("%s: %+v %v", tc.r.Operation, w, err)
			continue
		}
		back, err := codec{}.DecodeRequest(w.Inbound())
		if err != nil || back.Operation != tc.r.Operation || back.ID != tc.r.ID || back.Purpose != tc.r.Purpose {
			t.Errorf("%s: %+v %v", tc.r.Operation, back, err)
		}
	}
	if id, i, ok := (codec{}).DecodeContent(codec{}.EncodeContent("file-abc123", 0).Inbound()); !ok || id != "file-abc123" || i != 0 {
		t.Errorf("%s %d %v", id, i, ok)
	}
	cancel := &neutral.FileRequest{Operation: neutral.OpCancel, ID: "x"}
	if _, err := (codec{}).EncodeRequest(cancel, wire.EncodeOptions{}); err == nil {
		t.Error("cancel encoded")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(cancel, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_unrepresentable") || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("cancel: %v", d.Issues)
	}
	byURL := &neutral.FileRequest{Operation: neutral.OpCreate, File: &neutral.Media{URL: "https://example.com/a"}}
	if _, err := (codec{}).EncodeRequest(byURL, wire.EncodeOptions{}); err == nil {
		t.Error("an upload by URL encoded")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(byURL, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "file", "file_bytes_required") || !dialecttest.Has(d, "purpose", "purpose_required") {
		t.Errorf("upload by URL: %v", d.Issues)
	}
	// what the API has no place for is removed by the first actions
	w, d = dialecttest.Encode(t, codec{}, &neutral.FileRequest{Operation: neutral.OpList, Page: &neutral.Page{Before: "f", Number: &limit}}, wire.EncodeOptions{})
	if w.Path != "files" || !dialecttest.Has(d, "page.before", "field_unrepresentable") || !dialecttest.Has(d, "page.number", "field_unrepresentable") {
		t.Errorf("list: %s %v", w.Path, d.Issues)
	}
	w, d = dialecttest.Encode(t, codec{}, &neutral.FileRequest{Operation: neutral.OpGet, ID: "f", Purpose: "batch"}, wire.EncodeOptions{})
	if w.Path != "files/f" || len(d.Issues) != 1 || !dialecttest.Has(d, "purpose", "field_unrepresentable") {
		t.Errorf("get: %s %v", w.Path, d.Issues)
	}
	up.ExpiresAt = 1
	w, d = dialecttest.Encode(t, codec{}, up, wire.EncodeOptions{})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "expires_at", "field_unrepresentable") || bytes.Contains(w.Body.Flat(), []byte("expires_at\"")) {
		t.Errorf("upload: %v", d.Issues)
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Method: "PUT", Path: "files/x"}); err == nil {
		t.Error("PUT decoded")
	}
}

func TestErrors(t *testing.T) {
	e := codec{}.DecodeError(wire.JSONError(404, []byte(`{"error":{"message":"No such File object: file-x","type":"invalid_request_error","param":"id","code":null}}`)))
	if e.Kind != neutral.ErrNotFound || e.Origin != Name {
		t.Errorf("%+v", e)
	}
	if _, err := (codec{}).DecodeResponse(wire.JSONError(404, []byte(`{}`))); err == nil {
		t.Error("an error status decoded")
	}
}
