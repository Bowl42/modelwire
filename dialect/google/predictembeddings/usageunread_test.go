package predictembeddings

import (
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread reads the text predictions' token counts one by one, as the decoder and ScanBody
// (bodyUsage) do alike: a token_count that is no count (an integral fraction too: the reference types
// it integer) is named in Unread standing for InputTokens, the sum, which is then not stated; the
// answer is written again as it came; an answer whose only count is
// unread has a usage holding only it. A member of statistics not read as a count is kept.
func TestUsageUnread(t *testing.T) {
	for _, x := range []struct {
		name     string
		body     string
		input    int
		reported neutral.UsageFields
		unread   []string
	}{
		{"unknown members", `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":3,"truncated":false,"future":"x"}}}]}`,
			3, neutral.UsageInputTokens, nil},
		{"string", `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":3,"truncated":true}}},` +
			`{"embeddings":{"values":[0.25],"statistics":{"token_count":"6","truncated":false}}}]}`, 0, 0, []string{"predictions.1.embeddings.statistics.token_count"}},
		{"integral fraction", `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":5.0,"truncated":true}}}]}`,
			0, 0, []string{"predictions.0.embeddings.statistics.token_count"}},
		{"fraction", `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":2.5,"truncated":true}}}]}`,
			0, 0, []string{"predictions.0.embeddings.statistics.token_count"}},
		{"negative", `{"predictions":[{"embeddings":{"values":[0.5],"statistics":{"token_count":-1}}},` +
			`{"embeddings":{"values":[0.25],"statistics":{"token_count":4}}}]}`, 0, 0, []string{"predictions.0.embeddings.statistics.token_count"}},
	} {
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Errorf("%s: %s: no usage", x.name, path)
				return
			}
			var names []string
			for _, c := range u.Unread {
				names = append(names, c.Name)
			}
			for _, c := range u.Unread {
				if c.Count != neutral.CountOf(neutral.UsageInputTokens) {
					t.Errorf("%s: %s: %s stands for %+v", x.name, path, c.Name, c.Count)
				}
			}
			if u.InputTokens != x.input || u.Reported != x.reported || !slices.Equal(names, x.unread) {
				t.Errorf("%s: %s: input %d reported %v unread %v", x.name, path, u.InputTokens, u.Reported, names)
			}
		}
		r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(x.body)))
		if err != nil {
			t.Fatalf("%s: decode: %v", x.name, err)
		}
		check("DecodeResponse", r.Usage)
		bs, err := codec{}.ScanBody([]byte(x.body))
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody: %v %v", x.name, err, bs.UsageErr)
		}
		check("ScanBody", bs.Usage)
		out, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatalf("%s: encode: %v", x.name, err)
		}
		jsontest.Same(t, x.name, []byte(x.body), out.Body)
	}
}
