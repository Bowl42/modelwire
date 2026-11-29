package embedcontent

import (
	"bytes"
	"maps"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/dialect/google/internal/embedwire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread reads usageMetadata (embedwire.ReadUsage) through every path (the response decoder,
// DecodeUsage, ScanBody): a member not read as a count never makes the usage unreadable; a count that
// is no count, a promptTokenDetails entry's too, is left out alone and named in Unread, the others read
// the same on each path, and written again as it came; a usageMetadata that is no object is refused.
func TestUsageUnread(t *testing.T) {
	for _, x := range []struct {
		name     string
		usage    string
		input    int
		reported neutral.UsageFields
		inBy     map[string]int
		unread   []string
	}{
		{"unknown members", `{"promptTokenCount":8,"future":"x","futureDetails":{"a":"b"},"promptTokenDetails":[{"modality":"TEXT","tokenCount":8,"note":"x"}]}`,
			8, neutral.UsageInputTokens, map[string]int{"text": 8}, nil},
		{"string", `{"promptTokenCount":"8","promptTokenDetails":[{"modality":"TEXT","tokenCount":8}]}`,
			0, 0, map[string]int{"text": 8}, []string{"promptTokenCount"}},
		{"negative", `{"promptTokenCount":-8}`, 0, 0, nil, []string{"promptTokenCount"}},
		{"list entry", `{"promptTokenCount":12,"promptTokenDetails":[{"modality":"TEXT","tokenCount":8},{"modality":"IMAGE","tokenCount":4.5}]}`,
			12, neutral.UsageInputTokens, map[string]int{"text": 8}, []string{"promptTokenDetails.1.tokenCount"}},
	} {
		body := `{"embedding":{"values":[0.1,-0.25]},"usageMetadata":` + x.usage + `}`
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
			if u.InputTokens != x.input || u.Reported != x.reported || !maps.Equal(u.InputByModality, x.inBy) || !slices.Equal(names, x.unread) {
				t.Errorf("%s: %s: input %d reported %v by modality %v unread %v", x.name, path, u.InputTokens, u.Reported, u.InputByModality, names)
			}
		}
		r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(body)))
		if err != nil {
			t.Fatalf("%s: decode: %v", x.name, err)
		}
		check("DecodeResponse", r.Usage)
		u, _, err := codec{}.DecodeUsage([]byte(x.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", x.name, err)
		}
		check("DecodeUsage", u)
		bs, err := codec{}.ScanBody([]byte(body))
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody: %v %v", x.name, err, bs.UsageErr)
		}
		check("ScanBody", bs.Usage)
		out, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatalf("%s: encode: %v", x.name, err)
		}
		for _, n := range r.Usage.Unread {
			if !bytes.Contains(out.Body, n.Value) {
				t.Errorf("%s: %s written as %s", x.name, n.Name, out.Body)
			}
		}
		back, err := codec{}.DecodeResponse(out)
		if err != nil {
			t.Fatalf("%s: decode again: %v", x.name, err)
		}
		check("written again", back.Usage)
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := `{"embedding":{"values":[0.1]},"usageMetadata":` + usage + `}`
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse([]byte(body))); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if bs, err := (codec{}).ScanBody([]byte(body)); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody %v %v", usage, err, bs.UsageErr)
		}
	}
}

// TestEncodeUsageUnstated writes a usage of another dialect: an input it does not state, or names
// unread, is left out, never written as 0; a modality count below 0 is left out.
func TestEncodeUsageUnstated(t *testing.T) {
	for _, c := range []struct {
		name string
		u    *neutral.Usage
		want string
	}{
		{"none", &neutral.Usage{}, `{}`},
		{"input unread", &neutral.Usage{Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}}, `{}`},
		{"input", &neutral.Usage{InputTokens: 3, Reported: neutral.UsageInputTokens, InputByModality: map[string]int{"text": 3, "image": -1}},
			`{"promptTokenCount":3,"promptTokenDetails":[{"modality":"TEXT","tokenCount":3}]}`},
	} {
		if got := embedwire.AppendUsage(nil, c.u, Name); string(got) != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
