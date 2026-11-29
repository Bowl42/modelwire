package images

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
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

func jsonRequest(path string, body []byte) *wire.Inbound {
	return &wire.Inbound{Method: "POST", Path: path, Headers: http.Header{"Content-Type": {"application/json"}}, Body: body}
}

func roundTrip(t *testing.T, c codec, file string) *neutral.ImageRequest {
	t.Helper()
	body := read(t, file)
	r, err := c.DecodeRequest(jsonRequest(c.path(), body))
	if err != nil {
		t.Fatal(err)
	}
	d := &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatalf("issues: %v", d.Issues)
	}
	w, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if w.Path != c.path() {
		t.Errorf("path %s", w.Path)
	}
	jsontest.Same(t, file, body, w.Body.Flat())
	return r
}

func TestRequests(t *testing.T) {
	r := roundTrip(t, codec{}, "generate_request.json")
	if r.Model != "gpt-image-2.5-flare" || r.Size != "1024x1024" || *r.N != 1 || *r.PartialImages != 1 || r.User != "user-1234" {
		t.Errorf("decoded %+v", r)
	}
	r = roundTrip(t, codec{Edit: true}, "edit_request_url.json")
	if len(r.Inputs) != 1 || r.Inputs[0].Media.URL != "https://example.com/source-image.png" || r.Inputs[0].Role != neutral.RoleSource {
		t.Errorf("inputs %+v", r.Inputs)
	}
	r = roundTrip(t, codec{Edit: true}, "edit_request_file_id.json")
	if len(r.Inputs) != 2 || r.Inputs[1].Role != neutral.RoleMask || r.Inputs[1].Media.FileID != "file-mask123" {
		t.Errorf("inputs %+v", r.Inputs)
	}
	p, err := codec{}.Peek(jsonRequest(GenerationsPath, read(t, "generate_request.json")))
	if err != nil || p.Model != "gpt-image-2.5-flare" || p.Stream {
		t.Errorf("peek %+v %v", p, err)
	}
}

// The multipart form of the edit example: four image[] files and a prompt, streamed (model and prompt
// first, as the encoder writes them).
func TestMultipartEdit(t *testing.T) {
	c := codec{Edit: true}
	var f form.Form
	f.Add("model", "gpt-image-1.5")
	f.Add("prompt", "Create a lovely gift basket with these four items in it")
	for _, n := range []string{"body-lotion.png", "bath-bomb.png", "incense-kit.png", "soap.png"} {
		f.AddFile("image[]", n, "image/png", []byte("png bytes of "+n))
	}
	f.Add("stream", "true")
	body, ct, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	w := &wire.Inbound{Method: "POST", Path: EditsPath, Headers: http.Header{"Content-Type": {ct}}, Body: body.Flat()}
	r, err := c.DecodeRequest(w)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Inputs) != 4 || r.Inputs[3].Media.Filename != "soap.png" || !r.Stream || r.Prompt == "" {
		t.Fatalf("decoded %+v", r)
	}
	d := &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	out, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	g, err := form.Scan(nil, out.Headers.Get("Content-Type"), out.Body.Flat(), formOptions)
	if err != nil {
		t.Fatal(err)
	}
	if len(g) != len(f) {
		t.Fatalf("fields %d, want %d", len(g), len(f))
	}
	for i := range f {
		value := []byte(f[i].Value)
		if f[i].File() {
			value = f[i].Data
		}
		if string(g[i].Name) != f[i].Name || !bytes.Equal(g[i].Value, value) || string(g[i].Filename) != f[i].Filename {
			t.Errorf("field %d: %+v, want %+v", i, g[i], f[i])
		}
	}
	p, err := c.Peek(w)
	if err != nil || p.Model != "gpt-image-1.5" || !p.Stream {
		t.Errorf("peek %+v %v", p, err)
	}
}

