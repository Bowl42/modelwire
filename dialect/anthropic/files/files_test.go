package files

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Test data, checked 2026-11-18: file.json, deleted.json and list.json are the response examples of
// https://platform.claude.com/docs/en/api/files/upload, delete and list (list.json with a page_ cursor in
// place of the example's placeholder, and file_no_expiry.json with the null expires_at the reference
// documents: assembled); deepseek_file.json and deepseek_list.json are the examples of
// https://api-docs.deepseek.com/guides/files_api.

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
	if f := r.Files[0]; f.CreatedAt != 1744742244 || f.ExpiresAt != 1747334244 || *f.Bytes != 102400 || *f.Downloadable || f.MIMEType != "application/pdf" {
		t.Errorf("%+v", f)
	}
	if f := roundTrip(t, "file_no_expiry.json").Files[0]; f.ExpiresAt != 0 {
		t.Errorf("%+v", f)
	}
	r = roundTrip(t, "list.json")
	if !r.HasMore || r.Next != "page_MjAyNS0wNC0xNVQxODozNzoyNFo" || len(r.Files) != 1 {
		t.Errorf("%+v", r)
	}
	if r = roundTrip(t, "deleted.json"); !r.Deleted || r.Files[0].ID != "file_011CNha8iCJcU1wXNR6q4V8w" {
		t.Errorf("%+v", r)
	}
	if r = roundTrip(t, "deepseek_file.json"); r.Files[0].CreatedAt != 1767225600 {
		t.Errorf("%+v", r)
	}
	if r = roundTrip(t, "deepseek_list.json"); r.HasMore || len(r.Files) != 1 {
		t.Errorf("%+v", r)
	}
	// the last page of the generally available list
	last := []byte(`{"data":[],"next_page":null}`)
	r, err := codec{}.DecodeResponse(wire.JSONResponse(last))
	if err != nil || r.HasMore || len(r.Files) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	out, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	jsontest.Same(t, "last page", last, out.Body)
	// a changed time is written from the Unix time
	f := roundTrip(t, "file.json").Files[0]
	f.ExpiresAt += 60
	out, _ = codec{}.EncodeResponse(&neutral.FileResponse{Files: []neutral.File{f}}, wire.ResponseOptions{})
	if !bytes.Contains(out.Body, []byte(`"expires_at":"2025-05-15T18:38:24Z"`)) {
		t.Errorf("%s", out.Body)
	}
	// the download
	pdf := &wire.Response{Status: 200, Headers: http.Header{"Content-Type": {"application/pdf"}}, Body: []byte("%PDF")}
	if r, err := (codec{}).DecodeResponse(pdf); err != nil || r.Content == nil || string(r.Content.Data) != "%PDF" {
		t.Errorf("%+v %v", r, err)
	}
}

