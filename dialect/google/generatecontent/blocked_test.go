package generatecontent

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A blocked prompt's stream (promptFeedback.blockReason, no candidates) decodes as its body does: the
// stop a content filter, promptFeedback kept in Extra, totalTokenCount kept; written again as a stream it
// has no candidate, and reads the same.
func TestBlockedStream(t *testing.T) {
	c := codec_(t)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream_blocked.sse"))
	if r.StopReason != neutral.StopContentFilter || r.Extra.Of(Name)["promptFeedback"] == nil {
		t.Fatalf("%+v", r)
	}
	body := `{"promptFeedback":{"blockReason":"SAFETY","safetyRatings":[{"category":"HARM_CATEGORY_DANGEROUS_CONTENT","probability":"HIGH","blocked":true}]},` +
		`"usageMetadata":{"promptTokenCount":9,"totalTokenCount":9,"promptTokensDetails":[{"modality":"TEXT","tokenCount":9}]},` +
		`"modelVersion":"gemini-3.6-flash","responseId":"bL0ckEdPr0mPt"}`
	b, err := c.DecodeResponse(wire.JSONResponse([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "promptFeedback", b.Extra.Of(Name)["promptFeedback"], r.Extra.Of(Name)["promptFeedback"])
	out, err := c.EncodeResponse(b, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "blocked body", []byte(body), out.Body)
}
