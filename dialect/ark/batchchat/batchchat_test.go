package batchchat

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// request.json and response.json are the reference's example; request_fields.json and
// response_reasoning.json are assembled from its field tables.
func TestRequests(t *testing.T) {
	for _, name := range []string{"request.json", "request_fields.json"} {
		body := read(t, name)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(name, err)
		}
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(name, err, d.Issues)
		}
		if w.Path != Path || w.Method != "POST" {
			t.Errorf("%s %s", w.Method, w.Path)
		}
		jsontest.Same(t, name, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Body: read(t, "request.json")})
	r.Stream = true
	w, diag := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(diag.Issues) != 1 || !dialecttest.Has(diag, "stream", "field_unrepresentable") || string(w.Body.Flat()) == "" ||
		strings.Contains(string(w.Body.Flat()), `"stream"`) {
		t.Error(diag.Issues, string(w.Body.Flat()))
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: "chat/completions", Body: read(t, "request.json")}); err == nil {
		t.Error("another path should be refused")
	}
}

func TestResponses(t *testing.T) {
	for _, name := range []string{"response.json", "response_reasoning.json"} {
		body := read(t, name)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(name, err)
		}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, name, body, plain(t, w.Body))
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "response_reasoning.json")))
	if r.Usage.InputTokens != 40 || r.Usage.ReasoningTokens != 5 || r.StopReason != neutral.StopEnd || len(r.Parts) != 2 || r.Parts[0].Type != neutral.PartReasoning {
		t.Errorf("%+v", r)
	}
}

// plain drops the empty refusal and annotations the Chat Completions encoder writes in every message.
func plain(t *testing.T, body []byte) []byte {
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	for _, c := range v["choices"].([]any) {
		m := c.(map[string]any)["message"].(map[string]any)
		if m["refusal"] == nil {
			delete(m, "refusal")
		}
		if a, ok := m["annotations"].([]any); ok && len(a) == 0 {
			delete(m, "annotations")
		}
	}
	b, _ := json.Marshal(v)
	return b
}

func TestErrors(t *testing.T) {
	body := []byte(`{"error":{"code":"InvalidEndpointOrModel.NotFound","message":"The model or endpoint ep-bi-x does not exist or you do not have access to it.","param":"","type":"NotFound"}}`)
	e := codec{}.DecodeError(wire.JSONError(404, body))
	if e.Kind != neutral.ErrNotFound || e.Origin != Name {
		t.Errorf("%+v", e)
	}
	jsontest.Same(t, "error", body, codec{}.EncodeError(e).Body)
	if _, err := (codec{}).DecodeResponse(wire.JSONError(404, body)); err == nil {
		t.Error("an error status should fail")
	}
}
