package tts

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// The page's usage objects, in both stream framings (the dialect has no testdata the crosstest sweep
// reads), read on their own as the stream decoder read them.
func TestDecodeUsageMatchesStream(t *testing.T) {
	req := &neutral.SpeechRequest{Model: "seed-tts-1.0", Text: "其他人", Stream: neutral.FramingJSONObjects}
	for _, body := range []string{chunked, docSSE} {
		var r *neutral.SpeechRequest
		if body == chunked {
			r = req
		}
		es, err := events(t, "", body, r)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, e := range es {
			if e.Usage == nil {
				continue
			}
			seen++
			rep, err := TTS.DecodeUsage(e.Usage.Raw)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(rep.Usage.Raw, e.Usage.Raw) || !reflect.DeepEqual(rep.Usage, *e.Usage) {
				t.Errorf("read in the stream %+v, on its own %+v", *e.Usage, rep.Usage)
			}
		}
		if seen == 0 {
			t.Errorf("no usage in %q", body)
		}
	}
}
