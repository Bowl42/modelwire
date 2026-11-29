package images

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadNames is the names of a usage's unread counts.
func unreadNames(u *neutral.Usage) []string {
	var s []string
	for _, c := range u.Unread {
		s = append(s, c.Name)
	}
	return s
}

// A count of the usage written as none (a string, a fraction, a negative number) is left out and named in
// Unread, the others read, the same by every path: the usage object alone, the whole answer and the
// stream's completed event; written again it is as it came. Members the codec does not read as counts
// never make one.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, usage string
		in, out     int
		images      string // Units["images_out"]
		tools       map[string]int
		unread      []string
	}{
		{"unknown members", `{"generated_images":1,"output_tokens":16384,"total_tokens":16384,"foo":"bar","bar":{"x":"y"},"tool_usage":{"web_search":2}}`, 0, 16384, "1", map[string]int{"web_search": 2}, nil},
		{"output a string", `{"generated_images":1,"input_tokens":5,"output_tokens":"800","total_tokens":805}`, 5, 0, "1", nil, []string{"output_tokens"}},
		{"input a fraction", `{"generated_images":1,"input_tokens":5.5,"output_tokens":800,"total_tokens":805}`, 0, 800, "1", nil, []string{"input_tokens"}},
		{"input negative", `{"generated_images":1,"input_tokens":-5,"output_tokens":800}`, 0, 800, "1", nil, []string{"input_tokens"}},
		{"images a string", `{"generated_images":"1","output_tokens":800,"total_tokens":800}`, 0, 800, "", nil, []string{"generated_images"}},
		{"images negative", `{"generated_images":-1,"output_tokens":800,"total_tokens":800}`, 0, 800, "", nil, []string{"generated_images"}},
		{"images a fraction", `{"generated_images":1.0,"output_tokens":800,"total_tokens":800}`, 0, 800, "", nil, []string{"generated_images"}},
		{"a tool's count a string", `{"generated_images":1,"output_tokens":800,"tool_usage":{"web_search":"2","image_search":1}}`, 0, 800, "1", map[string]int{"image_search": 1}, []string{"tool_usage.web_search"}},
		{"tool_usage no object", `{"generated_images":1,"output_tokens":800,"tool_usage":[1]}`, 0, 800, "1", nil, []string{"tool_usage"}},
		{"total a string", `{"generated_images":1,"output_tokens":800,"total_tokens":"800"}`, 0, 800, "1", nil, nil},
	} {
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Fatalf("%s: %s: no usage", c.name, path)
			}
			if got := unreadNames(u); !slices.Equal(got, c.unread) {
				t.Errorf("%s: %s: Unread %v, want %v", c.name, path, got, c.unread)
			}
			if u.InputTokens != c.in || u.OutputTokens != c.out || string(u.Units["images_out"]) != c.images {
				t.Errorf("%s: %s: %d %d %q", c.name, path, u.InputTokens, u.OutputTokens, u.Units["images_out"])
			}
			for _, k := range c.unread {
				if f := map[string]neutral.UsageFields{"input_tokens": neutral.UsageInputTokens, "output_tokens": neutral.UsageOutputTokens}[k]; f != 0 && u.Reported.Has(f) {
					t.Errorf("%s: %s: %s reported", c.name, path, k)
				}
			}
			if c.tools != nil && !maps.Equal(u.ToolUses, c.tools) {
				t.Errorf("%s: %s: tools %v", c.name, path, u.ToolUses)
			}
		}
		rep, err := Images.DecodeUsage([]byte(c.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		check("usage", &rep.Usage)
		body := fmt.Appendf(nil, `{"model":"m","created":1,"data":[{"url":"u","size":"1x1"}],"usage":%s}`, c.usage)
		r, err := Images.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		check("response", r.Usage)
		out, _, err := Images.EncodeResponse(http.Header{}, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range r.Usage.Unread {
			if !bytes.Contains(out, fmt.Appendf(nil, `"%s":%s`, x.Name[strings.LastIndexByte(x.Name, '.')+1:], x.Value)) {
				t.Errorf("%s: encoded %s", c.name, out)
			}
		}
		ev := fmt.Appendf(nil, "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"model\":\"m\",\"created\":1,\"usage\":%s}\n\n", c.usage)
		d := codec{}.NewEventDecoder(bytes.NewReader(ev), wire.StreamContext{})
		e, err := d.Next()
		if err != nil {
			t.Fatalf("%s: stream: %v", c.name, err)
		}
		check("stream", e.Usage)
		if _, err := d.Next(); err != io.EOF {
			t.Errorf("%s: stream: %v", c.name, err)
		}
	}
}

// A usage that is not an object cannot be read at all: the answer is refused, as before.
func TestUsageNotObject(t *testing.T) {
	for _, u := range []string{`"x"`, `[1]`} {
		body := fmt.Appendf(nil, `{"model":"m","created":1,"data":[{"url":"u"}],"usage":%s}`, u)
		if _, err := Images.DecodeResponse(http.Header{}, body); err == nil {
			t.Errorf("%s: decoded", u)
		}
		if _, err := Images.DecodeUsage([]byte(u)); err == nil {
			t.Errorf("%s: DecodeUsage read it", u)
		}
	}
}

// Each unread count stands for the count of the usage it is: the counts, the units and the tools.
func TestUsageUnreadCount(t *testing.T) {
	rep, err := Images.DecodeUsage([]byte(`{"generated_images":"1","input_tokens":"5","output_tokens":-1,"tool_usage":{"web_search":0.5}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]neutral.UsageCount{
		"generated_images":      neutral.CountIn(neutral.UsageUnits, "images_out"),
		"input_tokens":          neutral.CountOf(neutral.UsageInputTokens),
		"output_tokens":         neutral.CountOf(neutral.UsageOutputTokens),
		"tool_usage.web_search": neutral.CountIn(neutral.UsageToolUses, "web_search"),
	}
	u := &rep.Usage
	if len(u.Unread) != len(want) {
		t.Fatalf("Unread %v", u.Unread)
	}
	for _, x := range u.Unread {
		if x.Count != want[x.Name] || u.States(x.Count) || !u.Unstated(x.Count) {
			t.Errorf("%s: %+v", x.Name, x.Count)
		}
	}
}

// Another dialect's usage is written with the counts it states only: an unread or unstated count, or a
// negative one, is left out (never 0), and no total is made where any count is unread or a summand
// unstated.
func TestWriteUsageForeign(t *testing.T) {
	unreadIn := []neutral.UnreadCount{{Name: "x", Value: []byte(`"5"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}
	for _, c := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"stated", neutral.Usage{InputTokens: 3, OutputTokens: 5, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"input_tokens":3,"output_tokens":5,"total_tokens":8}`},
		{"output only", neutral.Usage{OutputTokens: 5, Reported: neutral.UsageOutputTokens}, `{"output_tokens":5,"total_tokens":5}`},
		{"none stated", neutral.Usage{Units: map[string]neutral.Decimal{"images_out": "2"}}, `{"generated_images":2}`},
		{"input unread", neutral.Usage{OutputTokens: 5, Unread: unreadIn, Reported: neutral.UsageOutputTokens}, `{"output_tokens":5}`},
		{"a non-zero input an unread entry stands for", neutral.Usage{InputTokens: 3, OutputTokens: 5, Unread: unreadIn, Reported: neutral.UsageOutputTokens}, `{"output_tokens":5}`},
		{"negative", neutral.Usage{InputTokens: -3, OutputTokens: 5, ToolUses: map[string]int{"web_search": -1}, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"output_tokens":5}`},
		{"fractional unit", neutral.Usage{OutputTokens: 5, Units: map[string]neutral.Decimal{"images_out": "1.5"}, Reported: neutral.UsageOutputTokens}, `{"output_tokens":5,"total_tokens":5}`},
	} {
		if got := string(writeUsage(&c.u)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
