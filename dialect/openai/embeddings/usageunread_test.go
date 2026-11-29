package embeddings

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadCounts are the counts the unread names stand for (a details object that is no object, none).
var unreadCounts = map[string]neutral.UsageCount{
	"prompt_tokens": neutral.CountOf(neutral.UsageInputTokens), "completion_tokens": neutral.CountOf(neutral.UsageOutputTokens),
	"prompt_tokens_details.image_tokens": neutral.CountIn(neutral.UsageInputByModality, "image"),
	"prompt_tokens_details":              {}, "cost": neutral.CountIn(neutral.UsageCost, ""),
}

// TestUsageUnread: a known count that is no count is left out and named in Unread (answer, DecodeUsage),
// the others read, and written back as it came; unknown members never make the usage unreadable; only a
// usage that is no object does.
func TestUsageUnread(t *testing.T) {
	body := func(usage string) []byte {
		return []byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5]}],"model":"m","usage":` + usage + `}`)
	}
	for _, tc := range []struct {
		name, usage string
		in, out     int
		reported    neutral.UsageFields
		modality    map[string]int
		cost        string
		unread      []string
	}{
		{"unknown members", `{"prompt_tokens":10,"total_tokens":10,"foo":"bar","x":{"y":1},"cost":0.5,"prompt_tokens_details":{"text_tokens":8,"file_tokens":2,"foo":"bar","odd":{"a":1}}}`,
			10, 0, neutral.UsageInputTokens, map[string]int{"text": 8, "document": 2}, "0.5", nil},
		{"string count", `{"prompt_tokens":"800","completion_tokens":0,"total_tokens":800}`, 0, 0, neutral.UsageOutputTokens, nil, "", []string{"prompt_tokens"}},
		{"fraction", `{"prompt_tokens":5,"completion_tokens":0.5}`, 5, 0, neutral.UsageInputTokens, nil, "", []string{"completion_tokens"}},
		{"negative detail", `{"prompt_tokens":10,"prompt_tokens_details":{"text_tokens":8,"image_tokens":-2}}`, 10, 0, neutral.UsageInputTokens, map[string]int{"text": 8}, "", []string{"prompt_tokens_details.image_tokens"}},
		{"details no object", `{"prompt_tokens":10,"prompt_tokens_details":"x"}`, 10, 0, neutral.UsageInputTokens, nil, "", []string{"prompt_tokens_details"}},
		{"cost no number", `{"prompt_tokens":10,"cost":"free"}`, 10, 0, neutral.UsageInputTokens, nil, "", []string{"cost"}},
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
				cost := ""
				if u.Cost != nil {
					cost = u.Cost.Amount
				}
				if u.InputTokens != tc.in || u.OutputTokens != tc.out || u.Reported != tc.reported || !reflect.DeepEqual(u.InputByModality, tc.modality) ||
					cost != tc.cost || strings.Join(names, ",") != strings.Join(tc.unread, ",") {
					t.Errorf("%s: %+v, unread %v", path, u, names)
				}
			}
			r, err := codec{}.DecodeResponse(wire.JSONResponse(body(tc.usage)))
			if err != nil {
				t.Fatal(err)
			}
			check("response", r.Usage)
			if tc.unread == nil && len(r.Usage.Extra.Of(Name)) == 0 {
				t.Errorf("unknown members not kept: %+v", r.Usage)
			}
			w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range r.Usage.Unread {
				if !bytes.Contains(w.Body, x.Value) {
					t.Errorf("%s not written back as it came: %s", x.Name, w.Body)
				}
			}
			back, err := codec{}.DecodeResponse(w)
			if err != nil {
				t.Fatal(err)
			}
			check("written back", back.Usage)
			if !reflect.DeepEqual(back.Usage.Extra, r.Usage.Extra) {
				t.Errorf("kept %v, read back %v", r.Usage.Extra, back.Usage.Extra)
			}
			u, _, err := codec{}.DecodeUsage([]byte(tc.usage))
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeUsage", u)
		})
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body(usage))); err == nil {
			t.Errorf("%s: read", usage)
		}
	}
}

// TestUnstatedNotWritten: a usage of another dialect whose input is unread, its other counts 0 and not
// reported, is written with no input count, no total and no 0 for a count nobody stated.
func TestUnstatedNotWritten(t *testing.T) {
	u := &neutral.Usage{OutputTokens: 7, Reported: neutral.UsageOutputTokens,
		Unread: []neutral.UnreadCount{{Name: "promptTokenCount", Value: []byte(`"9"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}}
	if got := string(encodeUsage(u, wire.ResponseOptions{})); got != `{"completion_tokens":7}` {
		t.Errorf("usage %s", got)
	}
	if got := string(encodeUsage(&neutral.Usage{}, wire.ResponseOptions{})); got != `{}` {
		t.Errorf("empty usage %s", got)
	}
	if got := string(encodeUsage(&neutral.Usage{InputTokens: 3, Reported: neutral.UsageInputTokens}, wire.ResponseOptions{})); got != `{"prompt_tokens":3,"total_tokens":3}` {
		t.Errorf("usage %s", got)
	}
}
