package videosynthesis

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsfittest"
	"github.com/Bowl42/modelwire/neutral"
)

// A request is checked against the catalog model: wan2.6-t2v reads no image, so an image input is removed;
// it makes 720P and 1080P video from text, so the request without the image has a resolution to remove
// (the first check reads the modes of the request as given, which has an image; the check of the request
// fixed, the text's); a fitting one has no issue.
func TestFitCatalog(t *testing.T) {
	opt := dsfittest.Options(t, "wan2.6-t2v", Name)
	five := 5.0
	ok := &neutral.VideoRequest{Model: "wan2.6-t2v", Prompt: "a cat", Resolution: "720P", Seconds: &five}
	_, d := dialecttest.Encode(t, codec{}, ok, opt)
	dsfittest.Check(t, "fitting", d)
	bad := &neutral.VideoRequest{Model: "wan2.6-t2v", Prompt: "a cat", Resolution: "480P", Seconds: &five,
		Inputs: []neutral.MediaInput{{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}}}
	fixed, d := dialecttest.Fix(t, codec{}, bad, opt)
	dsfittest.Check(t, "480P from an image", d, "inputs[0]", "resolution")
	_, d = dialecttest.Encode(t, codec{}, fixed, opt)
	dsfittest.Check(t, "fixed", d)
}

// The input form is the one the catalog model's request_fields names, for a request from another dialect
// (no marker): wan2.7-i2v takes input.media, wan2.6-i2v the older input.img_url, wanx2.1-vace-plus
// input.first_frame_url.
func TestShapeFromCatalog(t *testing.T) {
	first := neutral.MediaInput{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}
	cases := []struct {
		model, want string
	}{
		{"wan2.7-i2v", `"media":[{"type":"first_frame"`},
		{"wan2.6-i2v", `"img_url":"https://example.com/a.png"`},
		{"wanx2.1-vace-plus", `"first_frame_url":"https://example.com/a.png"`},
	}
	for _, c := range cases {
		r := &neutral.VideoRequest{Model: c.model, Prompt: "p", Inputs: []neutral.MediaInput{first}}
		w, _ := dialecttest.Encode(t, codec{}, r, dsfittest.Options(t, c.model, Name))
		if !strings.Contains(string(w.Body.Flat()), c.want) {
			t.Errorf("%s: %s", c.model, w.Body.Flat())
		}
	}
}
