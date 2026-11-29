package videos

import (
	"math/big"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

func view(t *testing.T, id string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatal(id)
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Kling 2.6 makes 5 or 10 s at 720p or 1080p; 4k and 7 s are the model's issues.
func TestFit(t *testing.T) {
	s := 7.0
	r := &neutral.VideoRequest{Model: "kling-2.6", Prompt: "p", Seconds: &s, Resolution: "4k"}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: view(t, "kling-2.6")})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "seconds", "") || !dialecttest.Has(d, "resolution", "") {
		t.Fatalf("%v", d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"prompt":"p"}`), w.Body.Flat())
	if w.Path != "text-to-video/kling-2.6" {
		t.Error(w.Path)
	}
	// Kling 4.0 Flash pins a first frame only
	r = &neutral.VideoRequest{Model: "kling-4.0-flash", Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
		{Role: neutral.RoleLastFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/b.png"}}}}
	_, d = dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: view(t, "kling-4.0-flash")})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "inputs[1]", "") {
		t.Fatalf("%v", d.Issues)
	}
}

// What Kling has no place for: a fraction of a second (rounded down), a keyframe's time, an input of no
// member; removing an input that picked the path keeps the path.
func TestIssues(t *testing.T) {
	s, at := 5.5, 2.0
	r := &neutral.VideoRequest{Model: "m", Prompt: "p", Seconds: &s, Inputs: []neutral.MediaInput{
		{Role: neutral.RoleKeyframe, Kind: "image", At: &at, Media: neutral.Media{URL: "https://example.com/k.png"}},
		{Role: neutral.RoleMask, Kind: "video", Media: neutral.Media{URL: "https://example.com/m.mp4"}},
	}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	for _, x := range []struct{ path, code string }{{"seconds", "value_unrepresentable"}, {"inputs[0].at", "input_field_unrepresentable"},
		{"inputs[1]", "input_unrepresentable"}} {
		if !dialecttest.Has(d, x.path, x.code) {
			t.Errorf("no %s at %s: %v", x.code, x.path, d.Issues)
		}
	}
	if w.Path != "omni-video/m" {
		t.Error(w.Path)
	}
	jsontest.Same(t, "fixed", []byte(`{"contents":[{"type":"prompt","text":"p"},{"type":"middle_frame","url":"https://example.com/k.png"}],
		"settings":{"duration":5}}`), w.Body.Flat())
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.VideoRequest{Model: "m", Operation: neutral.VideoEdit}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "source_video_required") {
		t.Error(d.Issues)
	}
}

// The catalog prices a Kling 4.0 second by resolution and input video, per site.
func TestPrices(t *testing.T) {
	m := view(t, "kling-4.0")
	for _, tc := range []struct {
		site, res, currency, price string
		video                      bool
	}{
		{"intl", "1080p", "USD", "47/200", false},
		{"intl", "720p", "USD", "47/500", true},
		{"cn", "1080p", "CNY", "3/2", false},
	} {
		in := []string{"text"}
		if tc.video {
			in = append(in, "video")
		}
		q, err := m.Price("video_out_seconds", catalog.Attrs{Strings: map[string]string{"site": tc.site, "parameters.resolution": tc.res},
			Sets: map[string][]string{"input_modalities": in}, Numbers: map[string]*big.Rat{"input_video_seconds": big.NewRat(12, 1), "output_video_seconds": big.NewRat(10, 1)}})
		if err != nil || len(q) != 1 || q[0].Currency != tc.currency || len(q[0].Tiers) != 1 || q[0].Tiers[0].Price.RatString() != tc.price {
			t.Errorf("%+v: %+v %v", tc, q, err)
		}
	}
}
