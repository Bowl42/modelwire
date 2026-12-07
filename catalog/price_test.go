package catalog

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

// Test vectors for the reference price evaluation, from real catalog files.
func TestPriceVectors(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	attrs := func(kv ...any) Attrs {
		a := Attrs{Strings: map[string]string{}, Sets: map[string][]string{}, Numbers: map[string]*big.Rat{}}
		for i := 0; i < len(kv); i += 2 {
			switch v := kv[i+1].(type) {
			case string:
				a.Strings[kv[i].(string)] = v
			case int64:
				a.Numbers[kv[i].(string)] = big.NewRat(v, 1)
			}
		}
		return a
	}
	for _, v := range []struct {
		name, model, meter, at string // at: when the request is made (RFC 3339)
		a                      Attrs
		want                   string // tiers joined by "; ", or "none"
	}{
		{"plain rule", "claude-opus-5-5", "text_in", "2026-11-18T12:00:00Z", attrs(), "4 per 1000000"},
		{"most conditions wins", "claude-opus-5-5", "text_in", "2026-11-18T12:00:00Z", attrs("mode", "batch"), "2 per 1000000"},
		{"factor of the same request's price", "claude-opus-5-5", "cache_write_5m", "2026-11-18T12:00:00Z", attrs("mode", "batch"), "2.5 per 1000000"},
		{"adjustment after the factor", "claude-opus-5-5", "cache_write_5m", "2026-11-18T12:00:00Z", attrs("mode", "batch", "inference_geo", "us"), "2.75 per 1000000"},
		{"adjustment limited to meters", "claude-opus-5-5", "text_in", "2026-11-18T12:00:00Z", attrs("inference_geo", "us"), "4.4 per 1000000"},
		{"publisher price for a meter the model does not price", "claude-opus-5-5", "web_search", "2026-11-18T12:00:00Z", attrs(), "10 per 1000"},
		{"dated rule before its end", "gpt-6.2-sol", "text_in", "2027-02-28T23:30:00-08:00", attrs("mode", "ultrafast"), "6 per 1000000"},
		{"dated rule after the switch", "gpt-6.2-sol", "text_in", "2027-03-01T08:30:00Z", attrs("mode", "ultrafast", "input_tokens", int64(300000)), "24 per 1000000"},
		{"adjustments multiply", "gpt-6.2-sol", "text_in", "2026-11-18T12:00:00Z", attrs("mode", "completion_window_2h", "region", "eu"), "1.54 per 1000000"},
		{"long context", "gemini-3.1-pro-preview", "text_in", "2026-11-18T12:00:00Z", attrs("site", "api", "input_tokens", int64(250000)), "4 per 1000000"},
		{"meter list and billing tier", "gemini-3.8-flash", "audio_in", "2026-11-18T12:00:00Z", attrs("site", "api", "billing_tier", "free"), "0 per 1000000"},
		{"two adjustments on a long prompt", "grok-4.7", "text_in", "2026-11-18T12:00:00Z", attrs("mode", "priority", "region", "us", "input_tokens", int64(200001)), "8.8 per 1000000"},
		{"a boundary the sources leave open", "grok-4.7", "text_in", "2026-11-18T12:00:00Z", attrs("input_tokens", int64(200000)), "undecided"},
		{"units of another meter", "gpt-4o-mini", "web_search_content", "2026-11-18T12:00:00Z", attrs(), "none"},
		{"unknown meter is unpriced", "grok-4.7", "image_out", "2026-11-18T12:00:00Z", attrs(), "none"},
	} {
		m, ok := c.Model(v.model)
		if !ok {
			t.Fatalf("%s: no model %s", v.name, v.model)
		}
		at, err := time.Parse(time.RFC3339, v.at)
		if err != nil {
			t.Fatal(err)
		}
		v.a.Time = at
		qs, err := m.Price(v.meter, v.a)
		if err != nil {
			t.Errorf("%s: %v", v.name, err)
			continue
		}
		got := quotes(qs)
		if got != v.want {
			t.Errorf("%s: %s %s = %q, want %q", v.name, v.model, v.meter, got, v.want)
		}
	}
}

// A condition comparing two request quantities (attr_value): Kling 4.0 bills an input video no longer than
// the output as output seconds x 2, a longer one as input plus output seconds; either quantity missing, the
// condition does not hold.
func TestPriceAttrValue(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	m, _ := c.Model("kling-4.0")
	at := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	price := func(meter string, n map[string]*big.Rat) string {
		a := Attrs{Strings: map[string]string{"site": "intl", "parameters.resolution": "720p"}, Numbers: n,
			Sets: map[string][]string{"input_modalities": {"text", "video"}}, Time: at}
		qs, err := m.Price(meter, a)
		if err != nil {
			t.Fatal(err)
		}
		return quotes(qs)
	}
	for _, v := range []struct {
		meter, want string
		nums        map[string]*big.Rat
	}{
		{"video_out_seconds", "0.188 per 1", nums("input_video_seconds", "5", "output_video_seconds", "10")},
		{"video_in_seconds", "unpriced", nums("input_video_seconds", "10", "output_video_seconds", "10")}, // the page bills output x 2 only
		{"video_out_seconds", "0.094 per 1", nums("input_video_seconds", "12", "output_video_seconds", "10")},
		{"video_in_seconds", "0.094 per 1", nums("input_video_seconds", "12", "output_video_seconds", "10")},
		{"video_out_seconds", "none", nums("input_video_seconds", "12")},
	} {
		if got := price(v.meter, v.nums); got != v.want {
			t.Errorf("%s %v = %q, want %q", v.meter, v.nums, got, v.want)
		}
	}
	if (Condition{Attr: "a", Op: "<=", AttrValue: "b"}).Holds(Attrs{Numbers: nums("a", "1")}) {
		t.Error("held without the other attribute")
	}
}

