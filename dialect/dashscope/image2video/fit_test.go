package image2video

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsfittest"
	"github.com/Bowl42/modelwire/neutral"
)

func in(role neutral.MediaRole, kind string) neutral.MediaInput {
	return neutral.MediaInput{Role: role, Kind: kind, Media: neutral.Media{URL: "https://example.com/x." + kind}}
}

// A request is checked against the catalog model: videoretalk reads video and audio, so an image input has an
// issue whose action removes it; a fitting request has none.
func TestFitCatalog(t *testing.T) {
	opt := dsfittest.Options(t, "videoretalk", Name)
	ok := &neutral.VideoRequest{Model: "videoretalk", Operation: neutral.VideoEdit,
		Inputs: []neutral.MediaInput{in(neutral.RoleSource, "video"), in(neutral.RoleSource, "audio")}}
	_, d := dialecttest.Encode(t, codec{}, ok, opt)
	dsfittest.Check(t, "fitting", d)
	bad := &neutral.VideoRequest{Model: "videoretalk", Operation: neutral.VideoEdit,
		Inputs: []neutral.MediaInput{in(neutral.RoleSource, "video"), in(neutral.RoleSource, "audio"), in(neutral.RoleReference, "image")}}
	_, d = dialecttest.Encode(t, codec{}, bad, opt)
	dsfittest.Check(t, "image input", d, "inputs[2]")
}

// The frames, the prompt and the parameters go where the catalog model's request_fields says:
// wan2.2-kf2v-flash takes input.first_frame_url, last_frame_url and prompt and parameters.resolution,
// duration and seed; wan2.2-s2v takes the image in input.image_url and no prompt, so a last frame and the
// prompt are removed.
func TestShapeFromCatalog(t *testing.T) {
	frames := []neutral.MediaInput{in(neutral.RoleFirstFrame, "image"), in(neutral.RoleLastFrame, "image")}
	five, seed := 5.0, int64(7)
	w, d := dialecttest.Encode(t, codec{}, &neutral.VideoRequest{Model: "wan2.2-kf2v-flash", Prompt: "p", Inputs: frames,
		Resolution: "480P", Seconds: &five, Seed: &seed}, dsfittest.Options(t, "wan2.2-kf2v-flash", Name))
	dsfittest.Check(t, "keyframes", d)
	for _, want := range []string{`"first_frame_url":"https://example.com/x.image"`, `"last_frame_url":`, `"prompt":"p"`,
		`"resolution":"480P"`, `"duration":5`, `"seed":7`} {
		if !strings.Contains(string(w.Body.Flat()), want) {
			t.Errorf("keyframes: %s", w.Body.Flat())
		}
	}
	w, d = dialecttest.Encode(t, codec{}, &neutral.VideoRequest{Model: "wan2.2-s2v", Prompt: "p",
		Inputs: append(frames, in(neutral.RoleSource, "audio"))}, dsfittest.Options(t, "wan2.2-s2v", Name))
	if len(d.Issues) != 2 || !strings.Contains(string(w.Body.Flat()), `"image_url":"https://example.com/x.image"`) ||
		strings.Contains(string(w.Body.Flat()), "prompt") {
		t.Errorf("s2v: %v %s", d.Issues, w.Body.Flat())
	}
}
