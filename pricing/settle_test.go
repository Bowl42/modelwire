package pricing

import (
	"errors"
	"math/big"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// settled renders Settle's result as "meter=quantity@from" for quantities and "meter!reason" for missing
// ones, sorted.
func settled(qs []Quantity, ms []MissingQuantity) string {
	var s []string
	for _, q := range qs {
		s = append(s, q.Meter+"="+Format(q.Quantity)+"@"+q.From.String())
	}
	for _, m := range ms {
		x := m.Meter + "!" + string(m.Reason)
		if m.Component != "" {
			x += ":" + m.Component
		}
		if len(m.Unread) > 0 {
			x += "(" + strings.Join(m.Unread, ",") + ")"
		}
		s = append(s, x)
	}
	sort.Strings(s)
	return strings.Join(s, " ")
}

// est is an estimate of 7 of each meter named, and Missing for each meter named with a leading "!".
func est(meters ...string) *Estimate {
	e := &Estimate{}
	for _, m := range meters {
		if x, ok := strings.CutPrefix(m, "!"); ok {
			e.Missing = append(e.Missing, MissingQuantity{Meter: x, Reason: ReasonUnstatedCounting})
			continue
		}
		e.Quantities = append(e.Quantities, Quantity{Meter: m, Quantity: big.NewRat(7, 1), Basis: BasisMeasured, From: FromRequest})
	}
	return e
}

// Criterion 4: which meters a usage reports, row by row of Settle's table. Every row settles an estimate
// of 7 of each meter it names: a meter the usage reports keeps the usage's figure (a reported zero leaves
// no quantity), any other keeps the estimate's.
func TestSettleReportedFields(t *testing.T) {
	oneLifetime := &catalog.Model{Cache: &catalog.Cache{Lifetimes: []catalog.CacheLifetime{{Name: "5m"}}}}
	inputFamily := []string{"text_in", "image_in", "audio_in", "video_in", "document_in", "cache_read", "cache_read_image",
		"cache_read_audio", "cache_read_video", "cache_write", "cache_write_5m", "cache_write_1h"}
	outputFamily := []string{"text_out", "reasoning_out", "image_out", "audio_out", "video_out"}
	for _, c := range []struct {
		name   string
		u      neutral.Usage
		m      *catalog.Model
		meters []string
		want   string
	}{
		{"input total reported, no breakdown: the whole input family is reported",
			neutral.Usage{InputTokens: 100, Reported: neutral.UsageInputTokens}, nil, inputFamily, "text_in=100@report"},
		{"input total reported as zero: a report of zero",
			neutral.Usage{Reported: neutral.UsageInputTokens}, nil, inputFamily, ""},
		{"a non-zero input total is stated without its bit",
			neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 100}, nil, []string{"text_in", "image_in"}, "text_in=100@report"},
		{"input total with a breakdown, by the remainder rules",
			neutral.Usage{InputTokens: 100, CacheReadTokens: 30, InputByModality: map[string]int{"image": 40},
				CacheReadByModality: map[string]int{"image": 10}, Reported: neutral.UsageInputTokens | neutral.UsageCacheReadTokens}, nil,
			inputFamily, "cache_read=20@report cache_read_image=10@report image_in=30@report text_in=40@report"},
		{"input total not reported: nothing of the input family",
			neutral.Usage{}, nil, inputFamily,
			"audio_in=7@request cache_read=7@request cache_read_audio=7@request cache_read_image=7@request cache_read_video=7@request " +
				"cache_write=7@request cache_write_1h=7@request cache_write_5m=7@request document_in=7@request image_in=7@request " +
				"text_in=7@request video_in=7@request"},
		{"a modality key on its own, without the total; a present zero is a report",
			neutral.Usage{InputByModality: map[string]int{"audio": 0, "image": 12}}, nil, []string{"text_in", "audio_in", "image_in", "video_in"},
			"image_in=12@report text_in=7@request video_in=7@request"},
		{"cache reads on their own",
			neutral.Usage{Reported: neutral.UsageCacheReadTokens}, nil, []string{"text_in", "cache_read", "cache_read_image"},
			"cache_read_image=7@request text_in=7@request"},
		{"a cache read modality key on its own",
			neutral.Usage{Reported: neutral.UsageCacheReadTokens, CacheReadTokens: 5, CacheReadByModality: map[string]int{"audio": 5}}, nil, []string{"cache_read", "cache_read_audio", "cache_read_image"},
			"cache_read_audio=5@report cache_read_image=7@request"},
		{"a cache write lifetime key on its own",
			neutral.Usage{CacheWriteTokens: map[string]int{"1h": 0}}, nil, []string{"cache_write_1h", "cache_write_5m", "cache_write"},
			"cache_write=7@request cache_write_5m=7@request"},
		{"a cache write of no lifetime on a model of one",
			neutral.Usage{CacheWriteTokens: map[string]int{"": 9}}, oneLifetime, []string{"cache_write_5m", "cache_write", "cache_write_1h"},
			"cache_write_1h=7@request cache_write_5m=9@report"},
		{"a cache write of no lifetime on a model of several",
			neutral.Usage{CacheWriteTokens: map[string]int{"": 9}}, nil, []string{"cache_write_5m", "cache_write"},
			"cache_write=9@report cache_write_5m=7@request"},
		{"output total reported, no breakdown: the whole output family is reported",
			neutral.Usage{OutputTokens: 50, Reported: neutral.UsageOutputTokens}, nil, outputFamily, "text_out=50@report"},
		{"output total not reported",
			neutral.Usage{}, nil, outputFamily,
			"audio_out=7@request image_out=7@request reasoning_out=7@request text_out=7@request video_out=7@request"},
		{"reasoning on its own",
			neutral.Usage{ReasoningTokens: 20, Reported: neutral.UsageReasoningTokens}, nil, []string{"text_out", "reasoning_out"},
			"reasoning_out=20@report text_out=7@request"},
		{"an output modality key on its own",
			neutral.Usage{OutputByModality: map[string]int{"audio": 300}}, nil, []string{"text_out", "audio_out", "image_out"},
			"audio_out=300@report image_out=7@request text_out=7@request"},
		{"tool uses by key; a present 0 is a reported zero",
			neutral.Usage{ToolUses: map[string]int{"web_search": 0, "web_fetch": 2}}, nil, []string{"web_search", "web_fetch", "google_search_queries"},
			"google_search_queries=7@request web_fetch=2@report web_search=0@report"},
		{"units by key; a present \"0\" is a reported zero",
			neutral.Usage{Units: map[string]neutral.Decimal{"text_in_characters": "0", "audio_out_duration": "3.25"}}, nil,
			[]string{"text_in_characters", "audio_out_duration", "audio_in_duration"},
			"audio_in_duration=7@request audio_out_duration=3.25@report text_in_characters=0@report"},
		{"an estimate's missing meter, unreported, stays missing; reported, it is settled",
			neutral.Usage{Units: map[string]neutral.Decimal{"audio_out_duration": "2"}}, nil,
			[]string{"!text_in_characters", "!audio_out_duration"}, "audio_out_duration=2@report text_in_characters!unstated_counting"},
	} {
		qs, ms, err := Settle(est(c.meters...), c.u, c.m)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := settled(qs, ms); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// An explicit zero replaces the estimate, and stays as a quantity of zero (a per-use minimum still prices
// it); an absent meter keeps the estimate.
func TestSettleExplicitZero(t *testing.T) {
	e := est("text_in_characters")
	qs, _, err := Settle(e, neutral.Usage{Units: map[string]neutral.Decimal{"text_in_characters": "0"}}, nil)
	if err != nil || settled(qs, nil) != "text_in_characters=0@report" {
		t.Errorf("reported zero: %v %v", settled(qs, nil), err)
	}
	qs, _, err = Settle(e, neutral.Usage{}, nil)
	if err != nil || settled(qs, nil) != "text_in_characters=7@request" {
		t.Errorf("absent: %v %v", settled(qs, nil), err)
	}
	// and with no estimate, the usage alone
	qs, ms, err := Settle(nil, neutral.Usage{InputTokens: 3, Reported: neutral.UsageInputTokens}, nil)
	if err != nil || settled(qs, ms) != "text_in=3@report" {
		t.Errorf("no estimate: %v %v", settled(qs, ms), err)
	}
}

// Cumulative reports of one call (an Anthropic-shaped stream: input in message_start, output in the last
// message_delta) merge to the union of what they reported.
func TestSettleMergedReports(t *testing.T) {
	start := &neutral.Usage{InputTokens: 1200, CacheReadTokens: 0, Reported: neutral.UsageInputTokens | neutral.UsageCacheReadTokens}
	last := &neutral.Usage{OutputTokens: 300, Reported: neutral.UsageOutputTokens}
	e := est("text_in", "cache_read", "text_out")
	qs, _, err := Settle(e, *last, nil)
	if err != nil || settled(qs, nil) != "cache_read=7@request text_in=7@request text_out=300@report" {
		t.Errorf("the last report alone: %s %v", settled(qs, nil), err)
	}
	qs, _, err = Settle(e, *neutral.Merge(start, last), nil)
	if err != nil || settled(qs, nil) != "text_in=1200@report text_out=300@report" {
		t.Errorf("merged: %s %v", settled(qs, nil), err)
	}
}

// Calls summed independently report only what every call reported, and are refused; each call settles on
// its own and the calls Combine.
func TestSettleSummedCalls(t *testing.T) {
	a := &neutral.Usage{InputTokens: 10, Reported: neutral.UsageInputTokens}
	b := &neutral.Usage{OutputTokens: 4, Reported: neutral.UsageOutputTokens}
	sum := neutral.Sum(a, b)
	if sum.Reported != 0 || sum.Calls != 2 {
		t.Fatalf("Sum: Reported %b, Calls %d", sum.Reported, sum.Calls)
	}
	e := est("text_in", "text_out")
	if _, _, err := Settle(e, *sum, nil); !errors.Is(err, ErrSummedUsage) {
		t.Fatalf("Settle of a sum: %v", err)
	}
	qa, _, err := Settle(e, *a, nil)
	if err != nil {
		t.Fatal(err)
	}
	qb, _, err := Settle(e, *b, nil)
	if err != nil {
		t.Fatal(err)
	}
	qs, err := Combine(qa, qb)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, q := range qs {
		x := q.Meter + "=" + Format(q.Quantity) + "@" + q.From.String() + ":"
		for _, p := range q.Parts {
			x += " " + Format(p.Quantity) + "@" + p.From.String()
		}
		got = append(got, x)
	}
	if s := strings.Join(got, "; "); s != "text_in=17@mixed: 10@report 7@request; text_out=11@mixed: 7@request 4@report" {
		t.Errorf("combined: %s", s)
	}
}

// DurationFromResponse: the response's stated length fills a duration meter the usage does not report,
// measured; it never overrides a report, and only a profile that says so takes it.
func TestSettleDurationFromResponse(t *testing.T) {
	resp := &neutral.TranscriptionResponse{Seconds: seconds("12.5")}
	on := WithProfile(Profile{DurationFromResponse: true})
	qs, _, err := Settle(nil, neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 10}, nil, on, WithResponse(resp))
	if err != nil || len(qs) != 2 || qs[1].Meter != "audio_in_duration" || qs[1].Basis != BasisMeasured ||
		qs[1].From != FromResponseLength || Format(qs[1].Quantity) != "12.5" {
		t.Errorf("filled: %+v %v", qs, err)
	}
	qs, _, err = Settle(nil, neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 10}, nil, WithResponse(resp))
	if err != nil || len(qs) != 1 {
		t.Errorf("default profile took the response's length: %+v %v", qs, err)
	}
	qs, _, err = Settle(nil, neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": "13"}}, nil, on, WithResponse(resp))
	if err != nil || settled(qs, nil) != "audio_in_duration=13@report" {
		t.Errorf("reported: %s %v", settled(qs, nil), err)
	}
	// over an estimate of the meter
	qs, ms, err := Settle(est("!audio_out_duration"), neutral.Usage{}, nil, on, WithResponse(&neutral.SpeechResponse{Seconds: seconds("2")}))
	if err != nil || settled(qs, ms) != "audio_out_duration=2@response_length" {
		t.Errorf("speech: %s %v", settled(qs, ms), err)
	}
	if _, _, err := Settle(nil, neutral.Usage{}, nil, on, WithResponse(&neutral.EmbeddingResponse{})); err == nil {
		t.Error("an embedding response read without error")
	}
	if _, _, err := Settle(nil, neutral.Usage{}, nil, on, WithResponse(&neutral.SpeechResponse{Seconds: seconds("-1")})); err == nil {
		t.Error("a negative length read without error")
	}
}