func TestRequests(t *testing.T) {
	secs := 3600
	up := &neutral.FileRequest{Operation: neutral.OpCreate, ExpiresAfter: &secs, File: &neutral.Media{Filename: "document.pdf", MIMEType: "application/pdf", Data: []byte("%PDF")}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(up, wire.EncodeOptions{}, d)
	w, err := codec{}.EncodeRequest(up, wire.EncodeOptions{APIVersion: "2026-10-21"})
	if err != nil || len(d.Issues) > 0 || w.Path != "v1/files" || w.Headers.Get("Anthropic-Version") != "2026-10-21" {
		t.Fatalf("%+v %v %v", w, d.Issues, err)
	}
	if bytes.Contains(w.Body.Flat(), []byte(`name="purpose"`)) || !bytes.Contains(w.Body.Flat(), []byte(`name="expires_in_seconds"`)) {
		t.Errorf("%s", w.Body.Flat())
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || *back.ExpiresAfter != 3600 || back.File.Filename != "document.pdf" {
		t.Fatalf("%+v %v", back, err)
	}
	limit := 20
	for _, tc := range []struct {
		r            neutral.FileRequest
		method, path string
	}{
		{neutral.FileRequest{Operation: neutral.OpList, Page: &neutral.Page{Limit: &limit, After: "page_MjAyNS0wNC0xNVQxODozNzoyNFo"}},
			"GET", "v1/files?limit=20&page=page_MjAyNS0wNC0xNVQxODozNzoyNFo"},
		{neutral.FileRequest{Operation: neutral.OpList, Page: &neutral.Page{Limit: &limit, After: "file-api-1"}}, "GET", "v1/files?after_id=file-api-1&limit=20"},
		{neutral.FileRequest{Operation: neutral.OpList, Page: &neutral.Page{Before: "file-api-9"}}, "GET", "v1/files?before_id=file-api-9"},
		{neutral.FileRequest{Operation: neutral.OpGet, ID: "file_011CNha8iCJcU1wXNR6q4V8w"}, "GET", "v1/files/file_011CNha8iCJcU1wXNR6q4V8w"},
		{neutral.FileRequest{Operation: neutral.OpDelete, ID: "file_011CNha8iCJcU1wXNR6q4V8w"}, "DELETE", "v1/files/file_011CNha8iCJcU1wXNR6q4V8w"},
		{neutral.FileRequest{Operation: neutral.OpContent, ID: "file_011CNha8iCJcU1wXNR6q4V8w"}, "GET", "v1/files/file_011CNha8iCJcU1wXNR6q4V8w/content"},
	} {
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(&tc.r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(&tc.r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || w.Method != tc.method || w.Path != tc.path || w.Headers.Get("Anthropic-Version") == "" {
			t.Errorf("%s: %+v %v", tc.r.Operation, w, err)
			continue
		}
		back, err := codec{}.DecodeRequest(w.Inbound())
		if err != nil || back.Operation != tc.r.Operation || back.ID != tc.r.ID {
			t.Errorf("%s: %+v %v", tc.r.Operation, back, err)
		}
	}
	// ids[] are kept and sent again
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "GET", Path: "v1/files?ids[]=file_a&ids[]=file_b"})
	if err != nil {
		t.Fatal(err)
	}
	w, _ = dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if !strings.Contains(w.Path, "ids%5B%5D=file_a&ids%5B%5D=file_b") {
		t.Errorf("%s", w.Path)
	}
	// DeepSeek's compatible API takes a purpose, before the file
	up.Purpose = "text_recognition"
	w, _ = dialecttest.Encode(t, codec{}, up, wire.EncodeOptions{})
	if bytes.Index(w.Body.Flat(), []byte(`name="purpose"`)) < 0 || bytes.Index(w.Body.Flat(), []byte(`name="purpose"`)) > bytes.Index(w.Body.Flat(), []byte("filename=")) {
		t.Errorf("%s", w.Body.Flat())
	}
	// what the API has no place for is removed by the first actions
	var x neutral.Extra
	x.Set(Name, "ids", []byte(`"file_a"`))
	w, d = dialecttest.Encode(t, codec{}, &neutral.FileRequest{Operation: neutral.OpList, Purpose: "batch", Page: &neutral.Page{Order: "asc"}, Extra: x}, wire.EncodeOptions{})
	if w.Path != "v1/files" || len(d.Issues) != 3 || !dialecttest.Has(d, "purpose", "field_unrepresentable") || !dialecttest.Has(d, "page.order", "field_unrepresentable") ||
		!dialecttest.Has(d, "extra["+Name+"][ids]", "field_invalid") {
		t.Errorf("list: %s %v", w.Path, d.Issues)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.FileRequest{Operation: neutral.OpDelete}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "id", "file_id_required") || d.Issues[0].Kind != wire.Required {
		t.Errorf("delete: %v", d.Issues)
	}
	up.ExpiresAt = 1
	if _, d = dialecttest.Encode(t, codec{}, up, wire.EncodeOptions{}); len(d.Issues) != 1 || !dialecttest.Has(d, "expires_at", "field_unrepresentable") {
		t.Errorf("upload: %v", d.Issues)
	}
}

func TestErrors(t *testing.T) {
	body := []byte(`{"type":"error","error":{"type":"not_found_error","message":"File not found"},"request_id":"req_011"}`)
	e := codec{}.DecodeError(wire.JSONError(404, body))
	if e.Kind != neutral.ErrNotFound || e.Origin != Name || e.Message != "File not found" {
		t.Errorf("%+v", e)
	}
	if out := (codec{}).EncodeError(e); out.Status != 404 || !bytes.Contains(out.Body, []byte("not_found_error")) {
		t.Errorf("%d %s", out.Status, out.Body)
	}
}
