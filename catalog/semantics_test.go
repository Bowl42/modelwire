package catalog

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// A small catalog exercising instants, named time windows with calendars, judged-at moments, list prices,
// per-site ids, services and offers without a catalog model. Its facts are made up; only the semantics are
// under test.
var semantics = fstest.MapFS{
	"pub/provider.json": {Data: []byte(`{
  "key": "pub", "display_name": "Pub", "url": "https://pub.example",
  "families": [{"key": "m", "display_name": "M"}],
  "sites": [
    {"key": "cn", "regions": ["r1"], "scopes": [{"key": "mainland", "regions": ["r1"]}],
     "endpoints": [{"key": "std", "base_url": "https://api.pub.example", "dialects": ["openai.chat_completions", "zhipu.tokenizer"],
                    "id_mapping": [{"pattern": "claude-opus*", "model": "m-pro"}, {"pattern": "claude*", "model": "m-flash"}]},
                   {"key": "coding", "base_url": "https://api.pub.example/coding", "dialects": ["openai.chat_completions"], "bills": "plan"},
                   {"key": "agent", "base_url": "https://api.pub.example/agent", "dialects": ["openai.chat_completions"]}],
     "plans": [{"key": "lite", "endpoints": ["coding", "agent"], "prices": [{"price": "40", "currency": "CNY", "period": "P1M"}]},
               {"key": "team", "endpoints": ["agent"], "prices": [{"price": "30", "currency": "CNY", "period": "P1M", "billed_every": "P1Y", "per_seat": true}]}],
     "key_kinds": [{"key": "payg", "billing": [{"bills": "balance"}]},
                   {"key": "plan", "billing": [{"endpoints": ["agent"], "bills": "plan"}, {"bills": "balance"}]}],
     "auth": [{"kind": "bearer"}]},
    {"key": "intl", "endpoints": [{"base_url": "https://api.pub.example/intl", "dialects": ["openai.chat_completions"]}],
     "auth": [{"kind": "bearer"}]}
  ],
  "time_windows": {
    "peak": {"time_zone": "Asia/Shanghai", "windows": [{"weekdays": [1, 2, 3, 4, 5], "hours": ["09:00-12:00"]}],
             "except_calendars": ["holidays"], "judged_at": "request_start"},
    "peak_listed": {"time_zone": "Asia/Shanghai", "windows": [{"weekdays": [1, 2, 3, 4, 5], "hours": ["09:00-12:00"]}],
                    "except_calendars": ["listed"], "judged_at": "request_completion"}
  },
  "calendars": [{"key": "holidays", "name": "Public holidays"}, {"key": "listed", "name": "Listed days", "dates": ["2026-11-16"]}],
  "services": [{"key": "tokenizer", "kind": "token_count", "dialect": "zhipu.tokenizer",
    "prices": [{"site": "cn", "currency": "CNY", "rules": [{"meter": "requests", "price": "5", "per": 1000}]}]}]
}`)},
	"pub/models/m-flash.json": {Data: []byte(`{
  "id": "m-flash", "family": "m", "display_name": "M Flash", "dialects": ["openai.chat_completions"],
  "sites": [{"site": "cn"}, {"site": "intl", "ids": [{"id": "m-flash-intl"}]}],
  "prices": [
    {"site": "cn", "currency": "CNY", "time_zone": "Asia/Shanghai", "rules": [
      {"meter": "text_in", "price": "2", "per": 1000000, "effective_until": "2026-12"},
      {"meter": "text_in", "price": "3", "per": 1000000, "effective_from": "2027-01"},
      {"meter": "text_out", "price": "8", "per": 1000000},
      {"meter": "text_out", "price": "16", "per": 1000000, "when": [{"attr": "time", "op": "within", "window": "peak"}]},
      {"meter": "cache_read", "price": "1", "per": 1000000},
      {"meter": "cache_read", "price": "4", "per": 1000000, "when": [{"attr": "time", "op": "within", "window": "peak_listed"}]}
    ]},
    {"site": "intl", "currency": "USD", "rules": [
      {"meter": "text_in", "price": "0.30", "list_price": "0.60", "per": 1000000, "effective_until": "2026-11-17T16:00:00Z"},
      {"meter": "text_in", "price": "0.60", "per": 1000000, "effective_from": "2026-11-17T16:00:00Z"}
    ]}
  ]
}`)},
	"pub/models/m-pro.json": {Data: []byte(`{"id": "m-pro", "family": "m", "display_name": "M Pro", "dialects": ["openai.chat_completions"],
  "migration": {"suggested": ["m-flash"], "automatic": [{"outcome": "undecided"}]}}`)},
	"plat/provider.json": {Data: []byte(`{"key": "plat", "display_name": "Plat", "url": "https://plat.example",
  "sites": [{"key": "plat", "endpoints": [{"base_url": "https://plat.example/v1", "dialects": ["openai.chat_completions"]}], "auth": [{"kind": "bearer"}]}]}`)},
	"plat/offers/pub/pub-m-flash.json": {Data: []byte(`{"model": {"publisher": "pub", "id": "m-flash"}, "operator": "pub",
  "ids": [{"id": "pub/m-flash"}], "dialects": ["openai.chat_completions"]}`)},
	"plat/offers/_/other-model.json": {Data: []byte(`{"display_name": "Other", "ids": [{"id": "other/model"}],
  "dialects": ["openai.chat_completions"], "text": {"context_window": 8192}}`)},
}

