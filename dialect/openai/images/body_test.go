package images

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"math/rand"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

// The reference's full response reads the same incrementally as whole.
func TestImageBodyReader(t *testing.T) {
	body, err := os.ReadFile("testdata/response_full.json")
	if err != nil {
		t.Fatal(err)
	}
	c := codec{}
	whole, err := c.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	br := c.NewImageBodyReader(bytes.NewReader(body))
	i, data, err := br.Next()
	if err != nil || i != 0 {
		t.Fatal(i, err)
	}
	got, err := io.ReadAll(data)
	if err != nil || !bytes.Equal(got, whole.Images[0].Media.Data) {
		t.Fatalf("image bytes %q %v, want %q", got, err, whole.Images[0].Media.Data)
	}
	if _, _, err := br.Next(); err != io.EOF {
		t.Fatalf("after the last image: %v", err)
	}
	r, err := br.Response()
	if err != nil {
		t.Fatal(err)
	}
	whole.Images[0].Media.Data = nil
	if !reflect.DeepEqual(r, whole) {
		t.Errorf("response\n%+v\nwant\n%+v", r, whole)
	}
}

// Images left unread are skipped; images given by URL are not returned; escapes in the base64 are undone.
func TestImageBodyReaderSkips(t *testing.T) {
	body := `{"created":1,"data":[{"revised_prompt":"a \"b\"","b64_json":"aGVs\/bG8=","x":[1,{"y":"}"}]},{"url":"https://example.com/i.png"},
		{"b64_json":"d29y\nbGQ="}],"output_format":"jpeg"}`
	br := codec{}.NewImageBodyReader(strings.NewReader(body))
	i, _, err := br.Next()
	if err != nil || i != 0 {
		t.Fatal(i, err)
	}
	i, data, err := br.Next()
	if err != nil || i != 2 {
		t.Fatal(i, err)
	}
	if b, _ := io.ReadAll(data); string(b) != "world" {
		t.Errorf("%q", b)
	}
	r, err := br.Response()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Images) != 3 || r.Images[0].RevisedPrompt != `a "b"` || r.Images[1].Media.URL == "" || r.Images[2].Media.MIMEType != "image/jpeg" ||
		r.Images[1].Media.MIMEType != "" || r.Images[0].Extra.Of(GenerationsName)["x"] == nil {
		t.Errorf("%+v", r)
	}
	if _, err := (codec{}).NewImageBodyReader(strings.NewReader(`{"data":[{"b64_json":"aGVs`)).Response(); err == nil {
		t.Error("a cut body read whole")
	}
}

// A 24 MB image is read without allocating anything near its size.
func TestImageBodyReaderMemory(t *testing.T) {
	img := make([]byte, 24<<20)
	rand.New(rand.NewSource(1)).Read(img)
	want := sha256.Sum256(img)
	body := []byte(`{"created":1713833628,"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString(img) + `"}],"usage":{"total_tokens":100,"input_tokens":50,"output_tokens":50,"input_tokens_details":{"text_tokens":10,"image_tokens":40}}}`)
	img = nil
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	br := codec{}.NewImageBodyReader(bytes.NewReader(body))
	_, data, err := br.Next()
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if _, err := io.Copy(h, data); err != nil {
		t.Fatal(err)
	}
	if _, err := br.Response(); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if !bytes.Equal(h.Sum(nil), want[:]) {
		t.Error("image bytes differ")
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 1<<20 {
		t.Errorf("allocated %d bytes reading a %d-byte body", alloc, len(body))
	}
}
