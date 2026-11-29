package multimodalgeneration

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsfittest"
	"github.com/Bowl42/modelwire/neutral"
)

func media(t neutral.PartType, mime string) neutral.Part {
	return neutral.Part{Type: t, Media: &neutral.Media{MIMEType: mime, URL: "https://example.com/x"}}
}

// Requests are checked against the catalog model: a part of a modality qwen3.6-plus does not read has an
// issue whose action removes it; a request that fits has none.
func TestFitCatalog(t *testing.T) {
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	opt := dsfittest.Options(t, "qwen3.6-plus", Name)
	hi := neutral.Part{Type: neutral.PartText, Text: "hi"}
	ok := &neutral.Request{Model: "qwen3.6-plus", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{hi, media(neutral.PartImage, "image/png")}}}}
	_, d := dialecttest.Encode(t, c, ok, opt)
	dsfittest.Check(t, "fitting", d)
	bad := &neutral.Request{Model: "qwen3.6-plus", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{hi, media(neutral.PartAudio, "audio/wav")}}}}
	_, d = dialecttest.Encode(t, c, bad, opt)
	dsfittest.Check(t, "audio part", d, "messages")
}
