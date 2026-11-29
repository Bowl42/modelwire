package metallama

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what the counts of a body and of a stream's chunks state: a count present as 0
// is reported, one left out is not; a stream's usage is the union of what its chunks state, and Bedrock's
// invocation metrics state both counts.
func TestUsageReported(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name string
		body string
		want neutral.UsageFields
	}{
		{"zeros", `{"generation":"","prompt_token_count":0,"generation_token_count":0,"stop_reason":"stop"}`, in | out},
		{"input only", `{"generation":"hi","prompt_token_count":5,"stop_reason":"stop"}`, in},
	} {
		r, err := codec{}.DecodeResponse(&wire.Response{Body: []byte(c.body)})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if r.Usage.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, r.Usage.Reported, c.want)
		}
	}
	var usage *neutral.Usage
	for _, data := range []string{
		`{"generation":"a","prompt_token_count":5,"generation_token_count":null,"stop_reason":null}`,
		`{"generation":"b","prompt_token_count":null,"generation_token_count":0,"stop_reason":"stop"}`,
	} {
		var info wire.Scan
		if err := (codec{}).ScanEvent(wire.RawEvent{Name: "chunk", Data: []byte(data)}, usage, &info); err != nil {
			t.Fatal(err)
		}
		if info.Usage != nil {
			usage = info.Usage
		}
	}
	if usage == nil || usage.Reported != in|out || usage.InputTokens != 5 {
		t.Errorf("stream usage %+v, want the union of the chunks' counts", usage)
	}
	var info wire.Scan
	metrics := `{"generation":"","stop_reason":"stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":0,"outputTokenCount":0}}`
	if err := (codec{}).ScanEvent(wire.RawEvent{Name: "chunk", Data: []byte(metrics)}, nil, &info); err != nil {
		t.Fatal(err)
	}
	if info.Usage == nil || info.Usage.Reported != in|out {
		t.Errorf("metrics usage %+v, want both counts reported", info.Usage)
	}
}
