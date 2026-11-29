package crosstest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// mediaDialect is an image or video dialect of the matrix: its package (for its testdata) and the
// catalog model (or platform offer id) requests are encoded for; an empty model: the catalog has none.
type mediaDialect struct {
	name, pkg, model string
}

var imageDialects = []mediaDialect{
	{"ark.images", "ark/images", "doubao-seedream-4-5-251128"},
	{"bedrock.stability_images", "bedrock/stabilityimages", "stability.sd3-5-large-v1:0"},
	{"dashscope.image2image", "dashscope/image2image", "wan2.5-i2i-preview"},
	{"dashscope.image_generation", "dashscope/imagegeneration", "wan2.6-image"},
	{"dashscope.image_synthesis", "dashscope/imagesynthesis", "wan2.2-t2i-plus"},
	{"fal.queue_images", "fal/images", ""},
	{"kling.images", "kling/images", "kling-4.0"},
	{"kling.images_generations", "kling/v1images", "kling-v3"},
	{"kling.multi_image2image", "kling/v1images", "kling-v2-1"},
	{"kling.omni_image", "kling/v1images", "kling-v3-omni"},
	{"minimax.image", "minimax/image", "image-01"},
	{"openai.images_edits", "openai/images", "gpt-image-1.5-2025-12-16"},
	{"openai.images_generations", "openai/images", "gpt-image-1.5-2025-12-16"},
	{"openrouter.images", "openrouter/images", ""},
	{"xai.images", "xai/images", "grok-imagine-image"},
	{"zhipu.images", "zhipu/images", "cogview-4"},
}

var videoDialects = []mediaDialect{
	{"ark.tasks", "ark/tasks", "doubao-seedance-2-0-260128"},
	{"google.predict_long_running", "google/predictlongrunning", "veo-3.1-generate-001"},
	{"bedrock.luma_ray", "bedrock/lumaray", "luma.ray-v2:0"},
	{"dashscope.image2video", "dashscope/image2video", "wan2.2-kf2v-flash"},
	{"dashscope.video_synthesis", "dashscope/videosynthesis", "wan2.7-t2v"},
	{"fal.queue_videos", "fal/videos", ""},
	{"kling.videos", "kling/videos", "kling-3.0-omni"},
	{"minimax.video", "minimax/video", "MiniMax-Hailuo-2.3"},
	{"minimax.video_template", "minimax/videotemplate", ""},
	{"minimax.video_v2", "minimax/videov2", "MiniMax-H3"},
	{"newapi.videos", "newapi/videos", ""},
	{"openai.videos", "openai/videos", ""},
	{"openrouter.videos", "openrouter/videos", ""},
	{"xai.videos", "xai/videos", "grok-imagine-video"},
	{"zhipu.videos", "zhipu/videos", "cogvideox-3"},
}

