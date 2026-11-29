package multimodalembedding

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread pins how the usage is read by every path alike (the answer's decoder, the usage read on
// its own, the passthrough's ScanBody): members the codec does not read as counts are kept whatever their
// values; a count that is not one leaves only that count out (named in Unread, written back as it came),
// the others read; a usage that is no object cannot be read at all.
func TestUsageUnread(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	text, image := neutral.CountIn(neutral.UsageInputByModality, "text"), neutral.CountIn(neutral.UsageInputByModality, "image")
	for _, c := range []struct {
		name, usage string
		reported    neutral.UsageFields
		in          int
		by          map[string]int
		units       map[string]neutral.Decimal
		unread      string // the count named in Unread; "" for none
		value       string
		count       neutral.UsageCount // the count it stands for
		back        string             // what the answer encoded again holds of the usage
	}{
		{"unknown members", `{"input_tokens":20,"input_tokens_details":{"text_tokens":8,"image_tokens":12,"foo":"bar"},"image_count":1,"total_tokens":"20","bar":{"a":1}}`,
			in, 20, map[string]int{"text": 8, "image": 12}, map[string]neutral.Decimal{"images_in": "1"}, "", "", neutral.UsageCount{}, `"input_tokens":20`},
		{"detail string", `{"input_tokens":20,"input_tokens_details":{"text_tokens":"8","image_tokens":12},"image_count":1}`,
			in, 20, map[string]int{"image": 12}, map[string]neutral.Decimal{"images_in": "1"}, "input_tokens_details.text_tokens", `"8"`, text, `"text_tokens":"8"`},
		{"detail fraction", `{"input_tokens":20,"input_tokens_details":{"text_tokens":8,"image_tokens":12.0}}`,
			in, 20, map[string]int{"text": 8}, nil, "input_tokens_details.image_tokens", `12.0`, image, `"image_tokens":12.0`},
		{"details no object", `{"input_tokens":20,"input_tokens_details":[8,12],"output_tokens":0}`,
			in | out, 20, nil, nil, "input_tokens_details", `[8,12]`, neutral.UsageCount{}, `"input_tokens_details":[8,12]`},
		// input_tokens counts text only: an unread part leaves the input tokens out, the other part kept as it came
		{"input fraction", `{"input_tokens":2.5,"image_tokens":12,"duration":3}`,
			0, 0, map[string]int{"image": 12}, map[string]neutral.Decimal{"video_in_seconds": "3"}, "input_tokens", `2.5`, neutral.CountOf(in), `"input_tokens":2.5`},
		{"image_tokens negative", `{"input_tokens":8,"image_tokens":-12}`,
			0, 0, nil, nil, "image_tokens", `-12`, neutral.CountOf(in), `"image_tokens":-12,"input_tokens":8`},
		{"image_count fraction", `{"input_tokens":8,"image_count":1.0}`,
			in, 8, nil, nil, "image_count", `1.0`, neutral.CountIn(neutral.UsageUnits, "images_in"), `"image_count":1.0`},
		{"duration string", `{"input_tokens":8,"duration":"3"}`,
			in, 8, nil, nil, "duration", `"3"`, neutral.CountIn(neutral.UsageUnits, "video_in_seconds"), `"duration":"3"`},
	} {
		body := []byte(`{"request_id":"r","output":{"embeddings":[{"index":0,"embedding":[0.5],"type":"text"}]},"usage":` + c.usage + `}`)
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatalf("%s: DecodeResponse: %v", c.name, err)
		}
		rep, err := MultimodalEmbedding.DecodeUsage([]byte(c.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		bs, err := codec{}.ScanBody(body)
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody: %v %v", c.name, err, bs.UsageErr)
		}
		for path, u := range map[string]*neutral.Usage{"DecodeResponse": r.Usage, "DecodeUsage": &rep.Usage, "ScanBody": bs.Usage} {
			if u.Reported != c.reported || u.InputTokens != c.in || len(u.InputByModality) != len(c.by) || len(u.Units) != len(c.units) {
				t.Errorf("%s: %s: %+v", c.name, path, u)
			}
			for k, v := range c.by {
				if u.InputByModality[k] != v {
					t.Errorf("%s: %s: InputByModality %v, want %v", c.name, path, u.InputByModality, c.by)
				}
			}
			for k, v := range c.units {
				if u.Units[k] != v {
					t.Errorf("%s: %s: Units %v, want %v", c.name, path, u.Units, c.units)
				}
			}
			switch {
			case c.unread == "" && len(u.Unread) != 0:
				t.Errorf("%s: %s: Unread %v", c.name, path, u.Unread)
			case c.unread != "" && (len(u.Unread) != 1 || u.Unread[0].Name != c.unread || string(u.Unread[0].Value) != c.value || u.Unread[0].Count != c.count):
				t.Errorf("%s: %s: Unread %v, want %s %s %v", c.name, path, u.Unread, c.unread, c.value, c.count)
			case c.unread != "" && c.count != (neutral.UsageCount{}) && u.States(c.count):
				t.Errorf("%s: %s: %v both stated and unread", c.name, path, c.count)
			}
		}
		w, err := codec{}.encodeResponse(r)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !bytes.Contains(w.Body, []byte(c.back)) || bytes.Contains(w.Body, []byte(`:-`)) && !strings.Contains(c.usage, ":-") {
			t.Errorf("%s: usage not written back as it came: %s", c.name, w.Body)
		}
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := []byte(`{"request_id":"r","output":{"embeddings":[]},"usage":` + usage + `}`)
		if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 200, Body: body}); err == nil {
			t.Errorf("usage %s: read", usage)
		}
		if _, err := MultimodalEmbedding.DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("usage %s: read on its own", usage)
		}
		if bs, _ := (codec{}).ScanBody(body); bs.UsageErr == nil {
			t.Errorf("usage %s: scanned", usage)
		}
	}
}

