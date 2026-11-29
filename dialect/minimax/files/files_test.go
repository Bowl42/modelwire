package files

// Fixtures are the examples of https://platform.minimax.io/docs/api-reference/file-management-retrieve.md ,
// .../file-management-list.md and .../file-management-delete.md (their ${file_id} placeholders an id, the
// download URL a full one).

import (
	"net/http"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequests(t *testing.T) {
	for _, r := range []*neutral.FileRequest{
		{Operation: neutral.OpList, Purpose: "t2a_async_input"},
		{Operation: neutral.OpGet, ID: "176844028768320"},
		{Operation: neutral.OpContent, ID: "176844028768320"},
		{Operation: neutral.OpDelete, ID: "297990555456011", Purpose: "t2a_async_input"},
		{Operation: neutral.OpCreate, Purpose: "voice_clone", File: &neutral.Media{MIMEType: "audio/mpeg", Data: []byte("ID3"), Filename: "a.mp3"}},
	} {
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(err, d.Issues)
		}
		back, err := codec{}.DecodeRequest(w.Inbound())
		if err != nil || back.Operation != r.Operation || back.ID != r.ID || back.Purpose != r.Purpose {
			t.Errorf("%+v %v", back, err)
		}
	}
	w, _ := codec{}.EncodeRequest(&neutral.FileRequest{Operation: neutral.OpDelete, ID: "297990555456011", Purpose: "t2a_async_input"}, wire.EncodeOptions{})
	jsontest.Same(t, "delete", []byte(`{"file_id":297990555456011,"purpose":"t2a_async_input"}`), w.Body.Flat())
	c := codec{}.EncodeContent("176844028768320", 0)
	if id, i, ok := (codec{}).DecodeContent(c.Inbound()); !ok || id != "176844028768320" || i != 0 || c.Path != "v1/files/retrieve_content?file_id=176844028768320" {
		t.Error(c.Path, id)
	}
}

func TestCheckRequest(t *testing.T) {
	n := 3600
	r := &neutral.FileRequest{Operation: neutral.OpList, ExpiresAfter: &n, Page: &neutral.Page{After: "x"}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "expires_after", "field_unrepresentable") || !dialecttest.Has(d, "page", "field_unrepresentable") || len(d.Issues) != 2 {
		t.Error(d.Issues)
	}
	if w.Path != ListPath || r.Page == nil {
		t.Error(w.Path, r)
	}
	for _, r := range []*neutral.FileRequest{{Operation: neutral.OpGet}, {Operation: neutral.OpCreate, Purpose: "voice_clone"}, {Operation: "move"}} {
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) != 1 || d.Issues[0].Kind != wire.Required && d.Issues[0].Kind != wire.Invalid {
			t.Error(r.Operation, d.Issues)
		}
		if _, err := (codec{}).EncodeRequest(r, wire.EncodeOptions{}); err == nil {
			t.Error(r.Operation, "no error")
		}
	}
}

func TestResponses(t *testing.T) {
	for _, f := range []string{"retrieve_response.json", "list_response.json", "delete_response.json"} {
		body := read(t, f)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, f, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "retrieve_response.json")))
	if r.Files[0].ID != "176844028768320" || r.Files[0].URL == "" || *r.Files[0].Bytes != 5896337 {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeResponse(&wire.Response{Status: 200, Headers: http.Header{"Content-Type": {"video/mp4"}}, Body: []byte("mp4")})
	if string(r.Content.Data) != "mp4" {
		t.Error(r)
	}
	if _, err := (codec{}).DecodeResponse(wire.JSONResponse([]byte(`{"base_resp":{"status_code":1004,"status_msg":"auth"}}`))); err == nil {
		t.Error("no error")
	}
}
