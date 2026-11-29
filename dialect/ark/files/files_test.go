package files

import (
	"net/http"
	"os"
	"reflect"
	"sort"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/form"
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

func fields(t *testing.T, w *wire.Inbound) form.Form {
	t.Helper()
	parts, err := form.Scan(nil, w.Headers.Get("Content-Type"), w.Body, form.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var f form.Form
	for _, p := range parts {
		if p.File() {
			f.AddFile(string(p.Name), string(p.Filename), string(p.ContentType), p.Value)
		} else {
			f.Add(string(p.Name), string(p.Value))
		}
	}
	return f
}

// The upload forms of the reference's cURL examples: a file with a frame rate, and a tos:// URI stored
// in the caller's bucket with a preprocessing model.
func TestUploads(t *testing.T) {
	var file form.Form
	file.Add("purpose", "user_data")
	file.AddFile("file", "ark_video.mp4", "video/mp4", []byte("\x00\x00\x00\x18ftypmp42"))
	file.Add("preprocess_configs[video][fps]", "0.3")
	var tos form.Form
	tos.Add("purpose", "user_data")
	tos.Add("url", "tos://my-bucket/videos/long-video.mp4")
	tos.Add("tos[bucket]", "my-bucket")
	tos.Add("tos[prefix]", "ark-files/")
	tos.Add("preprocess_configs[video][model]", "doubao-seed-2-1-pro-260915")
	tos.Add("preprocess_configs[video][max_video_tokens]", "200000")
	tos.Add("preprocess_configs[video][min_frames]", "16")
	tos.Add("expire_at", "1780643996")
	for _, f := range []form.Form{file, tos} {
		body, ct, err := f.Encode()
		if err != nil {
			t.Fatal(err)
		}
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Headers: http.Header{"Content-Type": {ct}}, Body: body.Flat()})
		if err != nil {
			t.Fatal(err)
		}
		if r.Operation != neutral.OpCreate || r.Purpose != "user_data" || r.File == nil {
			t.Fatalf("%+v", r)
		}
		w := encode(t, r)
		// Extra objects go out in name order; the order of form fields carries no meaning.
		byName := func(f form.Form) form.Form {
			g := append(form.Form(nil), f...)
			sort.SliceStable(g, func(i, j int) bool { return g[i].Name < g[j].Name })
			return g
		}
		if got := fields(t, w.Inbound()); !reflect.DeepEqual(byName(got), byName(f)) {
			t.Errorf("form\nwant %+v\ngot  %+v", f, got)
		}
	}
	body, ct, _ := tos.Encode()
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Headers: http.Header{"Content-Type": {ct}}, Body: body.Flat()})
	jsontest.Same(t, "preprocess_configs", []byte(`{"video":{"model":"doubao-seed-2-1-pro-260915","max_video_tokens":200000,"min_frames":16}}`), r.Extra.Of(Name)["preprocess_configs"])
	if r.File.URL != "tos://my-bucket/videos/long-video.mp4" || r.ExpiresAt != 1780643996 {
		t.Errorf("%+v", r)
	}
}

func TestOperations(t *testing.T) {
	limit := 20
	for _, c := range []struct {
		req          neutral.FileRequest
		method, path string
	}{
		{neutral.FileRequest{Operation: neutral.OpGet, ID: "file-20251119****"}, "GET", "files/file-20251119%2A%2A%2A%2A"},
		{neutral.FileRequest{Operation: neutral.OpDelete, ID: "file-20251014203105-ll4pb"}, "DELETE", "files/file-20251014203105-ll4pb"},
		{neutral.FileRequest{Operation: neutral.OpList}, "GET", "files"},
		{neutral.FileRequest{Operation: neutral.OpList, Purpose: "agent", Page: &neutral.Page{Limit: &limit, After: "file-20251014203036-24jvn", Order: "asc"}},
			"GET", "files?after=file-20251014203036-24jvn&limit=20&order=asc&purpose=agent"},
	} {
		w := encode(t, &c.req)
		if w.Method != c.method || w.Path != c.path {
			t.Fatalf("%+v: %+v", c.req, w)
		}
		back, err := codec{}.DecodeRequest(w.Inbound())
		if err != nil || !reflect.DeepEqual(*back, c.req) {
			t.Errorf("%+v\n%+v %v", c.req, back, err)
		}
	}
	content := &neutral.FileRequest{Operation: neutral.OpContent, ID: "x"}
	if _, err := (codec{}).EncodeRequest(content, wire.EncodeOptions{}); err == nil {
		t.Error("content should be refused")
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(content, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "request_invalid") || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("content: %v", d.Issues)
	}
}

// encode checks a request, which must have no issue, and encodes it.
func encode(t *testing.T, r *neutral.FileRequest) *wire.Outbound {
	t.Helper()
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatalf("issues: %v", d.Issues)
	}
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// What Ark's file requests have no place for is removed by the first actions; an upload needs a purpose.
func TestIssues(t *testing.T) {
	secs := 3 * 86400
	up := &neutral.FileRequest{Operation: neutral.OpCreate, Purpose: "user_data", File: &neutral.Media{URL: "https://example.com/a.mp4"},
		ExpiresAfter: &secs, Page: &neutral.Page{After: "x"},
		Extra: neutral.Extra{"openai.files": {"x": []byte(`1`)}}}
	w, d := dialecttest.Encode(t, codec{}, up, wire.EncodeOptions{})
	for _, path := range []string{"expires_after", "page", "extra[openai.files][x]"} {
		if !dialecttest.Has(d, path, "") {
			t.Errorf("no issue at %s: %v", path, d.Issues)
		}
	}
	if f := fields(t, w.Inbound()); len(f) != 2 {
		t.Errorf("form %+v", f)
	}
	if up.Page == nil || up.ExpiresAfter == nil {
		t.Error("the request was changed")
	}
	list := &neutral.FileRequest{Operation: neutral.OpList, Page: &neutral.Page{Before: "b", After: "a"}}
	w, d = dialecttest.Encode(t, codec{}, list, wire.EncodeOptions{})
	if !dialecttest.Has(d, "page.before", "field_unrepresentable") || w.Path != "files?after=a" {
		t.Errorf("%v %s", d.Issues, w.Path)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.FileRequest{Operation: neutral.OpCreate, File: &neutral.Media{URL: "u"}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "purpose", "request_invalid") {
		t.Errorf("%v", d.Issues)
	}
}

func TestResponses(t *testing.T) {
	for _, name := range []string{"upload_response.json", "url_upload_response.json", "large_video_upload_response.json",
		"get_response.json", "list_response.json", "delete_response.json"} {
		body := read(t, name)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(name, err)
		}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(name, err)
		}
		jsontest.Same(t, name, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "list_response.json")))
	if len(r.Files) != 2 || r.Next != "file-20251014203036-24jvn" || r.HasMore || *r.Files[1].Bytes != 601 || r.Files[0].MIMEType != "video/mp4" {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "delete_response.json")))
	if !r.Deleted || r.Files[0].ID != "file-20251014****" {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "upload_response.json")))
	if f := r.Files[0]; f.Status != "processing" || f.ExpiresAt != 1761364107 || f.Extra.Of(Name)["preprocess_configs"] == nil {
		t.Errorf("%+v", f)
	}
}
