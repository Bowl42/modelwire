package transcriptions_test

import (
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/patch"
)

// The audio length a whole answer states (its top-level duration) is the scan's Seconds, as written and
// apart from the usage: given where the usage states no seconds (a token usage, none at all) as where it
// does, never computed; one that is no length is none, and named in the usage's Unread.
func TestScanResponseSeconds(t *testing.T) {
	for _, c := range []struct {
		name, body, seconds string
		units               bool // the usage states seconds
		unread              bool
	}{
		{"a token usage", `{"text":"Hi","duration":8.470000267028809,"usage":{"type":"tokens","input_tokens":14,"output_tokens":45,"total_tokens":59}}`, "8.470000267028809", false, false},
		{"no usage", `{"task":"transcribe","language":"english","duration":3.5,"text":"Hi"}`, "3.5", false, false},
		{"a duration usage", `{"text":"Hi","duration":9,"usage":{"type":"duration","seconds":10}}`, "9", true, false},
		{"no duration", `{"text":"Hi","usage":{"type":"duration","seconds":10}}`, "", true, false},
		{"a null duration", `{"text":"Hi","duration":null}`, "", false, false},
		{"a duration that is no length", `{"text":"Hi","duration":"8s"}`, "", false, true},
		{"a duration written twice: the last, as the decoder reads it", `{"text":"Hi","duration":"x","duration":5}`, "5", false, false},
		{"a duration written twice, the last no length", `{"text":"Hi","duration":5,"duration":"x"}`, "", false, true},
		{"a duration inside a segment only", `{"text":"Hi","segments":[{"id":0,"start":0,"end":1.5,"text":"Hi","duration":1.5}]}`, "", false, false},
	} {
		r, err := transcriptions.Transcriptions.ScanResponse([]byte(c.body), dialect.WithPatch(patch.New(patch.Delete(patch.Response, "duration"))))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		u := r.Usage()
		if string(r.Seconds()) != c.seconds || hasUnits(u.Units) != c.units || (len(u.Unread) > 0) != c.unread {
			t.Errorf("%s: seconds %q, units %v, unread %v", c.name, r.Seconds(), u.Units, u.Unread)
		}
	}
}

func hasUnits[V any](m map[string]V) bool {
	_, ok := m[transcriptions.UnitAudioIn]
	return ok
}