// TestUsageUnstated pins that a usage of another dialect is written with no count it does not state: none
// as 0, none as a difference below 0.
func TestUsageUnstated(t *testing.T) {
	unread := []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}
	for _, c := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"input unread", neutral.Usage{OutputTokens: 0, Unread: unread}, `{}`},
		{"image above input", neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens, InputByModality: map[string]int{"image": 12}}, `{"image_tokens":12}`},
		{"image alone", neutral.Usage{InputTokens: 12, InputByModality: map[string]int{"image": 12}, Unread: unread}, `{"image_tokens":12}`},
		{"stated", neutral.Usage{InputTokens: 20, Reported: neutral.UsageInputTokens, InputByModality: map[string]int{"image": 12}}, `{"input_tokens":8,"image_tokens":12}`},
		{"unreported", neutral.Usage{InputTokens: 20, InputByModality: map[string]int{"image": 12}}, `{"image_tokens":12}`},
	} {
		var b wirejson.Builder
		encodeUsage(&b, &c.u)
		if got := string(b.Bytes()); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// BenchmarkUsage reads a usage object on its own (decodeUsage).
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"input_tokens":20,"input_tokens_details":{"text_tokens":8,"image_tokens":12},"image_count":1,"duration":3,"total_tokens":20}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := decodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// TestImageOnlyInput: a usage stating image_tokens alone states the input tokens (Reported), the image's,
// and is written again without an input_tokens it left out.
func TestImageOnlyInput(t *testing.T) {
	raw := []byte(`{"image_tokens":12,"image_count":1}`)
	u, err := decodeUsage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.InputTokens != 12 || !u.Reported.Has(neutral.UsageInputTokens) || len(u.Unread) != 0 {
		t.Errorf("%+v", u)
	}
	var b wirejson.Builder
	encodeUsage(&b, u)
	if !wirejson.Equal(b.Bytes(), raw) {
		t.Errorf("written again as %s", b.Bytes())
	}
}
