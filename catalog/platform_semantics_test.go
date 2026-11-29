package catalog

import (
	"math/big"
	"testing"
	"testing/fstest"
	"time"
)

// A made-up catalog for migration steps, parameter defaults, two-sided row keys, per-site apis blocks, an
// offer's capability on one endpoint, keyword classes, credit-denominated books and the helpers beside them.
var platformFS = fstest.MapFS{
	"registry.json": {Data: []byte(`{"keyword_classes": {"array_validation": {"description": "arrays",
  "members": ["maxItems", "minItems", "uniqueItems", "maxContains", "minContains"]}}}`)},
	"pub/provider.json": {Data: []byte(`{"key": "pub", "display_name": "Pub", "url": "https://pub.example",
  "families": [{"key": "m", "display_name": "M"}],
  "sites": [{"key": "cn", "deployment_ids": [{"pattern": "^ep-"}],
    "endpoints": [{"key": "std", "base_url": "https://api.pub.example", "dialects": ["openai.chat_completions", "openai.responses"]}],
    "auth": [{"kind": "bearer"}]}],
  "packs": [{"key": "video", "kind": "pack", "price": "200", "currency": "CNY", "draw": [
    {"ratio": "1:1.6667"}, {"when": [{"attr": "request", "op": "has", "string": "video_input"}], "ratio": "1:1"}]}]}`)},
	"pub/models/m-1.json": {Data: []byte(`{"id": "m-1", "family": "m", "display_name": "M 1",
  "dialects": ["openai.chat_completions", "openai.responses"],
  "migration": {"suggested": ["m-2"], "automatic": [{"outcome": "shut_down"},
    {"when": [{"attr": "request", "op": "has", "string": "deployment_id"}], "to": "m-2"}]},
  "parameters": [{"name": "mode", "values": ["single", "layer"], "default": "single"},
                 {"name": "size", "values": ["1K", "2K", "auto"], "default": "2K",
                  "defaults": [{"when": [{"attr": "parameters.mode", "op": "is", "string": "layer"}], "value": "auto"}]}],
  "structured_output": {"formats": ["json_schema"]},
  "constraints": [
    {"target": "structured_output.keyword_classes.array_validation", "effect": "unavailable"},
    {"target": "structured_output.keywords.minItems", "effect": "range", "min": "0", "max": "1"}],
  "cache": {"modes": ["automatic", "explicit"], "min_tokens": 1024,
    "by_mode": [{"mode": "explicit", "variant": "prefix", "min_tokens": 256}, {"mode": "explicit", "variant": "session", "no_minimum": true}]},
  "video": {"output_tokens_rule": {"pixels_per_token": 1024, "seconds": ["input_video", "output_video"], "rounding": "floor"}},
  "sites": [{"site": "cn", "apis": [{"dialect": "openai.responses", "tools": {"function": false}}]}],
  "tools": {"function": true},
  "prices": [{"currency": "CNY", "tables": [{"keys": ["output_pixels", "parameters.mode"],
    "columns": [{"meter": "image_count", "per": 1}],
    "rows": [
      {"output_pixels": [{"op": ">=", "number": "921600"}, {"op": "<=", "number": "2601123.84"}], "parameters.mode": "single", "cells": ["0.2"]},
      {"output_pixels": {"op": ">", "number": "2601123.84"}, "parameters.mode": "single", "cells": ["0.3"]},
      {"output_pixels": null, "parameters.mode": "layer", "cells": ["0.5"]}]}]},
    {"currency": "USD", "unit_value": {"unit": "credit", "price": "0.07"}, "rules": [{"meter": "image_count", "price": "10", "per": 1}]}]}`)},
	"pub/models/m-2.json": {Data: []byte(`{"id": "m-2", "family": "m", "display_name": "M 2", "dialects": ["openai.chat_completions"]}`)},
	"plat/provider.json": {Data: []byte(`{"key": "plat", "display_name": "Plat", "url": "https://plat.example",
  "sites": [{"key": "plat", "endpoints": [
    {"key": "runtime", "base_url": "https://runtime.plat.example", "dialects": ["openai.chat_completions"]},
    {"key": "mantle", "base_url": "https://mantle.plat.example", "dialects": ["openai.chat_completions"]}],
    "auth": [{"kind": "bearer"}]}]}`)},
	"plat/offers/pub/m-1.json": {Data: []byte(`{"model": {"publisher": "pub", "id": "m-1"}, "ids": [{"id": "pub.m-1"}],
  "dialects": ["openai.chat_completions"], "conversation": {"compaction": false},
  "sites": [{"site": "plat", "endpoints": ["runtime"], "conversation": {"compaction": true}}]}`)},
}

