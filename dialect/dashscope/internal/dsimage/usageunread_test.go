package dsimage

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread pins how an image task's usage is read, on its own and inside an answer alike: members
// the codec does not read as counts are kept whatever their values; a count that is not one leaves only
// that count out (named in Unread, written back as it came), the others read; a usage that is no object
// cannot be read at all.
func TestUsageUnread(t *testing.T) {
	const name = "dashscope.test"
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	counts := map[string]neutral.UsageCount{"image_count": neutral.CountIn(neutral.UsageUnits, "images_out"),
		"input_tokens": neutral.CountOf(in), "output_tokens": neutral.CountOf(out)}
	for _, c := range []struct {
		name, usage string
		reported    neutral.UsageFields
		in, out     int
		images      string // Units images_out; "" for none
		unread      string // the count named in Unread; "" for none
		value       string // its value as it came
	}{
		{"unknown members", `{"image_count":1,"input_tokens":3,"output_tokens":4,"foo":"bar","bar":{"a":"b"}}`, in | out, 3, 4, "1", "", ""},
		{"image_count string", `{"image_count":"800","input_tokens":3,"output_tokens":4}`, in | out, 3, 4, "", "image_count", `"800"`},
		{"image_count negative", `{"image_count":-1,"size":"1024*1024"}`, 0, 0, 0, "", "image_count", `-1`},
		{"image_count fraction", `{"image_count":2.0,"input_tokens":3,"output_tokens":4}`, in | out, 3, 4, "", "image_count", `2.0`},
		{"input string", `{"image_count":2,"input_tokens":"800","output_tokens":4}`, out, 0, 4, "2", "input_tokens", `"800"`},
		{"input fraction", `{"image_count":2,"input_tokens":1.5,"output_tokens":4}`, out, 0, 4, "2", "input_tokens", `1.5`},
		{"output negative", `{"image_count":2,"input_tokens":3,"output_tokens":-4}`, in, 3, 0, "2", "output_tokens", `-4`},
	} {
		body := []byte(`{"request_id":"r","output":{"task_id":"t","task_status":"SUCCEEDED","results":[{"url":"https://example.com/a.png"}]},"usage":` + c.usage + `}`)
		alone, err := DecodeUsage(name, []byte(c.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		r, err := DecodeResponse(name, &wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatalf("%s: DecodeResponse: %v", c.name, err)
		}
		for path, u := range map[string]*neutral.Usage{"DecodeUsage": alone, "DecodeResponse": r.Usage} {
			images, has := u.Units["images_out"]
			if u.Reported != c.reported || u.InputTokens != c.in || u.OutputTokens != c.out || string(images) != c.images || has != (c.images != "") {
				t.Errorf("%s: %s: %+v", c.name, path, u)
			}
			switch {
			case c.unread == "" && len(u.Unread) != 0:
				t.Errorf("%s: %s: Unread %v", c.name, path, u.Unread)
			case c.unread != "" && (len(u.Unread) != 1 || u.Unread[0].Name != c.unread || string(u.Unread[0].Value) != c.value):
				t.Errorf("%s: %s: Unread %v, want %s %s", c.name, path, u.Unread, c.unread, c.value)
			case c.unread != "" && (u.Unread[0].Count != counts[c.unread] || u.States(u.Unread[0].Count)):
				t.Errorf("%s: %s: Unread %v stands for no count left out", c.name, path, u.Unread)
			}
		}
		w, err := EncodeResponse(name, FormResults, r)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.unread != "" && (!bytes.Contains(w.Body, []byte(`"`+c.unread+`":`+c.value)) || bytes.Contains(w.Body, []byte(`"`+c.unread+`":0`))) {
			t.Errorf("%s: the unread count not written back as it came: %s", c.name, w.Body)
		}
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := []byte(`{"request_id":"r","output":{"task_id":"t","task_status":"SUCCEEDED"},"usage":` + usage + `}`)
		if _, err := DecodeResponse(name, &wire.Response{Status: 200, Body: body}); err == nil {
			t.Errorf("usage %s: read", usage)
		}
		if _, err := DecodeUsage(name, []byte(usage)); err == nil {
			t.Errorf("usage %s: read on its own", usage)
		}
	}
}

// TestUsageUnstated pins that a usage is written with no token count it does not state (none as 0): a
// count unread, null, or not reported and 0.
func TestUsageUnstated(t *testing.T) {
	const name = "dashscope.test"
	for _, c := range []struct {
		usage, want string
	}{
		{`{"image_count":1,"input_tokens":"3","output_tokens":4}`, `{"image_count":1,"output_tokens":4,"input_tokens":"3"}`},
		{`{"image_count":1,"input_tokens":null,"output_tokens":0}`, `{"image_count":1,"output_tokens":0,"input_tokens":null}`},
	} {
		body := []byte(`{"request_id":"r","output":{"task_id":"t","task_status":"SUCCEEDED"},"usage":` + c.usage + `}`)
		r, err := DecodeResponse(name, &wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		w, err := EncodeResponse(name, FormResults, r)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(w.Body, []byte(`"usage":`+c.want)) {
			t.Errorf("%s: %s", c.usage, w.Body)
		}
	}
	// another dialect's usage: images only, the tokens unread
	r := &neutral.ImageResponse{Origin: "other", Usage: &neutral.Usage{Units: map[string]neutral.Decimal{"images_out": "1"},
		Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"3"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}}}
	w, err := EncodeResponse(name, FormResults, r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(w.Body, []byte(`"usage":{"image_count":1}`)) {
		t.Errorf("another dialect's usage: %s", w.Body)
	}
}

// BenchmarkUsage reads an image task's usage object on its own (DecodeUsage).
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"image_count":2,"size":"1024*1024","input_tokens":120,"output_tokens":2048}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := DecodeUsage("dashscope.test", raw); err != nil {
			b.Fatal(err)
		}
	}
}
