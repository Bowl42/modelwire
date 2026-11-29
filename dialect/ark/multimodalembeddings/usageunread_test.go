package multimodalembeddings

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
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
// Unread, the others read, the same by the usage object alone, the whole answer and the raw answer;
// written again it is as it came. Members the codec does not read as counts never make one.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, usage string
		in          int
		text, image int
		unread      []string
	}{
		{"unknown members", `{"prompt_tokens":20,"prompt_tokens_details":{"image_tokens":12,"text_tokens":8,"video_tokens":"x","foo":{"a":1}},"total_tokens":20,"foo":"bar"}`, 20, 8, 12, nil},
		{"prompt a string", `{"prompt_tokens":"20","prompt_tokens_details":{"image_tokens":12,"text_tokens":8},"total_tokens":20}`, 0, 8, 12, []string{"prompt_tokens"}},
		{"text a fraction", `{"prompt_tokens":20,"prompt_tokens_details":{"image_tokens":12,"text_tokens":8.5},"total_tokens":20}`, 20, 0, 12, []string{"prompt_tokens_details.text_tokens"}},
		{"image negative", `{"prompt_tokens":20,"prompt_tokens_details":{"image_tokens":-12,"text_tokens":8},"total_tokens":20}`, 20, 8, 0, []string{"prompt_tokens_details.image_tokens"}},
		{"details no object", `{"prompt_tokens":20,"prompt_tokens_details":"x","total_tokens":20}`, 20, 0, 0, []string{"prompt_tokens_details"}},
		{"total a string", `{"prompt_tokens":20,"total_tokens":"20"}`, 20, 0, 0, nil},
	} {
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Fatalf("%s: %s: no usage", c.name, path)
			}
			if got := unreadNames(u); !slices.Equal(got, c.unread) {
				t.Errorf("%s: %s: Unread %v, want %v", c.name, path, got, c.unread)
			}
			if u.InputTokens != c.in || u.Reported.Has(neutral.UsageInputTokens) != (c.in != 0) || u.InputByModality["text"] != c.text || u.InputByModality["image"] != c.image {
				t.Errorf("%s: %s: %d %v %v", c.name, path, u.InputTokens, u.InputByModality, u.Reported)
			}
		}
		rep, err := MultimodalEmbeddings.DecodeUsage([]byte(c.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		check("usage", &rep.Usage)
		body := fmt.Appendf(nil, `{"created":1,"data":{"embedding":[0.5,-0.25],"object":"embedding"},"id":"x","model":"m","object":"list","usage":%s}`, c.usage)
		r, err := MultimodalEmbeddings.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		check("response", r.Usage)
		out, _, err := MultimodalEmbeddings.EncodeResponse(http.Header{}, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range r.Usage.Unread {
			if !bytes.Contains(out, fmt.Appendf(nil, `"%s":%s`, x.Name[strings.LastIndexByte(x.Name, '.')+1:], x.Value)) {
				t.Errorf("%s: encoded %s", c.name, out)
			}
		}
		rr, err := MultimodalEmbeddings.ScanResponse(body)
		if err != nil || rr.UsageErr() != nil {
			t.Fatalf("%s: ScanResponse: %v %v", c.name, err, rr.UsageErr())
		}
		u := rr.Usage()
		check("raw", &u)
		want := neutral.UsageReported
		if len(c.unread) > 0 {
			want = neutral.UsagePartial
		}
		if rr.UsageStatus() != want || (rr.UsageCountErr() != nil) != (len(c.unread) > 0) {
			t.Errorf("%s: raw status %v, %v", c.name, rr.UsageStatus(), rr.UsageCountErr())
		}
	}
}

// A usage that is not an object cannot be read at all: the answer is refused, and the raw answer's usage
// is unreadable, as before.
func TestUsageNotObject(t *testing.T) {
	for _, u := range []string{`"x"`, `[1]`} {
		body := fmt.Appendf(nil, `{"created":1,"data":{"embedding":[0.5],"object":"embedding"},"model":"m","object":"list","usage":%s}`, u)
		if _, err := MultimodalEmbeddings.DecodeResponse(http.Header{}, body); err == nil {
			t.Errorf("%s: decoded", u)
		}
		if _, err := MultimodalEmbeddings.DecodeUsage([]byte(u)); err == nil {
			t.Errorf("%s: DecodeUsage read it", u)
		}
		rr, err := MultimodalEmbeddings.ScanResponse(body)
		if err != nil || rr.UsageErr() == nil || rr.UsageStatus() != neutral.UsageUnreadable {
			t.Errorf("%s: ScanResponse: %v %v", u, err, rr.UsageErr())
		}
	}
}

// Each unread count stands for the count of the usage it is; another dialect's usage is written with
// the counts it states only: an unread, unstated or negative count is left out (never 0), and no total is
// made where any count is unread.
func TestWriteUsageForeign(t *testing.T) {
	rep, err := MultimodalEmbeddings.DecodeUsage([]byte(`{"prompt_tokens":20,"prompt_tokens_details":{"image_tokens":"12","text_tokens":8}}`))
	if err != nil {
		t.Fatal(err)
	}
	if u := rep.Usage; len(u.Unread) != 1 || u.Unread[0].Count != neutral.CountIn(neutral.UsageInputByModality, "image") {
		t.Errorf("Unread %+v", u.Unread)
	}
	unread := []neutral.UnreadCount{{Name: "x", Value: []byte(`"3"`), Count: neutral.CountIn(neutral.UsageInputByModality, "image")}}
	for _, c := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"stated", neutral.Usage{InputTokens: 20, Reported: neutral.UsageInputTokens}, `{"prompt_tokens":20,"total_tokens":20}`},
		{"none stated", neutral.Usage{}, `{}`},
		{"a modality unread", neutral.Usage{InputTokens: 20, InputByModality: map[string]int{"text": 8}, Unread: unread, Reported: neutral.UsageInputTokens}, `{"prompt_tokens":20,"prompt_tokens_details":{"text_tokens":8}}`},
		{"negative", neutral.Usage{InputTokens: -20, InputByModality: map[string]int{"text": -8}, Reported: neutral.UsageInputTokens}, `{"prompt_tokens_details":{}}`},
	} {
		r, err := MultimodalEmbeddings.DecodeResponse(http.Header{}, []byte(`{"data":{"embedding":[0.5],"object":"embedding"},"model":"m","object":"list"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Usage = &c.u
		// what is left out is a loss the encoder reports (a negative count is not read back)
		out, _, err := MultimodalEmbeddings.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss("not_read_back", "usage_unread"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(out, []byte(`"usage":`+c.want)) {
			t.Errorf("%s: %s, want usage %s", c.name, out, c.want)
		}
	}
}
