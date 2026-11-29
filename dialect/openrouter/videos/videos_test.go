package videos

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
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

// Samples are the OpenAPI document's examples.
func TestRequest(t *testing.T) {
	body := read(t, "request.json")
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 {
		t.Fatal(err, d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	r = &neutral.VideoRequest{Model: "m", Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/image.png"}},
		{Role: neutral.RoleReference, Kind: "audio", Media: neutral.Media{URL: "https://example.com/audio.mp3"}}}}
	w, _ = codec{}.EncodeRequest(r, wire.EncodeOptions{})
	want := `{"model":"m","prompt":"p","frame_images":[{"type":"image_url","image_url":{"url":"https://example.com/image.png"},"frame_type":"first_frame"}],
		"input_references":[{"type":"audio_url","audio_url":{"url":"https://example.com/audio.mp3"}}]}`
	jsontest.Same(t, "inputs", []byte(want), w.Body.Flat())
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || len(back.Inputs) != 2 || back.Inputs[1].Kind != "audio" || back.Inputs[0].Role != neutral.RoleFirstFrame {
		t.Errorf("%+v %v", back, err)
	}
	edit := &neutral.VideoRequest{Operation: neutral.VideoEdit}
	if _, err := (codec{}).EncodeRequest(edit, wire.EncodeOptions{}); err == nil {
		t.Error("an edit encoded")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(edit, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_unrepresentable") {
		t.Error(d.Issues)
	}
	// a fraction of a second is rounded down
	s := 5.5
	w, d = dialecttest.Encode(t, codec{}, &neutral.VideoRequest{Model: "m", Prompt: "p", Seconds: &s}, wire.EncodeOptions{})
	if !dialecttest.Has(d, "seconds", "value_unrepresentable") || d.Issues[0].Actions[0].Edits[0].Op != wire.OpSet {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "seconds", []byte(`{"model":"m","prompt":"p","duration":5}`), w.Body.Flat())
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"start_response.json", "poll_response.json"} {
		body := read(t, file)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if j.Status != neutral.JobCompleted || j.Videos[0].Media.URL != "https://storage.example.com/video.mp4" || j.Usage.Cost.Amount != "0.5" {
		t.Errorf("%+v", j)
	}
}

func TestPaths(t *testing.T) {
	c := codec{}
	if id, ok := c.DecodePoll(c.EncodePoll("job-abc123").Inbound()); !ok || id != "job-abc123" {
		t.Error(id, ok)
	}
	w := c.EncodeContent("job-abc123", 1)
	if w.Path != "videos/job-abc123/content?index=1" {
		t.Error(w.Path)
	}
	if id, i, ok := c.DecodeContent(w.Inbound()); !ok || id != "job-abc123" || i != 1 {
		t.Error(id, i, ok)
	}
	if _, ok := c.DecodePoll(w.Inbound()); ok {
		t.Error("a content request taken for a poll")
	}
}
