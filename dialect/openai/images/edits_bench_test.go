package images

import (
	"bytes"
	mimemultipart "mime/multipart"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

// BenchmarkEditDecode decodes a multipart edit of four 4 MB images.
func BenchmarkEditDecode(b *testing.B) {
	var buf bytes.Buffer
	w := mimemultipart.NewWriter(&buf)
	w.WriteField("model", "gpt-image-1.5")
	w.WriteField("prompt", "Create a lovely gift basket with these four items in it")
	img := bytes.Repeat([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, 512<<10)
	for range 4 {
		p, _ := w.CreateFormFile("image[]", "item.png")
		p.Write(img)
	}
	w.Close()
	req := &wire.Inbound{Method: "POST", Path: EditsPath, Headers: http.Header{"Content-Type": {w.FormDataContentType()}}, Body: buf.Bytes()}
	c := codec{Edit: true}
	b.SetBytes(int64(buf.Len()))
	b.ReportAllocs()
	for b.Loop() {
		r, err := c.DecodeRequest(req)
		if err != nil || len(r.Inputs) != 4 {
			b.Fatal(err)
		}
	}
}
