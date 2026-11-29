package videov2

import (
	"fmt"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A meter or a token count of a task's usage written as none is left out (no Units key, not Reported,
// never 0), named in Unread and written again as it came, the others read, by the poll decoder and
// DecodeUsage alike. Members the codec does not read as counts never make one. A usage that is not an
// object cannot be read.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, raw string
		units     map[string]neutral.Decimal
		reported  neutral.UsageFields
		unread    []string
	}{
		{"unknown members", `{"total_seconds":"x","output_seconds":5,"input_audio_seconds":{"a":1},"foo":"bar","total_tokens":"n","prompt_tokens":1,"completion_tokens":2}`,
			map[string]neutral.Decimal{"video_out_seconds": "5"}, neutral.UsageInputTokens | neutral.UsageOutputTokens, nil},
		{"meter a string", `{"output_seconds":"5","input_image_count":1,"total_tokens":3,"prompt_tokens":1,"completion_tokens":2}`,
			map[string]neutral.Decimal{"images_in": "1"}, neutral.UsageInputTokens | neutral.UsageOutputTokens, []string{"output_seconds"}},
		{"meter a fraction", `{"output_seconds":5.5,"input_image_count":1,"prompt_tokens":1,"completion_tokens":2}`,
			map[string]neutral.Decimal{"images_in": "1"}, neutral.UsageInputTokens | neutral.UsageOutputTokens, []string{"output_seconds"}},
		{"meter negative", `{"output_seconds":5,"input_seconds":-1,"prompt_tokens":1,"completion_tokens":2}`,
			map[string]neutral.Decimal{"video_out_seconds": "5"}, neutral.UsageInputTokens | neutral.UsageOutputTokens, []string{"input_seconds"}},
		{"tokens a fraction", `{"output_seconds":5,"total_tokens":3,"prompt_tokens":1.5,"completion_tokens":2}`,
			map[string]neutral.Decimal{"video_out_seconds": "5"}, neutral.UsageOutputTokens, []string{"prompt_tokens"}},
	} {
		body := fmt.Appendf(nil, `{"task":{"id":"1","status":"succeeded","usage":%s}}`, c.raw)
		j, err := (codec{}).DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		rep, err := VideoV2.DecodeUsage([]byte(c.raw))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		for _, u := range []*neutral.Usage{j.Usage, &rep.Usage} {
			var names []string
			for _, x := range u.Unread {
				names = append(names, x.Name)
			}
			if len(u.Units) != len(c.units) || u.Reported != c.reported || !slices.Equal(names, c.unread) {
				t.Errorf("%s: %+v", c.name, u)
			}
			for k, v := range c.units {
				if u.Units[k] != v {
					t.Errorf("%s: %s %q", c.name, k, u.Units[k])
				}
			}
		}
		jsontest.Same(t, c.name, []byte(c.raw), writeUsage(j.Usage))
	}
	for _, raw := range []string{`"x"`, `[1]`} {
		body := fmt.Appendf(nil, `{"task":{"id":"1","status":"succeeded","usage":%s}}`, raw)
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body)); err == nil {
			t.Errorf("%s: decoded", raw)
		}
		if _, err := VideoV2.DecodeUsage([]byte(raw)); err == nil {
			t.Errorf("%s: DecodeUsage read it", raw)
		}
	}
}

// BenchmarkUsage reads a usage object on its own.
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"total_seconds":5,"input_seconds":0,"output_seconds":5,"input_image_count":1,"input_audio_seconds":6,"total_tokens":273890,"prompt_tokens":13500,"completion_tokens":260390}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := VideoV2.DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// A usage of another dialect is written with only the counts it states: a unit unread or negative is left
// out (never 0, never negative), and no total is made with a count unread.
func TestWriteUsageForeign(t *testing.T) {
	u := &neutral.Usage{InputTokens: 3, OutputTokens: 4, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens,
		Units: map[string]neutral.Decimal{"video_out_seconds": "6", "images_in": "-1"}}
	u.AddUnread("input_seconds", []byte(`"x"`), neutral.CountIn(neutral.UsageUnits, "video_in_seconds"))
	jsontest.Same(t, "foreign", []byte(`{"output_seconds":6,"prompt_tokens":3,"completion_tokens":4}`), writeUsage(u))
}