// samples lists a package's testdata files whose names hold one of the words.
func samples(t *testing.T, pkg string, words ...string) []string {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(root, pkg, "testdata"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil // a package whose tests carry their samples inline
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		for _, w := range words {
			if strings.Contains(f.Name(), w) && strings.HasSuffix(f.Name(), ".json") {
				out = append(out, filepath.Join(root, pkg, "testdata", f.Name()))
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// Every image and video codec of the module is in the matrix.
func TestMediaMatrixCoversEveryDialect(t *testing.T) {
	in := map[string]bool{}
	for _, d := range append(append([]mediaDialect(nil), imageDialects...), videoDialects...) {
		in[d.name] = true
	}
	for _, n := range dialect.Names() {
		_, img := wire.CodecOf[wire.ImageCodec](n)
		_, vid := wire.CodecOf[wire.VideoCodec](n)
		if (img == nil || vid == nil) && !in[n] {
			t.Errorf("%s is a media dialect the matrix does not cover", n)
		}
	}
}

// mediaMatrix runs one kind of media endpoint through the matrix: every request sample decoded and
// encoded into every other dialect of the kind for its model, then decoded back; every response sample
// (and every job poll) decoded, encoded as every other dialect's and decoded back. probe is a request
// any dialect of the kind encodes, whose path is the one the dialect's samples are decoded with.
func mediaMatrix[Req, Resp any](t *testing.T, kind string, ds []mediaDialect, probe func(model string) *Req, setModel func(*Req, string),
	reqLosses func(a, b *Req, ws []wire.Issue) []wire.Difference, fixture *Req) {
	t.Helper()
	type codec struct {
		mediaDialect
		c wire.Endpoint[Req, Resp]
	}
	var cs []codec
	for _, d := range ds {
		c, err := wire.CodecOf[wire.Endpoint[Req, Resp]](d.name)
		if err != nil {
			t.Fatal(err)
		}
		cs = append(cs, codec{d, c})
	}
	var reqs, resps report
	requestPair := func(pair string, src *Req, to codec) {
		req := wire.WithoutFetchedTypes(src)
		if to.model != "" {
			setModel(req, to.model)
		} else if id := wireIDs[to.name]; id != "" {
			setModel(req, id)
		}
		w, issues, err := encodeFixed(to.c, req, wire.EncodeOptions{Model: model(t, to.model, to.name)})
		if err != nil {
			reqs.refused++
			if testing.Verbose() {
				t.Logf("%s: refused: %v", pair, err)
			}
			return
		}
		back, err := to.c.DecodeRequest(w.Inbound())
		if err != nil {
			t.Errorf("%s: its own encoding does not decode: %v\n%s", pair, err, w.Body.Flat())
			return
		}
		debug(t, pair, issues, w.Body.Flat())
		reqs.add(pair, reqLosses(req, back, issues))
	}
	for _, to := range cs {
		requestPair("fixture -> "+to.name, fixture, to)
	}
	for _, from := range cs {
		path := ""
		if w, err := from.c.EncodeRequest(probe("m"), wire.EncodeOptions{}); err == nil {
			path = w.Path
		}
		for _, f := range samples(t, from.pkg, "request") {
			src, err := from.c.DecodeRequest(&wire.Inbound{Method: "POST", Path: path, Body: read(t, f)})
			if err != nil {
				continue // a sample of another endpoint of the package (edits beside generations)
			}
			for _, to := range cs {
				if to.name != from.name {
					requestPair(fmt.Sprintf("%s (%s) -> %s", from.name, f, to.name), src, to)
				}
			}
		}
		for _, f := range samples(t, from.pkg, "response", "poll", "result") {
			src, err := from.c.DecodeResponse(wire.JSONResponse(read(t, f)))
			if err != nil {
				continue // a sample of another endpoint of the package, or an error body
			}
			for _, to := range cs {
				if to.name == from.name {
					continue
				}
				pair := fmt.Sprintf("%s (%s) -> %s", from.name, f, to.name)
				d := &wire.Diagnosis{}
				w, err := to.c.EncodeResponse(src, wire.ResponseOptions{Model: model(t, to.model, to.name), Diag: d})
				if err != nil {
					resps.refused++
					if testing.Verbose() {
						t.Logf("%s: refused: %v", pair, err)
					}
					continue
				}
				back, err := to.c.DecodeResponse(w)
				if err != nil {
					t.Errorf("%s: its own encoding does not decode: %v\n%s", pair, err, w.Body)
					continue
				}
				debug(t, pair, d.Issues, w.Body)
				resps.add(pair, MediaLosses(src, back, d.Issues))
			}
		}
	}
	reqs.check(t, kind+" requests")
	resps.check(t, kind+" responses")
}

func TestImages(t *testing.T) {
	mediaMatrix[neutral.ImageRequest, neutral.ImageResponse](t, "image", imageDialects,
		func(m string) *neutral.ImageRequest { return &neutral.ImageRequest{Model: m, Prompt: "a cat"} },
		func(r *neutral.ImageRequest, m string) { r.Model = m }, ImageRequestLosses, richImageRequest())
}

func TestVideos(t *testing.T) {
	mediaMatrix[neutral.VideoRequest, neutral.VideoJob](t, "video", videoDialects,
		func(m string) *neutral.VideoRequest { return &neutral.VideoRequest{Model: m, Prompt: "a cat"} },
		func(r *neutral.VideoRequest, m string) { r.Model = m }, VideoRequestLosses, richVideoRequest())
}