func TestPlatformSemantics(t *testing.T) {
	c, err := Load(platformFS)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := c.Model("m-1")
	attrs := func(s map[string]string, sets map[string][]string, n map[string]*big.Rat) Attrs {
		if s == nil {
			s = map[string]string{}
		}
		return Attrs{Strings: s, Sets: sets, Numbers: n, Time: time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)}
	}

	// migration: the most specific step that holds
	if s, ok := m.Migration.Step(attrs(nil, map[string][]string{"request": {"deployment_id"}}, nil)); !ok || s.To != "m-2" {
		t.Errorf("deployment step %+v", s)
	}
	if s, ok := m.Migration.Step(attrs(nil, nil, nil)); !ok || s.Outcome != "shut_down" {
		t.Errorf("model id step %+v", s)
	}

	// parameter defaults: an omitted field has its documented default, conditional defaults included
	a := m.WithParameterDefaults(attrs(nil, nil, nil))
	if a.Strings["parameters.mode"] != "single" || a.Strings["parameters.size"] != "2K" {
		t.Errorf("defaults %v", a.Strings)
	}
	a = m.WithParameterDefaults(attrs(map[string]string{"parameters.mode": "layer"}, nil, nil))
	if a.Strings["parameters.size"] != "auto" {
		t.Errorf("conditional default %v", a.Strings)
	}

	// a two-sided row key; the omitted mode prices as its default
	price := func(px string, mode string) string {
		s := map[string]string{}
		if mode != "" {
			s["parameters.mode"] = mode
		}
		q, err := m.Price("image_count", attrs(s, nil, nums("output_pixels", px)))
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range q {
			if x.Currency == "CNY" {
				return x.Tiers[0].String()
			}
		}
		return "none"
	}
	for _, tc := range []struct {
		px   string
		mode string
		want string
	}{{"921600", "", "0.2 per 1"}, {"2601123.84", "", "0.2 per 1"}, {"2601124", "", "0.3 per 1"}, {"900000", "", "none"}, {"900000", "layer", "0.5 per 1"}} {
		if got := price(tc.px, tc.mode); got != tc.want {
			t.Errorf("%v %q: %s, want %s", tc.px, tc.mode, got, tc.want)
		}
	}
	// a credit-denominated book: 10 credits at 0.07
	q, _ := m.Price("image_count", attrs(nil, nil, nums("output_pixels", "1")))
	if len(q) != 1 || q[0].Currency != "USD" || q[0].Tiers[0].String() != "0.7 per 1" {
		t.Errorf("credits %+v", q)
	}

	// keyword classes: a keyword's own constraint wins over its class's
	if cs := Vocabulary().KeywordConstraints(m, "minItems", attrs(nil, nil, nil)); len(cs) != 1 || cs[0].Effect != "range" {
		t.Errorf("minItems %+v", cs)
	}
	if cs := Vocabulary().KeywordConstraints(m, "uniqueItems", attrs(nil, nil, nil)); len(cs) != 1 || cs[0].Effect != "unavailable" {
		t.Errorf("uniqueItems %+v", cs)
	}
	if cs := Vocabulary().KeywordConstraints(m, "contains", attrs(nil, nil, nil)); len(cs) != 0 {
		t.Errorf("contains is no member of array_validation: %+v", cs)
	}

	// a site listing's apis block merges last on that dialect's view
	r, err := m.For("openai.responses")
	if err != nil {
		t.Fatal(err)
	}
	if r, err = r.At(Location{Site: "cn"}); err != nil || *r.Tools.Function {
		t.Errorf("responses on cn: %v %v", err, r.Tools)
	}
	ch, _ := m.For("openai.chat_completions")
	if ch, _ = ch.At(Location{Site: "cn"}); !*ch.Tools.Function {
		t.Error("chat on cn lost function tools")
	}

	// an offer's capability on one endpoint only
	o, _ := c.Providers["plat"].Offer("pub.m-1")
	v, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	rt, _ := v.At(Location{Site: "plat", Endpoint: "runtime"})
	mt, _ := v.At(Location{Site: "plat", Endpoint: "mantle"})
	if !*rt.Conversation.Compaction || *mt.Conversation.Compaction {
		t.Errorf("compaction runtime %v mantle %v", *rt.Conversation.Compaction, *mt.Conversation.Compaction)
	}

	// helpers
	if n, ok := m.Cache.MinTokensFor("explicit", "prefix"); !ok || n != 256 {
		t.Errorf("prefix minimum %d", n)
	}
	if n, ok := m.Cache.MinTokensFor("explicit", "session"); !ok || n != 0 {
		t.Errorf("session minimum %d", n)
	}
	if n, ok := m.Cache.MinTokensFor("automatic", ""); !ok || n != 1024 {
		t.Errorf("automatic minimum %d", n)
	}
	// (2 s input + 5 s output) x 1280 x 720 x 24 fps / 1024
	if n, ok := m.Video.OutputTokensRule.Tokens([][3]int{{1280, 720, 24 * 7}}); !ok || n != 151200 {
		t.Errorf("video tokens %d", n)
	}
	pk := c.Providers["pub"].Packs[0]
	if r, _ := pk.DrawRatio(attrs(nil, map[string][]string{"request": {"video_input"}}, nil)); r != "1:1" {
		t.Errorf("draw %s", r)
	}
	if r, _ := pk.DrawRatio(attrs(nil, nil, nil)); r != "1:1.6667" {
		t.Errorf("draw %s", r)
	}
}