func TestSemantics(t *testing.T) {
	c, err := Load(semantics)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.Model("m-flash-intl")
	if !ok || m.ID != "m-flash" {
		t.Fatal("a site's own id names the model")
	}
	if ok, l := m.ServedOn("intl"); !ok || l == nil || l.IDs[0].ID != "m-flash-intl" {
		t.Fatalf("intl listing %v", l)
	}
	pro, _ := c.Model("m-pro")
	if ok, l := pro.ServedOn("cn"); !ok || l != nil || pro.Migration.Suggested[0] != "m-flash" || pro.Migration.Automatic[0].Outcome != "undecided" {
		t.Fatal("m-pro: every site, migration")
	}
	at := func(s string) time.Time {
		x, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	q := func(mm *Model, meter, site string, when, done time.Time) (string, []string) {
		t.Helper()
		qs, err := mm.Price(meter, Attrs{Strings: map[string]string{"site": site}, Time: when, Completed: done})
		if err != nil {
			t.Fatal(err)
		}
		if len(qs) != 1 {
			return "none", nil
		}
		return qs[0].Tiers[0].String(), qs[0].Assumes
	}
	for _, x := range []struct {
		meter, site, when, done, want, assumes string
	}{
		// a month runs through its last day, in the book's zone
		{"text_in", "cn", "2026-12-31T15:59:00Z", "", "2 per 1000000", ""},
		{"text_in", "cn", "2026-12-31T16:00:00Z", "", "3 per 1000000", ""},
		// a date-time end is exclusive
		{"text_in", "intl", "2026-11-17T15:59:59Z", "", "0.3 per 1000000", ""},
		{"text_in", "intl", "2026-11-17T16:00:00Z", "", "0.6 per 1000000", ""},
		// a calendar without dates: assumed not a holiday
		{"text_out", "cn", "2026-11-16T02:00:00Z", "", "16 per 1000000", "not a holidays day"},
		{"text_out", "cn", "2026-11-16T05:00:00Z", "", "8 per 1000000", ""},
		// judged at completion: unknown completion never holds; a listed day is excluded
		{"cache_read", "cn", "2026-11-17T02:00:00Z", "", "1 per 1000000", ""},
		{"cache_read", "cn", "2026-11-16T05:00:00Z", "2026-11-17T02:00:00Z", "4 per 1000000", ""},
		{"cache_read", "cn", "2026-11-16T02:00:00Z", "2026-11-16T02:00:00Z", "1 per 1000000", ""},
	} {
		var done time.Time
		if x.done != "" {
			done = at(x.done)
		}
		got, as := q(m, x.meter, x.site, at(x.when), done)
		if got != x.want || (x.assumes == "") != (len(as) == 0) || x.assumes != "" && as[0] != x.assumes {
			t.Errorf("%s %s at %s: %s %v, want %s %q", x.meter, x.site, x.when, got, as, x.want, x.assumes)
		}
	}
	qs, _ := m.Price("text_in", Attrs{Strings: map[string]string{"site": "intl"}, Time: at("2026-11-01T00:00:00Z")})
	if qs[0].Tiers[0].ListPrice != "0.60" {
		t.Fatalf("list price %+v", qs[0].Tiers[0])
	}

	p, _ := c.Provider("pub")
	s, ok := p.Service("tokenizer")
	if !ok {
		t.Fatal("no service")
	}
	if qs, err := s.Price("requests", Attrs{Strings: map[string]string{"site": "cn"}}); err != nil || quotes(qs) != "CNY 5 per 1000" {
		t.Fatalf("service price %v %v", quotes(qs), err)
	}
	cn, _ := p.Site("cn")
	if mp, ok := cn.Endpoints[0].MapID("claude-opus-9"); !ok || mp.Model != "m-pro" {
		t.Fatalf("id mapping %v", mp)
	}
	if mp, _ := cn.Endpoints[0].MapID("claude-haiku-9"); mp.Model != "m-flash" {
		t.Fatalf("id mapping %v", mp)
	}

	plat, _ := c.Provider("plat")
	if o, ok := plat.Offer("pub/m-flash"); !ok || o.Of != m || o.Operator != "pub" {
		t.Fatal("offer with operator")
	}
	o, ok := plat.Offer("other/model")
	if !ok || o.Of != nil || len(c.Offers(m)) != 1 {
		t.Fatal("offer without a model")
	}
	if v, err := o.Model(); err != nil || v.ID != "other/model" || *v.Text.ContextWindow != 8192 {
		t.Fatalf("view %v", err)
	}
}

func TestParseInstant(t *testing.T) {
	for _, x := range []struct {
		s, zone string
		end     bool
		want    string
	}{
		{"2026-09-10T04:00:00Z", "", false, "2026-09-10T04:00:00Z"},
		{"2026-11-24T14:00+08:00", "", true, "2026-11-24T06:00:00Z"},
		{"2026-09-10", "", false, "2026-09-10T00:00:00Z"},
		{"2026-09-10", "Asia/Shanghai", true, "2026-09-10T16:00:00Z"},
		{"2026-12", "", true, "2027-01-01T00:00:00Z"},
	} {
		got, err := ParseInstant(x.s, x.zone, x.end)
		if err != nil || got.UTC().Format(time.RFC3339) != x.want {
			t.Errorf("%s %s %v: %v %v, want %s", x.s, x.zone, x.end, got.UTC(), err, x.want)
		}
	}
}

func TestRegistryControlsAndAliases(t *testing.T) {
	f, ok := Vocabulary().Controls["anthropic_thinking"].Field("anthropic.messages", "budget")
	if !ok || f.Path != "thinking.budget_tokens" {
		t.Fatalf("anthropic budget field %v", f)
	}
	for name, ctl := range Vocabulary().Controls {
		for _, f := range ctl.Fields {
			if _, ok := Vocabulary().Dialects[f.Dialect]; !ok {
				t.Errorf("control %s: unknown dialect %s", name, f.Dialect)
			}
		}
	}
	th := &Thinking{Levels: []ThinkingLevel{{Name: "low", Aliases: []LevelAlias{{Word: "minimal", Dialects: []string{"openai.chat_completions"}}}}}}
	if l, ok := th.LevelFor("minimal", "openai.chat_completions", ""); !ok || l.Name != "low" {
		t.Fatal("alias on its dialect")
	}
	if _, ok := th.LevelFor("minimal", "anthropic.messages", ""); ok {
		t.Fatal("alias on another dialect")
	}
}

// Where a site bills a request from plans (an endpoint that bills every request so, or a key kind's billing
// there), Price names the plans instead of quoting a book.
func TestPlanBilling(t *testing.T) {
	c, err := Load(semantics)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := c.Model("m-flash")
	for _, v := range []struct {
		endpoint, keyKind, want string
	}{
		{"std", "", "CNY"},
		{"coding", "", "plans lite"},
		{"coding", "payg", "CNY"},
		{"agent", "", "CNY"},
		{"agent", "plan", "plans lite,team"},
		{"std", "plan", "CNY"},
	} {
		a := Attrs{Strings: map[string]string{"site": "cn", "endpoint": v.endpoint}, Time: time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)}
		if v.keyKind != "" {
			a.Strings["key_kind"] = v.keyKind
		}
		qs, err := m.Price("text_out", a)
		if err != nil || len(qs) != 1 {
			t.Fatalf("%s/%s: %v %v", v.endpoint, v.keyKind, qs, err)
		}
		got := qs[0].Currency
		if qs[0].Plans != nil {
			got = "plans " + strings.Join(qs[0].Plans, ",")
		}
		if got != v.want {
			t.Errorf("%s/%s: %s, want %s", v.endpoint, v.keyKind, got, v.want)
		}
	}
}
