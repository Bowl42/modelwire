package models

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// The samples are the API reference's examples of List Models and Get a Model, as given.
func TestRoundTrip(t *testing.T) {
	for _, f := range []string{"list.json", "get.json"} {
		body, err := os.ReadFile("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		l, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		lost := &wire.Diagnosis{}
		w, err := codec{}.EncodeResponse(l, wire.ResponseOptions{Diag: lost})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, f, body, w.Body)
		if len(lost.Issues) > 0 {
			t.Errorf("%s: lost %v", f, lost.Issues)
		}
	}
	body, _ := os.ReadFile("testdata/list.json")
	l, _ := codec{}.DecodeResponse(wire.JSONResponse(body))
	m := l.Models[0]
	if !l.HasMore || l.First != "first_id" || l.Last != "last_id" || m.ID != "claude-opus-5-5" || m.DisplayName != "Claude Opus 5.5" ||
		m.Created != 1789948800 || m.Line != "opus" || m.Lifecycle != "active" || m.InputTokenLimit == nil ||
		m.RetiresAt != "2019-12-27T18:11:19.117Z" || m.Extra.Of(Name)["capabilities"] == nil {
		t.Errorf("decoded %+v", l)
	}
	if _, kept := m.Extra.Of(Name)["created_at"]; kept {
		t.Error("created_at came back from seconds; it should not be kept")
	}
}

func TestRequests(t *testing.T) {
	limit := 5
	r := &neutral.ModelsRequest{Page: &neutral.Page{Limit: &limit, After: "x", Order: "asc"}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if w.Path != "v1/models?after_id=x&limit=5" || w.Headers.Get("Anthropic-Version") == "" || len(d.Issues) != 1 || !dialecttest.Has(d, "page.order", "field_unrepresentable") {
		t.Fatalf("%+v %v", w, d.Issues)
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || *back.Page.Limit != 5 || back.Page.After != "x" {
		t.Errorf("%+v %v", back, err)
	}
	w, _ = codec{}.EncodeRequest(&neutral.ModelsRequest{ID: "claude-opus-5-5"}, wire.EncodeOptions{APIVersion: "2026-10-21"})
	if w.Path != "v1/models/claude-opus-5-5" || w.Headers.Get("Anthropic-Version") != "2026-10-21" {
		t.Errorf("%+v", w)
	}
	if back, err := (codec{}).DecodeRequest(w.Inbound()); err != nil || back.ID != "claude-opus-5-5" {
		t.Errorf("%+v %v", back, err)
	}
}
