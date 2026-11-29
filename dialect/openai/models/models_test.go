package models

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// The samples are the API reference's examples (list and retrieve), as given.
func TestRoundTrip(t *testing.T) {
	for _, f := range []string{"list.json", "retrieve.json"} {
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
	if len(l.Models) != 3 || l.Models[2].OwnedBy != "openai" || l.Models[2].RetiresAt != "2026-10-23" || l.Models[0].Created != 1686935002 || l.One {
		t.Errorf("decoded %+v", l)
	}
	body, _ = os.ReadFile("testdata/retrieve.json")
	if l, _ = (codec{}).DecodeResponse(wire.JSONResponse(body)); !l.One || l.Models[0].ID != "gpt-6-astra" {
		t.Errorf("decoded %+v", l)
	}
}

func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		r    neutral.ModelsRequest
		path string
	}{
		{neutral.ModelsRequest{}, "models"},
		{neutral.ModelsRequest{ID: "gpt-6-astra"}, "models/gpt-6-astra"},
	} {
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(&tc.r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(&tc.r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || w.Method != "GET" || w.Path != tc.path {
			t.Fatalf("%+v: %+v %v %v", tc.r, w, d.Issues, err)
		}
		back, err := codec{}.DecodeRequest(w.Inbound())
		if err != nil || back.ID != tc.r.ID {
			t.Errorf("%s: %+v %v", tc.path, back, err)
		}
	}
	limit := 5
	w, d := dialecttest.Encode(t, codec{}, &neutral.ModelsRequest{Task: "video_generation", Page: &neutral.Page{Limit: &limit}}, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "task", "field_unrepresentable") || !dialecttest.Has(d, "page.limit", "field_unrepresentable") || w.Path != "models" {
		t.Errorf("task, page: %v %s", d.Issues, w.Path)
	}
	x := neutral.Extra{}
	x.Set(Name, "q", []byte(`"v"`))
	w, d = dialecttest.Encode(t, codec{}, &neutral.ModelsRequest{ID: "m", Page: &neutral.Page{Limit: &limit}, Extra: x}, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "page", "field_unrepresentable") || !dialecttest.Has(d, "extra["+Name+"][q]", "field_unrepresentable") || w.Path != "models/m" {
		t.Errorf("retrieve with a query: %v %s", d.Issues, w.Path)
	}
}

// A listing written from scratch carries the shape the reference gives.
func TestEncode(t *testing.T) {
	lost := &wire.Diagnosis{}
	w, err := codec{}.EncodeResponse(&neutral.ModelList{Models: []neutral.ModelInfo{{ID: "a", Created: 1, OwnedBy: "o", ContextWindow: new(int)}}},
		wire.ResponseOptions{Diag: lost})
	if err != nil {
		t.Fatal(err)
	}
	if len(lost.Issues) != 1 || lost.Issues[0].Path != "models[0].context_window" || lost.Issues[0].Code != "response_field" {
		t.Errorf("lost %v", lost.Issues)
	}
	jsontest.Same(t, "list", []byte(`{"object":"list","data":[{"id":"a","object":"model","created":1,"owned_by":"o"}]}`), w.Body)
}
