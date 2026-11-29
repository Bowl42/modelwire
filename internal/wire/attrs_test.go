package wire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// A price that depends on a parameter follows the value the request sends, and the documented default
// where it sends none: grok-imagine-video bills video seconds by resolution (480p by default).
func TestPriceFollowsSentParameters(t *testing.T) {
	m := model(t, "grok-imagine-video", "xai.videos")
	price := func(r *neutral.VideoRequest) string {
		t.Helper()
		qs, err := m.Price("video_out_seconds", VideoAttrs(r, EncodeOptions{Model: m}))
		if err != nil || len(qs) != 1 {
			t.Fatalf("quotes %v %v", qs, err)
		}
		b, _ := json.Marshal(qs[0])
		return string(b)
	}
	def, sent := price(&neutral.VideoRequest{Prompt: "x"}), price(&neutral.VideoRequest{Prompt: "x", Resolution: "720p"})
	if !strings.Contains(def, `"1/20"`) || !strings.Contains(sent, `"7/100"`) {
		t.Fatalf("480p by default %s, 720p sent %s", def, sent)
	}
	// the same value sent in the dialect's own field
	extra := price(&neutral.VideoRequest{Prompt: "x", Extra: neutral.Extra{"xai.videos": {"resolution": json.RawMessage(`"720p"`)}}})
	if extra != sent {
		t.Errorf("Extra %s, field %s", extra, sent)
	}
	// the default, sent explicitly, is the default's price
	if got := price(&neutral.VideoRequest{Prompt: "x", Resolution: "480p"}); got != def {
		t.Errorf("480p %s, default %s", got, def)
	}
}

// A parameter of listed words written as an object tagged with its word reads as that word.
func TestTaggedParameterValue(t *testing.T) {
	m := &catalog.Model{ID: "m", Dialect: "x.dialect", Parameters: []catalog.Parameter{{Name: "config.mode", Values: []string{"verbatim", "smart"}}}}
	for _, raw := range []string{`{"mode":"smart"}`, `{"mode":{"type":"smart","source_text":"x"}}`} {
		x := neutral.Extra{"x.dialect": {"config": json.RawMessage(raw)}}
		a := sentParameters(catalog.Attrs{}, m, "x.dialect", nil, x)
		if a.Strings["parameters.config.mode"] != "smart" {
			t.Errorf("%s: %q", raw, a.Strings["parameters.config.mode"])
		}
	}
}
