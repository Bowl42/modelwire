package catalog

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The Go list of serving fields is the schema's.
func TestModelFieldsMatchSchema(t *testing.T) {
	b, err := os.ReadFile("../schema/offer.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Defs struct {
			ModelFields struct {
				Enum []string `json:"enum"`
			} `json:"modelFields"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.Defs.ModelFields.Enum, ModelFields) {
		t.Fatalf("schema %v\n    go %v", s.Defs.ModelFields.Enum, ModelFields)
	}
}

func TestOfferView(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	m, _ := c.Model("claude-opus-5-5")
	offers := c.Offers(m)
	if len(offers) == 0 || offers[0].Provider.Key != "amazon" || offers[0].Of != m {
		t.Fatalf("offers of claude-opus-5-5: %v", offers)
	}
	v, err := offers[0].Model()
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != m.ID || v.Publisher.Key != "anthropic" || v.Provider.Key != "amazon" || v.Offer != offers[0] {
		t.Fatalf("view identity: %s %v %v", v.ID, v.Publisher, v.Provider)
	}
	// serving facts are the platform's: Anthropic's batch and fast modes and its inference_geo values are not
	if v.HasMode("batch") || v.HasMode("fast") || v.InferenceGeos == nil || !contains(v.InferenceGeos.Values, "jp") {
		t.Fatalf("serving facts leaked: modes %v geos %v", v.Modes, v.InferenceGeos)
	}
	// only model facts carry over; request handling is the platform's, unknown where the offer is silent
	if v.Family != m.Family || v.DisplayName != m.DisplayName {
		t.Fatal("model facts not taken")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(v.Raw(), &raw); err != nil {
		t.Fatal(err)
	}
	var off map[string]json.RawMessage
	_ = json.Unmarshal(offers[0].Raw(), &off)
	for _, k := range []string{"tools", "conversation", "request_fields", "structured_output"} {
		if _, ok := raw[k]; ok && off[k] == nil {
			t.Errorf("%s carried over from the model file", k)
		}
	}
	if !v.Serves("bedrock.converse") || v.Serves("openai.responses") {
		t.Fatalf("dialects %v", v.Dialects)
	}
	a, err := v.For("anthropic.messages")
	if err != nil || a.TokenCountAPI == nil || !*a.TokenCountAPI || a.Provider.Key != "amazon" {
		t.Fatalf("anthropic.messages view of the offer: %v", err)
	}
	if id, ok := offers[0].ID("eu"); !ok || id.ID != "eu.anthropic.claude-opus-5-5" {
		t.Fatalf("eu id %v", id)
	}
}

func TestSiteEndpoint(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	oa, _ := c.Provider("openai")
	s, ok := oa.Site("")
	if !ok {
		t.Fatal("no openai site")
	}
	e, ok := s.Endpoint("openai.responses", "eu")
	if !ok || url(e, "eu") != "https://eu.api.openai.com/v1" {
		t.Fatalf("eu endpoint %v", e)
	}
	e, ok = s.Endpoint("openai.responses", "")
	if !ok || url(e, "") != "https://api.openai.com/v1" {
		t.Fatalf("global endpoint %v", e)
	}
	am, _ := c.Provider("amazon")
	bs, _ := am.Site("bedrock")
	e, ok = bs.Endpoint("bedrock.converse", "eu-west-2")
	if !ok || url(e, "eu-west-2") != "https://bedrock-runtime.eu-west-2.amazonaws.com" {
		t.Fatalf("bedrock endpoint %v", e)
	}
	if _, ok := bs.Endpoint("bedrock.converse", ""); ok {
		t.Fatal("a regional-only endpoint needs a region")
	}
}

// A live offer may name no catalog model: its view holds its own facts only.
func TestLiveOfferWithoutModel(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{Key: "router"}
	o, err := c.ParseOffer(p, []byte(`{"ids":[{"id":"some/model"}],"dialects":["openai.chat_completions"],"text":{"context_window":32768}}`))
	if err != nil {
		t.Fatal(err)
	}
	v, err := o.Model()
	if err != nil || o.Of != nil || v.ID != "some/model" || *v.Text.ContextWindow != 32768 || v.Provider != p {
		t.Fatalf("%v %+v", err, v)
	}
}

func url(e Endpoint, region string) string {
	u, err := e.URL(region, nil)
	if err != nil {
		return err.Error()
	}
	return u
}