// A neutral edit with inline images and a mask goes as a form; with a URL input it goes as JSON.
func TestEditEncodingChoice(t *testing.T) {
	c := codec{Edit: true}
	r := &neutral.ImageRequest{Model: "gpt-image-2.5-sunburst", Prompt: "A sunlit indoor lounge area with a pool containing a flamingo",
		Inputs: []neutral.MediaInput{
			{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{MIMEType: "image/png", Data: []byte{1}}},
			{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{MIMEType: "image/png", Data: []byte{2}}},
		}}
	w, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f, err := form.Scan(nil, w.Headers.Get("Content-Type"), w.Body.Flat(), formOptions)
	if err != nil {
		t.Fatal(err)
	}
	if !f[2].Is("image") || string(f[2].Filename) != "image0.png" || !f[3].Is("mask") {
		t.Errorf("form %+v", f)
	}
	r.Inputs[0].Media = neutral.Media{URL: "https://example.com/a.png"}
	w, err = c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"gpt-image-2.5-sunburst","prompt":"A sunlit indoor lounge area with a pool containing a flamingo",
		"images":[{"image_url":"https://example.com/a.png"}],"mask":{"image_url":"data:image/png;base64,Ag=="}}`
	jsontest.Same(t, "json edit", []byte(want), w.Body.Flat())
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"generate_response.json", "response_full.json"} {
		body := read(t, file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, file, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "generate_response.json")))
	u := r.Usage
	if u.InputTokens != 50 || u.InputByModality["image"] != 40 || u.InputByModality["text"] != 10 || u.Units["images_out"] != "1" {
		t.Errorf("usage %+v", u)
	}
	if len(r.Images) != 1 || len(r.Images[0].Media.Data) != 8 {
		t.Errorf("images %+v", r.Images)
	}
}

func TestStreams(t *testing.T) {
	for _, tc := range []struct {
		c    codec
		file string
	}{{codec{}, "generate_stream.sse"}, {codec{Edit: true}, "edit_stream.sse"}} {
		body := read(t, tc.file)
		d := tc.c.NewEventDecoder(bytes.NewReader(body), wire.StreamContext{})
		var buf bytes.Buffer
		enc := tc.c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
		var types []neutral.ImageEventType
		for {
			e, err := d.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			types = append(types, e.Type)
			if err := enc.Write(e); err != nil {
				t.Fatal(err)
			}
		}
		if len(types) != 2 || types[0] != neutral.ImagePartial || types[1] != neutral.ImageCompleted {
			t.Errorf("%s: %v", tc.file, types)
		}
		jsontest.SameEvents(t, body, buf.Bytes())
	}
	// a stream cut before the completed event is truncated
	cut := strings.SplitN(string(read(t, "generate_stream.sse")), "\n\n", 2)[0] + "\n\n"
	d := codec{}.NewEventDecoder(strings.NewReader(cut), wire.StreamContext{})
	if _, err := d.Next(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Next(); err == nil || err == io.EOF {
		t.Errorf("want truncated, got %v", err)
	}
	// the event schema's full example keeps every field
	full := read(t, "event_partial_full.json")
	e, err := decodeEvent(full, GenerationsName, "image_generation.")
	if err != nil || e.Created != 1620000000 || e.Size != "1024x1024" {
		t.Fatalf("%+v %v", e, err)
	}
	var buf bytes.Buffer
	if err := (codec{}).NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events).Write(e); err != nil {
		t.Fatal(err)
	}
	jsontest.SameEvents(t, []byte("event: image_generation.partial_image\ndata: "+strings.Join(strings.Fields(string(full)), "")+"\n\n"), buf.Bytes())
}

func TestErrors(t *testing.T) {
	body := []byte(`{"error":{"message":"Invalid size","type":"invalid_request_error","param":null,"code":null}}`)
	e := codec{}.DecodeError(wire.JSONError(400, body))
	if e.Kind != neutral.ErrInvalidRequest || e.Message != "Invalid size" {
		t.Errorf("%+v", e)
	}
	out := codec{}.EncodeError(e)
	if out.Status != 400 {
		t.Errorf("status %d", out.Status)
	}
	jsontest.Same(t, "error", body, out.Body)
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 400, Body: body}); err == nil {
		t.Error("error status decoded as a response")
	}
}

func model(t *testing.T, id, d string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatalf("no %s", id)
	}
	v, err := m.For(d)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFit(t *testing.T) {
	m := model(t, "gpt-image-2", GenerationsName)
	n := 12
	r := &neutral.ImageRequest{Model: "gpt-image-2", Prompt: "otter", Size: "1536x864", Quality: "ultra", N: &n, Format: "webp"}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "n", "count_over_limit") || !dialecttest.Has(d, "quality", "") {
		t.Errorf("issues %v", d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"model":"gpt-image-2","prompt":"otter","n":10,"output_format":"webp","size":"1536x864"}`), w.Body.Flat())
	r.Size = "1000x1000" // not a multiple of 16
	_, d = dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 3 || !dialecttest.Has(d, "size", "value_unsupported") {
		t.Errorf("issues %v", d.Issues)
	}
	if *r.N != 12 || r.Size != "1000x1000" || r.Quality != "ultra" {
		t.Errorf("the request changed: %+v", r)
	}
}

// What the Images API has no place for: a reference image goes in images (as a source), a second mask is
// invalid, a generation takes no inputs, a seed has no field.
func TestIssues(t *testing.T) {
	seed := int64(7)
	r := &neutral.ImageRequest{Model: "gpt-image-2", Prompt: "otter", Seed: &seed, Inputs: []neutral.MediaInput{
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png", Detail: "high"}, Name: "a"},
		{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://example.com/m.png"}},
		{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://example.com/n.png"}},
	}}
	c := codec{Edit: true}
	if _, err := c.EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("two masks encoded")
	}
	w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
	for _, x := range []struct{ path, code string }{
		{"inputs[0].role", "input_role_unrepresentable"}, {"inputs[0].name", "input_name_unrepresentable"},
		{"inputs[0].media.detail", "media_field_unrepresentable"}, {"inputs[2]", "input_repeated"}, {"seed", "field_unrepresentable"},
	} {
		if !dialecttest.Has(d, x.path, x.code) {
			t.Errorf("no %s at %s: %v", x.code, x.path, d.Issues)
		}
	}
	for _, is := range d.Issues {
		if is.Path == "inputs[0].role" && (is.Actions[0].Edits[0].Op != wire.OpSet || string(is.Actions[0].Edits[0].After) != `"source"`) {
			t.Errorf("role action %+v", is.Actions)
		}
		if is.Path == "inputs[2]" && is.Kind != wire.Invalid {
			t.Errorf("kind %v", is.Kind)
		}
	}
	jsontest.Same(t, "edit", []byte(`{"model":"gpt-image-2","prompt":"otter","images":[{"image_url":"https://example.com/a.png"}],
		"mask":{"image_url":"https://example.com/m.png"}}`), w.Body.Flat())
	_, d = dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "inputs[0]", "input_unrepresentable") || !dialecttest.Has(d, "inputs[2]", "input_unrepresentable") {
		t.Errorf("generation issues %v", d.Issues)
	}
}
