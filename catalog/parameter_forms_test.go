package catalog

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"testing"
)

// A parameter's exclusive forms, a parameter with only a default, a cell dated apart from its table, and the
// registry's media roles beside the neutral package's.
func TestParameterForms(t *testing.T) {
	var m Model
	if err := json.Unmarshal([]byte(`{"id": "img", "parameters": [
  {"name": "size", "default": "2K", "forms": [
    {"values": ["1K", "2K", "auto"], "when": [{"attr": "parameters.mode", "op": "is", "string": "layer"}]},
    {"dimensions": {"min_pixels": 921600, "max_pixels": 16777216, "aspect_min": "1:16", "aspect_max": "16:1"}}],
   "source": {"ref": "size"}},
  {"name": "preprocess", "dialect": "ark.files", "default": "on"}],
  "video": {"output_modes": [{"input_type": "video", "operation": "edit", "follows_input": ["duration"],
    "follows_input_tolerance": {"duration": {"below": "0.4"}}}]}}`), &m); err != nil {
		t.Fatal(err)
	}
	p, ok := m.Parameter("size")
	if !ok || len(p.Forms) != 2 || p.Forms[1].Dimensions == nil || *p.Forms[1].Dimensions.MaxPixels != 16777216 || p.Source == nil {
		t.Fatalf("size: %+v", p)
	}
	if p, ok := m.Parameter("preprocess"); !ok || p.Default != "on" {
		t.Fatalf("preprocess: %+v", p)
	}
	if tol := m.Video.OutputModes[0].FollowsInputTolerance["duration"]; tol.Below != "0.4" || tol.Above != "" {
		t.Fatalf("tolerance: %+v", tol)
	}

	var b PriceBook
	if err := json.Unmarshal([]byte(`{"currency": "CNY", "tables": [{"keys": ["region"], "effective_from": "2026-01-01",
  "columns": [{"meter": "image_count", "per": 1}],
  "rows": [{"region": "cn-beijing", "cells": [{"price": "0", "promotional": true, "effective_until": "2026-12-31"}]},
           {"region": "cn-shanghai", "cells": [{"minimum_unknown": true, "minimum_varies_by": ["output_resolution"], "price": "0.2"}]}]}]}`), &b); err != nil {
		t.Fatal(err)
	}
	rs, err := b.Expanded()
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].EffectiveFrom != "2026-01-01" || rs[0].EffectiveUntil != "2026-12-31" || !rs[0].Promotional {
		t.Errorf("dated cell: %+v", rs[0])
	}
	if !rs[1].MinimumUnknown || len(rs[1].MinimumVariesBy) != 1 || rs[1].EffectiveUntil != "" {
		t.Errorf("minimum cell: %+v", rs[1])
	}
}

// Every registry media role is a neutral.MediaRole constant and back (unspecified is the codecs' own: no
// catalog fact names it).
func TestMediaRolesAreNeutral(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "../neutral/media.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var neutral []string
	ast.Inspect(f, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok {
			if id, ok := vs.Type.(*ast.Ident); ok && id.Name == "MediaRole" {
				for _, v := range vs.Values {
					if s, err := strconv.Unquote(v.(*ast.BasicLit).Value); err == nil && s != "unspecified" {
						neutral = append(neutral, s)
					}
				}
			}
		}
		return true
	})
	var reg []string
	for k := range Vocabulary().MediaRoles {
		reg = append(reg, k)
	}
	sort.Strings(neutral)
	sort.Strings(reg)
	if len(neutral) == 0 || !equalStrings(neutral, reg) {
		t.Errorf("registry media_roles %v, neutral MediaRole %v", reg, neutral)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
