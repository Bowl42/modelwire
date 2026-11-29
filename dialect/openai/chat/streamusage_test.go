package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func TestStreamUsage(t *testing.T) {
	yes, no := true, false
	takes := &catalog.Model{ID: "m", Dialect: Name, RequestFields: map[string]bool{streamUsageField: true}}
	refuses := &catalog.Model{ID: "m", Dialect: Name, RequestFields: map[string]bool{streamUsageField: false}}
	// the page says stream_options is supported, nothing of include_usage
	options := &catalog.Model{ID: "m", Dialect: Name, RequestFields: map[string]bool{"stream_options": true}}
	req := func(extra string) *neutral.Request {
		r := &neutral.Request{Model: "m", Stream: true, Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}
		if extra != "" {
			r.Extra.Set(Name, "stream_options", json.RawMessage(extra))
		}
		return r
	}
	for _, c := range []struct {
		name string
		r    *neutral.Request
		opt  wire.EncodeOptions
		want string // the stream_options sent, "" for none
		note bool
	}{
		{"no model, no option", req(""), wire.EncodeOptions{}, "", false},
		{"the option", req(""), wire.EncodeOptions{StreamUsage: &yes}, `{"include_usage":true}`, false},
		{"the catalog", req(""), wire.EncodeOptions{Model: takes}, `{"include_usage":true}`, false},
		{"the option over the catalog", req(""), wire.EncodeOptions{Model: takes, StreamUsage: &no}, "", false},
		{"a model that refuses it", req(""), wire.EncodeOptions{Model: refuses, StreamUsage: &yes}, "", true},
		{"stream_options alone: not by default", req(""), wire.EncodeOptions{Model: options}, "", false},
		{"stream_options alone: when asked", req(""), wire.EncodeOptions{Model: options, StreamUsage: &yes}, `{"include_usage":true}`, false},
		{"the request's own", req(`{"include_usage":false}`), wire.EncodeOptions{StreamUsage: &yes}, `{"include_usage":false}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &wire.Diagnosis{}
			codec{}.CheckRequest(c.r, c.opt, d)
			w, err := codec{}.EncodeRequest(c.r, c.opt)
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				StreamOptions json.RawMessage `json:"stream_options"`
			}
			_ = json.Unmarshal(w.Body.Flat(), &body)
			if string(body.StreamOptions) != c.want {
				t.Errorf("stream_options %s, want %s", body.StreamOptions, c.want)
			}
			found := false
			for _, n := range d.Notes {
				found = found || n.Code == "stream_usage_unsupported"
			}
			if found != c.note || len(d.Issues) > 0 {
				t.Errorf("issues %v notes %v", d.Issues, d.Notes)
			}
		})
	}
	// not streamed: never
	r := req("")
	r.Stream = false
	w, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{StreamUsage: &yes})
	if strings.Contains(string(w.Body.Flat()), "stream_options") {
		t.Errorf("a request that does not stream asks for stream usage: %s", w.Body.Flat())
	}
}
