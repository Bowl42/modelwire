package videos

import (
	"context"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The members of OpenRouter's own a request carries (provider routing, session_id, trace) go back as
// they came, nested objects and nulls alike, through the request's Extra.
func TestOwnMembersKept(t *testing.T) {
	body := `{"model":"m","prompt":"p","provider":{"order":["a","b"],"only":null,"ignore":[],"data_collection":"deny","zdr":false,
		"options":{"slug":{"x":{"y":[1,null,{"z":null}]},"w":null}}},"session_id":"s-1","trace":{"trace_id":"t","extra":{"k":null}},"duration":-1}`
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	if !r.AutoSeconds || r.Seconds != nil {
		t.Errorf("duration -1: %+v", r)
	}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "own members", []byte(body), w.Body.Flat())
}

// A length left to the model is duration -1; an aspect ratio the schema does not list (Ark's
// "adaptive") is removed by the issue's action; frame images with references are an Undecided issue,
// with no action, when checking.
func TestVideoSettings(t *testing.T) {
	w, d := dialecttest.Encode(t, codec{}, &neutral.VideoRequest{Model: "m", Prompt: "p", AutoSeconds: true}, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "auto", []byte(`{"model":"m","prompt":"p","duration":-1}`), w.Body.Flat())

	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.VideoRequest{Model: "m", AspectRatio: "adaptive"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "aspect_ratio", "aspect_ratio_unrepresentable") || d.Issues[0].Actions[0].Edits[0].Op != wire.OpRemove {
		t.Errorf("adaptive: %+v", d.Issues)
	}
	if _, _, err := Videos.NewRequest(context.Background(), &neutral.VideoRequest{Model: "m", Prompt: "p", AspectRatio: "adaptive"},
		dialect.WithBaseURL("https://openrouter.example/api/v1")); err == nil {
		t.Error("adaptive rendered")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.VideoRequest{Model: "m", AspectRatio: "21:9"}, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Errorf("21:9: %+v", d.Issues)
	}

	both := &neutral.VideoRequest{Model: "m", Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/f.png"}},
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/r.png"}}}}
	d = &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(both, wire.EncodeOptions{}, d)
	found := false
	for _, is := range d.Issues {
		if is.Code == "frames_with_references" {
			found = is.Kind == wire.Undecided && is.Scope == wire.ScopeModel && len(is.Actions) == 0
		}
	}
	if !found {
		t.Errorf("frames with references: %+v", d.Issues)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(both, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Errorf("rendering refused frames with references: %+v", d.Issues)
	}
}
