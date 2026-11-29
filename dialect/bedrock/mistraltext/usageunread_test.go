package mistraltext

import (
	"bytes"
	"io"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

type tally struct {
	In, Out  int
	Reported neutral.UsageFields
	Unread   []string
}

func tallyOf(u *neutral.Usage) tally {
	if u == nil {
		return tally{}
	}
	c := tally{In: u.InputTokens, Out: u.OutputTokens, Reported: u.Reported}
	for _, x := range u.Unread {
		c.Unread = append(c.Unread, x.Name)
	}
	return c
}

// TestUsageUnread pins how the invocation metrics, a stream's usage object, are read when a member is
// unknown or a count is no count: unknown members never make a count unread; a bad count is left out
// (never 0), named in Unread, the other read, alike through the stream decoder, ScanEvent and
// DecodeUsage; metrics that are no object cannot be read at all. The metrics are written back as they
// came.
func TestUsageUnread(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name, metrics string
		want          tally
		unreadable    bool
	}{
		{"unknown members", `{"inputTokenCount":38,"outputTokenCount":21,"invocationLatency":"611","foo":{"a":"b"}}`, tally{In: 38, Out: 21, Reported: in | out}, false},
		{"inputTokenCount a string", `{"inputTokenCount":"800","outputTokenCount":21}`,
			tally{Out: 21, Reported: out, Unread: []string{runtime.MetricsField + ".inputTokenCount"}}, false},
		{"outputTokenCount a fraction", `{"inputTokenCount":38,"outputTokenCount":2.5}`,
			tally{In: 38, Reported: in, Unread: []string{runtime.MetricsField + ".outputTokenCount"}}, false},
		{"no object", `"x"`, tally{}, true},
	} {
		last := `{"outputs":[{"text":" -mtime -30","stop_reason":"stop"}],"amazon-bedrock-invocationMetrics":` + c.metrics + `}`
		chunks := [][]byte{[]byte(`{"outputs":[{"text":" Use find:","stop_reason":null}]}`), []byte(last)}
		d := codec{}.NewEventDecoder(bytes.NewReader(bedrocktest.ChunkStream(t, chunks)), wire.StreamContext{})
		var end *neutral.Response
		var derr error
		for {
			e, err := d.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				derr = err
				break
			}
			if e.Type == neutral.EventEnd {
				end = e.Response
			}
		}
		var info wire.Scan
		if err := (codec{}).ScanEvent(wire.RawEvent{Name: "chunk", Data: []byte(last)}, nil, &info); err != nil {
			t.Fatal(err)
		}
		u, _, uerr := codec{}.DecodeUsage([]byte(c.metrics))
		if c.unreadable {
			if derr == nil || info.UsageErr == nil || uerr == nil {
				t.Errorf("%s: stream %v, ScanEvent %v, DecodeUsage %v, want unreadable", c.name, derr, info.UsageErr, uerr)
			}
			continue
		}
		if derr != nil || info.UsageErr != nil || uerr != nil {
			t.Fatalf("%s: stream %v, ScanEvent %v, DecodeUsage %v", c.name, derr, info.UsageErr, uerr)
		}
		for path, u := range map[string]*neutral.Usage{"stream": end.Usage, "ScanEvent": info.Usage, "DecodeUsage": u} {
			if got := tallyOf(u); !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: %s counts %+v, want %+v", c.name, path, got, c.want)
			}
		}
		// the metrics are kept and written back as they came on the last chunk
		if m := end.Extra.Of(Name)[runtime.MetricsField]; string(m) != c.metrics {
			t.Errorf("%s: kept metrics %s", c.name, m)
		}
	}
}

// TestMetricsOneUnread pins that metrics whose input is unread and output absent are a partial usage, not
// none.
func TestMetricsOneUnread(t *testing.T) {
	u, _, err := codec{}.DecodeUsage([]byte(`{"inputTokenCount":"7"}`))
	if err != nil || u == nil || u.Reported != 0 || len(u.Unread) != 1 || u.Unread[0].Count != neutral.CountOf(neutral.UsageInputTokens) {
		t.Errorf("%+v %v", u, err)
	}
}
