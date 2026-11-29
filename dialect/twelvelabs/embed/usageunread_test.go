package embed

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// usageBody is an answer carrying the usage object u.
func usageBody(u string) []byte {
	return []byte(`{"data":[{"embedding":[0.5],"embedding_option":"visual"}],"usage":` + u + `}`)
}

// TestUsageUnread: only the input_tokens entries are counts; an entry the reference names that is no
// count is left out and named in Unread, the others read, on every path (the decoder, the body reader,
// ScanBody, DecodeUsage), and written again as it came; other members never make usage unreadable; a
// usage that is not an object is unreadable.
func TestUsageUnread(t *testing.T) {
	for _, tc := range []struct {
		name   string
		usage  string
		counts map[string]int
		unread []string
	}{
		{"unknown members", `{"input_tokens":{"image":10,"text":2},"truncated":"yes","foo":{"bar":"baz"},"x":"y"}`,
			map[string]int{"image": 10, "text": 2}, nil},
		{"unknown entry", `{"input_tokens":{"image":10,"foo":"bar","x":{"y":1}}}`, map[string]int{"image": 10}, nil},
		{"string", `{"input_tokens":{"image":"800","text":2}}`, map[string]int{"text": 2}, []string{"input_tokens.image"}},
		{"fraction", `{"input_tokens":{"text":2,"video":1.5}}`, map[string]int{"text": 2}, []string{"input_tokens.video"}},
		{"negative", `{"input_tokens":{"audio":-3,"text":2}}`, map[string]int{"text": 2}, []string{"input_tokens.audio"}},
		{"null entry", `{"input_tokens":{"image":null,"text":2}}`, map[string]int{"text": 2}, nil},
		{"only unread", `{"input_tokens":{"image":"x"}}`, nil, []string{"input_tokens.image"}},
		{"not an object", `{"input_tokens":"800","truncated":false}`, nil, []string{"input_tokens"}},
	} {
		body := usageBody(tc.usage)
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Fatalf("%s %s: no usage", tc.name, path)
			}
			var names []string
			for _, c := range u.Unread {
				names = append(names, c.Name)
			}
			if !maps.Equal(u.InputByModality, tc.counts) || !slices.Equal(names, tc.unread) || u.Reported.Has(neutral.UsageInputTokens) {
				t.Errorf("%s %s: %v %v", tc.name, path, u.InputByModality, u.Unread)
			}
		}
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatal(tc.name, err)
		}
		check("decode", r.Usage)
		br := codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{})
		for {
			if _, err := br.Next(); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatal(tc.name, err)
			}
		}
		rr, err := br.Response()
		if err != nil {
			t.Fatal(tc.name, err)
		}
		check("body reader", rr.Usage)
		bs, err := codec{}.ScanBody(body)
		if err != nil || bs.UsageErr != nil {
			t.Fatal(tc.name, err, bs.UsageErr)
		}
		check("scan", bs.Usage)
		rep, err := Embeddings.DecodeUsage([]byte(tc.usage))
		if err != nil {
			t.Fatal(tc.name, err)
		}
		check("DecodeUsage", &rep.Usage)
		raw, err := Embeddings.ScanResponse(body)
		if err != nil {
			t.Fatal(tc.name, err)
		}
		want := neutral.UsageReported
		if tc.unread != nil {
			want = neutral.UsagePartial
		}
		if raw.UsageStatus() != want {
			t.Errorf("%s: status %v", tc.name, raw.UsageStatus())
		}
		// written again as it came: never a count of 0
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(tc.name, err)
		}
		jsontest.Same(t, tc.name, body, w.Body)
	}
	for _, u := range []string{`"x"`, `[1]`} {
		if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 200, Body: usageBody(u)}); err == nil {
			t.Error("decoded usage", u)
		}
		if bs, _ := (codec{}).ScanBody(usageBody(u)); bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: %+v", u, bs)
		}
	}
}

// TestInputTokensNamedTwice: an entry named twice is its last value: a count read after an unread one
// drops the Unread entry; one unread after a count leaves the count out. Never both.
func TestInputTokensNamedTwice(t *testing.T) {
	u := &neutral.Usage{}
	inputTokens(u, []byte(`{"image":"x","image":5}`))
	if u.InputByModality["image"] != 5 || len(u.Unread) != 0 {
		t.Errorf("last read: %v %v", u.InputByModality, u.Unread)
	}
	u = &neutral.Usage{}
	inputTokens(u, []byte(`{"image":5,"image":"x"}`))
	if _, ok := u.InputByModality["image"]; ok || len(u.Unread) != 1 || u.Unread[0].Count != neutral.CountIn(neutral.UsageInputByModality, "image") {
		t.Errorf("last unread: %v %v", u.InputByModality, u.Unread)
	}
}
