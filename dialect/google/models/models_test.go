package models

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// The reference gives no example body for list or get. The sample uses the Model reference's own example
// values where it gives them (name models/gemini-1.5-flash-001, baseModelId gemini-1.5-flash, version
// 1.5) and has every documented field of the resource and of ListModelsResponse.
func TestRoundTrip(t *testing.T) {
	body, err := os.ReadFile("testdata/list.json")
	if err != nil {
		t.Fatal(err)
	}
	l, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	m := l.Models[0]
	if l.Next != "next-page-token" || !l.HasMore || m.ID != "gemini-1.5-flash-001" || m.BaseModel != "gemini-1.5-flash" ||
		m.Version != "1.5" || *m.InputTokenLimit != 1048576 || len(m.Methods) != 2 || string(m.Defaults["topK"]) != "64" ||
		*m.MaxTemperature != 2 || *m.Thinking || len(m.Extra.Of(Name)) != 0 {
		t.Errorf("decoded %+v", l)
	}
	lost := &wire.Diagnosis{}
	w, err := codec{}.EncodeResponse(l, wire.ResponseOptions{Diag: lost})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "list", body, w.Body)
	if len(lost.Issues) > 0 {
		t.Errorf("lost %v", lost.Issues)
	}
	// what the list has no place for is reported by code
	n := 3
	l.Total, l.Models[0].Defaults = &n, map[string]json.RawMessage{"seed": json.RawMessage(`1`)}
	if _, err := (codec{}).EncodeResponse(l, wire.ResponseOptions{Diag: lost}); err != nil {
		t.Fatal(err)
	}
	if !dialecttest.Has(lost, "total", "listing_shape") || !dialecttest.Has(lost, "models[0].defaults.seed", "response_field") {
		t.Errorf("lost %v", lost.Issues)
	}
	// get answers one Model
	one := wire.JSONResponse([]byte(`{"name":"models/gemini-1.5-flash-001","baseModelId":"gemini-1.5-flash","version":"1.5"}`))
	if l, err := (codec{}).DecodeResponse(one); err != nil || !l.One || l.Models[0].ID != "gemini-1.5-flash-001" {
		t.Errorf("%+v %v", l, err)
	}
}

func TestRequests(t *testing.T) {
	n := 10
	w, err := codec{}.EncodeRequest(&neutral.ModelsRequest{Page: &neutral.Page{Limit: &n, After: "tok"}}, wire.EncodeOptions{})
	if err != nil || w.Path != "v1beta/models?pageSize=10&pageToken=tok" {
		t.Fatalf("%+v %v", w, err)
	}
	if r, err := (codec{}).DecodeRequest(w.Inbound()); err != nil || *r.Page.Limit != 10 || r.Page.After != "tok" {
		t.Errorf("%+v %v", r, err)
	}
	w, _ = codec{}.EncodeRequest(&neutral.ModelsRequest{ID: "gemini-3.8-flash"}, wire.EncodeOptions{})
	if w.Path != "v1beta/models/gemini-3.8-flash" {
		t.Errorf("%s", w.Path)
	}
	if r, err := (codec{}).DecodeRequest(w.Inbound()); err != nil || r.ID != "gemini-3.8-flash" {
		t.Errorf("%+v %v", r, err)
	}
	// a page setting the list has no parameter for is reported, and goes when fixed
	w, d := dialecttest.Encode(t, wire.ModelsCodec(codec{}), &neutral.ModelsRequest{Task: "image_generation", Page: &neutral.Page{Limit: &n, Order: "desc"}}, wire.EncodeOptions{})
	if w.Path != "v1beta/models?pageSize=10" || !dialecttest.Has(d, "page.order", "field_unrepresentable") || !dialecttest.Has(d, "task", "field_unrepresentable") {
		t.Errorf("%s %v", w.Path, d.Issues)
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Method: "GET", Path: "v1beta/models/x:generateContent"}); err == nil {
		t.Error("a method path read as a get")
	}
}
