package dialect_test

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func TestCheckImageSizeRule(t *testing.T) {
	m := &catalog.Model{ID: "m", Image: &catalog.Image{OutputSizeRule: &catalog.SizeRule{MultipleOfPx: ptr(16), AspectMin: "1:3",
		AspectMax: "3:1", MaxEdgePx: ptr(3840), MinPixels: ptr(655360), MaxPixels: ptr(8294400)}}}
	for size, ok := range map[string]bool{"1536x864": true, "3840x2160": true, "1000x1000": false, "3840x1024": false,
		"512x512": false, "4096x2048": false, "auto": false} {
		d := &wire.Diagnosis{Check: true}
		wire.CheckImage("", &neutral.ImageRequest{Size: size}, wire.EncodeOptions{Model: m}, d)
		if (len(d.Issues) == 0) != ok {
			t.Errorf("%s: %v", size, d.Issues)
		}
	}
}

func ptr(n int) *int { return &n }
