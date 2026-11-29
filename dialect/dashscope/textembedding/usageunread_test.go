package textembedding

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread pins how the usage is read by every path alike (the answer's decoder, the usage read on
// its own, the passthrough's ScanBody): members other than total_tokens are kept whatever their values; a
// total_tokens that is not a count is left out (named in Unread, written back as it came); a usage that is
// no object cannot be read at all.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, usage string
		in          int
		reported    bool
		unread      string // the value of total_tokens named in Unread; "" for none
	}{
		{"unknown members", `{"total_tokens":7,"prompt_tokens":"7","foo":{"a":"b"}}`, 7, true, ""},
		{"string", `{"total_tokens":"800","prompt_tokens":800}`, 0, false, `"800"`},
		{"fraction", `{"total_tokens":1.5}`, 0, false, `1.5`},
		{"negative", `{"total_tokens":-3}`, 0, false, `-3`},
	} {
		body := []byte(`{"request_id":"r","output":{"embeddings":[{"text_index":0,"embedding":[0.5]}]},"usage":` + c.usage + `}`)
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatalf("%s: DecodeResponse: %v", c.name, err)
		}
		rep, err := TextEmbedding.DecodeUsage([]byte(c.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		bs, err := codec{}.ScanBody(body)
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody: %v %v", c.name, err, bs.UsageErr)
		}
		for path, u := range map[string]*neutral.Usage{"DecodeResponse": r.Usage, "DecodeUsage": &rep.Usage, "ScanBody": bs.Usage} {
			if u.InputTokens != c.in || u.Reported.Has(neutral.UsageInputTokens) != c.reported {
				t.Errorf("%s: %s: %+v", c.name, path, u)
			}
			switch {
			case c.unread == "" && len(u.Unread) != 0:
				t.Errorf("%s: %s: Unread %v", c.name, path, u.Unread)
			case c.unread != "" && (len(u.Unread) != 1 || u.Unread[0].Name != "total_tokens" || string(u.Unread[0].Value) != c.unread ||
				u.Unread[0].Count != neutral.CountOf(neutral.UsageInputTokens)):
				t.Errorf("%s: %s: Unread %v, want total_tokens %s", c.name, path, u.Unread, c.unread)
			}
		}
		w, err := codec{}.encodeResponse(r)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.unread != "" && !bytes.Contains(w.Body, []byte(`"total_tokens":`+c.unread)) {
			t.Errorf("%s: the unread count not written back as it came: %s", c.name, w.Body)
		}
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := []byte(`{"request_id":"r","output":{"embeddings":[]},"usage":` + usage + `}`)
		if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 200, Body: body}); err == nil {
			t.Errorf("usage %s: read", usage)
		}
		if _, err := TextEmbedding.DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("usage %s: read on its own", usage)
		}
		if bs, _ := (codec{}).ScanBody(body); bs.UsageErr == nil {
			t.Errorf("usage %s: scanned", usage)
		}
	}
}

// TestUsageUnstated pins that input tokens the usage does not state are never written as total_tokens 0: a
// null total comes back as it came, another dialect's unread input is left out.
func TestUsageUnstated(t *testing.T) {
	body := []byte(`{"request_id":"r","output":{"embeddings":[{"text_index":0,"embedding":[0.5]}]},"usage":{"total_tokens":null}}`)
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		u    *neutral.Usage
		want string
	}{
		{"null", r.Usage, `"usage":{"total_tokens":null}`},
		{"unread", &neutral.Usage{Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}}, `"usage":{}`},
		{"zero reported", &neutral.Usage{Reported: neutral.UsageInputTokens}, `"usage":{"total_tokens":0}`},
	} {
		w, err := codec{}.encodeResponse(&neutral.EmbeddingResponse{Usage: c.u})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(w.Body, []byte(c.want)) && !(c.want == `"usage":{}` && !bytes.Contains(w.Body, []byte(`total_tokens`))) {
			t.Errorf("%s: %s", c.name, w.Body)
		}
	}
}

// BenchmarkUsage reads a usage object on its own (decodeUsage).
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"total_tokens":42}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := decodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
