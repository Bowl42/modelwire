package images

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadCounts are the counts the unread names stand for (a details object that is no object, none).
var unreadCounts = map[string]neutral.UsageCount{
	"input_tokens": neutral.CountOf(neutral.UsageInputTokens), "output_tokens": neutral.CountOf(neutral.UsageOutputTokens),
	"input_tokens_details.image_tokens": neutral.CountIn(neutral.UsageInputByModality, "image"),
	"input_tokens_details":              {},
}

// TestUsageUnread: a known count that is no count is left out and named in Unread through every path
// (answer, completed event, DecodeUsage), the others read (the images an answer holds too), and written
// back as it came; unknown members never make the usage unreadable; only a usage that is no object does.
func TestUsageUnread(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, tc := range []struct {
		name, usage string
		in, out     int
		reported    neutral.UsageFields
		inModality  map[string]int
		unread      []string
	}{
		{"unknown members", `{"input_tokens":50,"input_tokens_details":{"image_tokens":40,"text_tokens":10,"foo":"bar","odd":{"a":1}},"output_tokens":4160,"total_tokens":4210,"foo":"bar","x":{"y":1}}`,
			50, 4160, in | out, map[string]int{"image": 40, "text": 10}, nil},
		{"string count", `{"input_tokens":"800","output_tokens":4160,"total_tokens":4960}`, 0, 4160, out, nil, []string{"input_tokens"}},
		{"fraction", `{"input_tokens":50,"output_tokens":41.5}`, 50, 0, in, nil, []string{"output_tokens"}},
		{"negative detail", `{"input_tokens":50,"input_tokens_details":{"image_tokens":-1,"text_tokens":10},"output_tokens":4160}`,
			50, 4160, in | out, map[string]int{"text": 10}, []string{"input_tokens_details.image_tokens"}},
		{"details no object", `{"input_tokens":50,"input_tokens_details":"x","output_tokens":4160}`, 50, 4160, in | out, nil, []string{"input_tokens_details"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(path string, u *neutral.Usage) {
				t.Helper()
				if u == nil {
					t.Fatalf("%s: no usage", path)
				}
				var names []string
				for _, x := range u.Unread {
					names = append(names, x.Name)
					if x.Count != unreadCounts[x.Name] {
						t.Errorf("%s: %s stands for %+v, want %+v", path, x.Name, x.Count, unreadCounts[x.Name])
					}
				}
				if u.InputTokens != tc.in || u.OutputTokens != tc.out || u.Reported != tc.reported || !reflect.DeepEqual(u.InputByModality, tc.inModality) ||
					strings.Join(names, ",") != strings.Join(tc.unread, ",") {
					t.Errorf("%s: %+v, unread %v", path, u, names)
				}
			}
			c := codec{}
			body := []byte(`{"created":1,"data":[{"b64_json":"aGk="}],"usage":` + tc.usage + `}`)
			r, err := c.DecodeResponse(wire.JSONResponse(body))
			if err != nil {
				t.Fatal(err)
			}
			check("answer", r.Usage)
			if r.Usage.Units["images_out"] != "1" {
				t.Errorf("images %v", r.Usage.Units)
			}
			w, err := c.EncodeResponse(r, wire.ResponseOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range r.Usage.Unread {
				if !bytes.Contains(w.Body, x.Value) {
					t.Errorf("%s not written back as it came: %s", x.Name, w.Body)
				}
			}
			back, err := c.DecodeResponse(w)
			if err != nil {
				t.Fatal(err)
			}
			check("written back", back.Usage)
			if !reflect.DeepEqual(back.Usage.Extra, r.Usage.Extra) {
				t.Errorf("kept %v, read back %v", r.Usage.Extra, back.Usage.Extra)
			}
			u, _, err := c.DecodeUsage([]byte(tc.usage))
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeUsage", u)
			ev := `{"type":"image_generation.completed","b64_json":"aGk=","created_at":1,"usage":` + tc.usage + `}`
			dec := c.NewEventDecoder(strings.NewReader("event: image_generation.completed\ndata: "+ev+"\n\n"), wire.StreamContext{})
			var got *neutral.Usage
			for {
				e, err := dec.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if e.Usage != nil {
					got = e.Usage
				}
			}
			check("stream", got)
		})
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse([]byte(`{"created":1,"data":[],"usage":` + usage + `}`))); err == nil {
			t.Errorf("%s: read", usage)
		}
	}
}

// TestUnstatedNotWritten: a usage of another dialect whose input is unread, its other counts 0 and not
// reported, is written with no input count, no total and no 0 for a count nobody stated.
func TestUnstatedNotWritten(t *testing.T) {
	writeUsage := func(u *neutral.Usage, name string) []byte {
		b, _ := writeUsage(u, name, wire.ResponseOptions{ListLoss: true})
		return b
	}
	u := &neutral.Usage{OutputTokens: 7, Reported: neutral.UsageOutputTokens,
		Unread: []neutral.UnreadCount{{Name: "promptTokenCount", Value: []byte(`"9"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}}
	if got := string(writeUsage(u, GenerationsName)); got != `{"output_tokens":7}` {
		t.Errorf("usage %s", got)
	}
	if got := string(writeUsage(&neutral.Usage{}, GenerationsName)); got != `{}` {
		t.Errorf("empty usage %s", got)
	}
	// both stated, nothing unread: the total
	if got := string(writeUsage(&neutral.Usage{InputTokens: 3, OutputTokens: 7, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, GenerationsName)); got != `{"input_tokens":3,"output_tokens":7,"total_tokens":10}` {
		t.Errorf("usage %s", got)
	}
}
