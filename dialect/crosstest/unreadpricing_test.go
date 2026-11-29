package crosstest

import (
	"bytes"
	"errors"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/pricing"
)

// A usage a decoder read with a count it could not read is not priced as it is: Quantities and
// AssessUsage refuse it (ErrUnreadUsage, naming the count); Settle takes the count from the estimate, and
// the meters the count holds (the input total holding the cache reads) too, never a figure made of the
// counts read alone.
func TestUnreadUsagePriced(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[{"type":"text","text":"Hi"}],` +
		`"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":"abc","cache_read_input_tokens":5,"output_tokens":300}}`)
	r, err := a.DecodeResponse(http.Header{}, body)
	if err != nil {
		t.Fatal(err)
	}
	u := *r.Usage
	var ue *neutral.UnreadCountsError
	if _, err := pricing.Quantities(u, nil); !errors.Is(err, pricing.ErrUnreadUsage) || !errors.As(err, &ue) || ue.Counts[0].Name != "input_tokens" {
		t.Errorf("Quantities: %v", err)
	}
	m := model(t, "claude-opus-4-8", "anthropic.messages")
	if _, err := pricing.AssessUsage(pricing.Prepare(m), u, m, catalog.Attrs{}); !errors.Is(err, pricing.ErrUnreadUsage) {
		t.Errorf("AssessUsage: %v", err)
	}
	est := &pricing.Estimate{}
	for _, meter := range []string{"text_in", "cache_read", "text_out"} {
		est.Quantities = append(est.Quantities, pricing.Quantity{Meter: meter, Quantity: big.NewRat(7, 1), From: pricing.FromRequest})
	}
	qs, missing, err := pricing.Settle(est, u, m)
	var got []string
	for _, q := range qs {
		got = append(got, q.Meter+"="+q.Quantity.RatString()+"@"+q.From.String())
	}
	sort.Strings(got)
	if err != nil || len(missing) != 0 || strings.Join(got, " ") != "cache_read=5@report text_in=7@request text_out=300@report" {
		t.Errorf("Settle: %v, missing %v, %v", got, missing, err)
	}
}

// A message_delta whose cache read is no count, after a message_start that stated it: the input stated
// apart from the cache counts stays as stated, decoded and forwarded, and is written back so, never with
// the old cache read in it.
func TestUnreadCacheReadKeepsInput(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	stream := []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-4-8\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":4,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":\"x\",\"output_tokens\":5}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	s := a.ReadStream(upstream(stream))
	var acc neutral.Accumulator
	for s.Next() {
		if err := acc.Add(s.Event()); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	r, _ := acc.Response()
	raw := a.ReadRaw(upstream(stream))
	for raw.Next() {
	}
	raw.Close()
	for what, u := range map[string]neutral.Usage{"decoded": *r.Usage, "forwarded": raw.Usage()} {
		if u.InputTokens != 10 || u.CacheReadTokens != 0 || u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) || u.OutputTokens != 5 {
			t.Errorf("%s: %+v", what, u)
		}
	}
	r.Parts = []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}
	w, _, err := a.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss("usage_unread"))
	if err != nil || !bytes.Contains(w, []byte(`"input_tokens":10`)) || bytes.Contains(w, []byte(`"input_tokens":14`)) {
		t.Errorf("written %s, %v", w, err)
	}
}
