package counttokens

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// A count's request reads as a Messages request and writes back as the same body: the members the
// count takes, at its path, with the Messages API's version header.
func TestRequestRoundTrip(t *testing.T) {
	body, err := os.ReadFile("testdata/request.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "claude-opus-4-8" || r.Request == nil || len(r.Request.Messages) != 1 || len(r.Request.Tools) != 1 ||
		len(r.Request.System) != 1 || r.Request.Thinking == nil || r.Request.MaxOutputTokens != nil {
		t.Fatalf("decoded %+v", r.Request)
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 0 {
		t.Fatalf("issues %+v", d.Issues)
	}
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if w.Method != "POST" || w.Path != Path || w.Headers.Get(anthropic.VersionHeader) != anthropic.Version {
		t.Errorf("%s %s %v", w.Method, w.Path, w.Headers)
	}
	if !wirejson.Equal(w.Body.Flat(), body) {
		t.Errorf("encoded %s\nwant %s", w.Body.Flat(), body)
	}
}

// What the count has no place for is reported: a chat request's generation settings and a Messages
// member of its Extra the count does not take; the encoded body has none of them, nor max_tokens.
func TestRequestUnsent(t *testing.T) {
	n, temp := 100, 0.5
	r := &neutral.CountTokensRequest{Request: &neutral.Request{Model: "claude-opus-4-8", MaxOutputTokens: &n, Temperature: &temp,
		Stop: []string{"x"}, Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}}}
	r.Request.Extra.Set(anthropic.Name, "container", json.RawMessage(`"c"`))
	r.Request.Extra.Set(anthropic.Name, "cache_control", json.RawMessage(`{"type":"ephemeral"}`))
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	got := map[string]bool{}
	for _, is := range d.Issues {
		got[is.Path] = true
	}
	for _, p := range []string{"request.max_output_tokens", "request.temperature", "request.stop", "request.extra[anthropic.messages][container]"} {
		if !got[p] {
			t.Errorf("no issue at %s: %+v", p, d.Issues)
		}
	}
	if got["request.extra[anthropic.messages][cache_control]"] || len(d.Issues) != 4 {
		t.Errorf("issues %+v", d.Issues)
	}
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b := string(w.Body.Flat())
	for _, k := range []string{"max_tokens", "temperature", "stop_sequences", "container"} {
		if strings.Contains(b, `"`+k+`"`) {
			t.Errorf("%s sent: %s", k, b)
		}
	}
	if !strings.Contains(b, `"cache_control":{"type":"ephemeral"}`) {
		t.Errorf("cache_control not sent: %s", b)
	}
}

// The answer is {"input_tokens": n}, read and written back as it came; an error is the Messages API's.
func TestResponse(t *testing.T) {
	body, err := os.ReadFile("testdata/response.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := codec{}.DecodeResponse(&wire.Response{Status: http.StatusOK, Body: body})
	if err != nil || r.Count == nil || r.Count.Tokens != 2095 {
		t.Fatalf("%+v %v", r, err)
	}
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil || !wirejson.Equal(w.Body, body) {
		t.Errorf("encoded %s, %v", w.Body, err)
	}
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: http.StatusOK, Body: []byte(`{"tokens":1}`)}); err == nil {
		t.Error("an answer without input_tokens read")
	}
	eb := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"messages: at least one message is required"}}`)
	e := codec{}.DecodeError(&wire.Response{Status: http.StatusBadRequest, Body: eb})
	if e == nil || e.Kind != neutral.ErrInvalidRequest || e.Message != "messages: at least one message is required" {
		t.Fatalf("%+v", e)
	}
	if out := (codec{}).EncodeError(e); out.Status != http.StatusBadRequest || !wirejson.Equal(out.Body, eb) {
		t.Errorf("error encoded %d %s", out.Status, out.Body)
	}
}

// A service tier is reported, not dropped unsaid: the count takes the fast mode only.
func TestRequestServiceMode(t *testing.T) {
	msgs := []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}
	for mode, issue := range map[string]bool{"priority": true, "fast": false} {
		r := &neutral.CountTokensRequest{Request: &neutral.Request{Model: "claude-opus-4-8", ServiceMode: mode, Messages: msgs}}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		got := false
		for _, is := range d.Issues {
			got = got || is.Path == "request.service_mode"
		}
		if got != issue {
			t.Errorf("%s: issues %+v", mode, d.Issues)
		}
	}
}

// The beta header a gateway is sent is read as the Messages API's, and an error's rate limits with it.
func TestBetaAndMeta(t *testing.T) {
	if (codec{}).BetaHeader() != anthropic.BetaHeader {
		t.Error("no beta header")
	}
	h := http.Header{"Anthropic-Ratelimit-Requests-Remaining": {"0"}, "Anthropic-Ratelimit-Requests-Limit": {"50"}}
	if m := (codec{}).ReadMeta(h, neutral.Meta{}); len(m.RateLimits) == 0 {
		t.Errorf("rate limits %+v", m)
	}
}