func TestPriceOfUnits(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	m, _ := c.Model("gpt-4o-mini")
	a := Attrs{Strings: map[string]string{}, Numbers: map[string]*big.Rat{}, Sets: map[string][]string{"tool_types": {"web_search"}},
		Time: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}
	qs, err := m.Price("web_search_content", a)
	if err != nil || quotes(qs) != "0.0012 per 1" {
		t.Fatalf("%v %v", qs, err)
	}
}

// quotes renders USD quotes as their tiers joined by "; ", another currency with its code first, or "none".
func quotes(qs []Quote) string {
	if len(qs) == 0 {
		return "none"
	}
	var out []string
	for _, q := range qs {
		if len(q.Undecided) > 0 {
			out = append(out, "undecided")
			continue
		}
		var s []string
		for _, x := range q.Tiers {
			s = append(s, x.String())
		}
		r := strings.Join(s, "; ")
		if q.Currency != "USD" {
			r = q.Currency + " " + r
		}
		out = append(out, r)
	}
	return strings.Join(out, " | ")
}

// An offer's view is priced by the platform's books: the region and the inference profile choose the rule.
func TestOfferPrice(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := c.Provider("amazon")
	if !ok {
		t.Fatal("no amazon")
	}
	o, ok := p.Offer("global.anthropic.claude-opus-5-5")
	if !ok {
		t.Fatal("no offer for global.anthropic.claude-opus-5-5")
	}
	v, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	attrs := func(region, geo string) Attrs {
		return Attrs{Strings: map[string]string{"region": region, "inference_geo": geo},
			Time: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}
	}
	for _, x := range []struct {
		region, geo, meter, want string
	}{
		{"us-east-1", "global", "text_in", "4 per 1000000"},
		{"us-east-1", "us", "text_in", "4.4 per 1000000"},
		{"us-gov-west-1", "in_region", "text_out", "24 per 1000000"},
		{"af-south-1", "in_region", "text_in", "none"},
		{"us-east-1", "global", "web_search", "none"},
	} {
		qs, err := v.Price(x.meter, attrs(x.region, x.geo))
		if err != nil {
			t.Fatal(err)
		}
		if got := quotes(qs); got != x.want {
			t.Errorf("%s %s %s = %q, want %q", x.region, x.geo, x.meter, got, x.want)
		}
	}
}

func TestTimeWindows(t *testing.T) {
	var c Condition
	if err := json.Unmarshal([]byte(`{"attr":"time","op":"within","time":{"time_zone":"Asia/Shanghai","windows":[{"weekdays":[1,2,3,4,5],"hours":["09:00-12:00","14:00-18:00"]}]}}`), &c); err != nil {
		t.Fatal(err)
	}
	at := func(s string) Attrs {
		tm, _ := time.Parse(time.RFC3339, s)
		return Attrs{Time: tm}
	}
	for s, want := range map[string]bool{
		"2026-11-16T01:30:00Z": true,  // Monday 09:30 in Shanghai
		"2026-11-16T04:30:00Z": false, // Monday 12:30
		"2026-11-16T09:59:00Z": true,  // Monday 17:59
		"2026-11-16T10:00:00Z": false, // Monday 18:00, end exclusive
		"2026-11-21T02:00:00Z": false, // Saturday
	} {
		if got := c.Holds(at(s)); got != want {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
	}
	if c.Holds(Attrs{}) {
		t.Error("no time: never holds")
	}
}

// A book's discount takes its fraction off every price, after adjustments.
func TestBookDiscount(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	o, err := c.ParseOffer(&Provider{Key: "router"}, []byte(`{"ids":[{"id":"x/y"}],"display_name":"Y","dialects":["openai.chat_completions"],
		"prices":[{"currency":"USD","discount":"0.25","rules":[{"meter":"text_in","price":"0.000002","per":1}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	v, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	qs, err := v.Price("text_in", Attrs{})
	if err != nil || quotes(qs) != "0.0000015 per 1" {
		t.Fatalf("%v %v", quotes(qs), err)
	}
}

// A table row keyed null is the row for every other value; a row keyed by a time window wins inside it.
func TestTableNullAndWithinKeys(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	o, err := c.ParseOffer(&Provider{Key: "x"}, []byte(`{"ids":[{"id":"x/y"}],"display_name":"Y","dialects":["openai.chat_completions"],
		"prices":[{"currency":"USD","tables":[{"keys":["time"],"columns":[{"meter":"text_in","per":1000000}],"rows":[
		{"time":{"op":"within","time":{"time_zone":"UTC","windows":[{"weekdays":[1,2,3,4,5],"hours":["01:00-04:00"]}]}},"cells":["2"]},
		{"time":null,"cells":["1"]}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	v, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	for at, want := range map[string]string{"2026-11-16T02:00:00Z": "2 per 1000000", "2026-11-16T05:00:00Z": "1 per 1000000"} {
		tm, _ := time.Parse(time.RFC3339, at)
		qs, err := v.Price("text_in", Attrs{Time: tm})
		if err != nil || quotes(qs) != want {
			t.Errorf("%s: %s %v, want %s", at, quotes(qs), err, want)
		}
	}
}

// nums are number attributes from name, value pairs, values as JSON numbers.
func nums(kv ...string) map[string]*big.Rat {
	out := map[string]*big.Rat{}
	for i := 0; i < len(kv); i += 2 {
		r, ok := ParseNumber(kv[i+1])
		if !ok {
			panic(kv[i+1])
		}
		out[kv[i]] = r
	}
	return out
}
