package wire

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func check(r *neutral.Request, opt EncodeOptions) *Diagnosis {
	d := &Diagnosis{Check: true}
	CheckChat("", r, opt, d)
	return d
}

func issueAt(d *Diagnosis, path string) (Issue, bool) {
	for _, i := range d.Issues {
		if i.Path == path {
			return i, true
		}
	}
	return Issue{}, false
}

func TestCheckIgnoredAndClamped(t *testing.T) {
	max := json.Number("0.95")
	m := &catalog.Model{ID: "m", Constraints: []catalog.Constraint{
		{Target: "request_fields.seed", Effect: "ignored"},
		{Target: "request_fields.top_p", Effect: "clamped", Max: &max},
	}}
	seed, topP := int64(7), 0.99
	r := &neutral.Request{Seed: &seed, TopP: &topP}
	d := check(r, EncodeOptions{Model: m})
	is, ok := issueAt(d, "seed")
	if !ok || is.Code != "field_ignored" || is.Kind != Unsupported || is.Scope != ScopeModel || len(is.Actions) != 1 ||
		is.Actions[0].Edits[0].Op != OpRemove || is.Source.Fact != "request_fields.seed" {
		t.Errorf("seed: %+v", d.Issues)
	}
	if len(d.Issues) != 1 || len(d.Notes) != 1 || d.Notes[0].Code != "field_clamped" || d.Notes[0].Path != "top_p" {
		t.Errorf("a clamped field is a note, sent as given: %+v %+v", d.Issues, d.Notes)
	}
	if r.Seed == nil || *r.TopP != 0.99 {
		t.Error("checking changed the request")
	}
	topP = 0.5
	if d := check(&neutral.Request{TopP: &topP}, EncodeOptions{Model: m}); len(d.Issues)+len(d.Notes) != 0 {
		t.Errorf("in range: %v %v", d.Issues, d.Notes)
	}
}

func TestCheckRange(t *testing.T) {
	lo, hi := json.Number("0"), json.Number("1")
	m := &catalog.Model{ID: "m", Constraints: []catalog.Constraint{{Target: "request_fields.temperature", Effect: "range", Min: &lo, Max: &hi}}}
	temp := 1.5
	d := check(&neutral.Request{Temperature: &temp}, EncodeOptions{Model: m})
	is, ok := issueAt(d, "temperature")
	if !ok || is.Kind != OverLimit || len(is.Actions) != 2 || is.Actions[0].Key != "remove" || is.Actions[1].Key != "clamp" ||
		string(is.Actions[1].Edits[0].After) != "1" {
		t.Errorf("out of range: %+v", d.Issues)
	}
}

func TestCheckHeadersAccessAndVersions(t *testing.T) {
	ver := []catalog.Condition{{Attr: "api_version", Op: "is", String: "2026-10-21"}}
	zdr := []catalog.Condition{{Attr: "account", Op: "has", String: "zero_data_retention"}}
	m := &catalog.Model{ID: "m", Modes: []catalog.Mode{{Name: "fast"}}, Regions: []string{"us", "ae"}, Constraints: []catalog.Constraint{
		{Target: "modes.fast", Effect: "needs_header", Header: &catalog.Header{Name: "anthropic-beta", Value: "fast-mode-2026-02-01"}},
		{Target: "regions.ae", Effect: "restricted", Note: "needs a sales contact"},
		{Target: "request_fields.temperature", Effect: "unavailable", When: ver},
		{Target: "model", Effect: "unavailable", When: zdr},
	}}
	temp := 0.5
	req := &neutral.Request{ServiceMode: "fast", Temperature: &temp}
	opt := EncodeOptions{Model: m, Region: "ae"}
	if hs := FeatureHeaders("", req, opt, nil); len(hs) != 1 || hs[0].Value != "fast-mode-2026-02-01" {
		t.Errorf("headers %v", hs)
	}
	d := check(req, opt)
	if len(d.Issues) != 1 || d.Issues[0].Kind != Restricted || d.Issues[0].Status != StatusUnknown || !strings.Contains(d.Issues[0].Message, "sales contact") {
		t.Errorf("restricted region: %+v", d.Issues)
	}
	d = check(req, EncodeOptions{Model: m, APIVersion: "2026-10-21", Account: []string{"zero_data_retention"}})
	if len(d.Issues) != 2 {
		t.Errorf("version 2026-10-21 and ZDR: %+v", d.Issues)
	}
	if is, _ := issueAt(d, "temperature"); is.Scope != ScopeEndpoint || is.Code != "field_unavailable" {
		t.Errorf("a constraint on the API version is the endpoint's: %+v", is)
	}
	if is, _ := issueAt(d, "model"); is.Scope != ScopeAccount || is.Code != "model_unavailable" || len(is.Actions) != 0 {
		t.Errorf("the model is unavailable to a ZDR account: %+v", is)
	}
	w := WithHeaders(&Outbound{Headers: http.Header{"Anthropic-Beta": {"a"}}}, []catalog.Header{{Name: "anthropic-beta", Value: "b"}, {Name: "anthropic-beta", Value: "a"}})
	if w.Headers.Get("Anthropic-Beta") != "a,b" {
		t.Errorf("merged %q", w.Headers.Get("Anthropic-Beta"))
	}
}

func TestFeatures(t *testing.T) {
	m := &catalog.Model{ID: "m", Constraints: []catalog.Constraint{
		{Target: "context_1m", Effect: "needs_header", Header: &catalog.Header{Name: "anthropic-beta", Value: "context-1m-2025-08-07"}}}}
	req := &neutral.Request{Features: []string{"context_1m", "nothing"}}
	d := &Diagnosis{}
	hs := FeatureHeaders("", req, EncodeOptions{Model: m}, d)
	if len(hs) != 1 || len(d.Notes) != 1 || d.Notes[0].Path != "features[0]" {
		t.Errorf("headered feature: %v %+v", hs, d.Notes)
	}
	if len(d.Issues) != 1 || d.Issues[0].Path != "features[1]" || d.Issues[0].Scope != ScopeDialect || d.Issues[0].Code != "feature_unrepresentable" {
		t.Errorf("a feature no header turns on: %+v", d.Issues)
	}
}

func TestCheckInferenceGeo(t *testing.T) {
	m := &catalog.Model{ID: "m", InferenceGeos: &catalog.Choices{Values: []string{"global", "us"}}}
	r := &neutral.Request{InferenceGeo: "us"}
	if d := check(r, EncodeOptions{Model: m}); len(d.Issues) != 0 {
		t.Fatalf("listed geo: %v", d.Issues)
	}
	if a := Attrs(r, m, EncodeOptions{Model: m}); a.Strings["inference_geo"] != "us" {
		t.Errorf("attrs %v", a.Strings)
	}
	d := check(&neutral.Request{InferenceGeo: "eu"}, EncodeOptions{Model: m})
	if len(d.Issues) != 1 || d.Issues[0].Path != "inference_geo" || d.Issues[0].Code != "inference_geo_unsupported" {
		t.Errorf("unlisted geo: %v", d.Issues)
	}
	m.Offer = &catalog.Offer{}
	d = check(&neutral.Request{InferenceGeo: "us"}, EncodeOptions{Model: m})
	if len(d.Issues) != 1 || !strings.Contains(d.Issues[0].Message, "model id chooses") {
		t.Errorf("offer: %v", d.Issues)
	}
}

// Unknown is not unsupported: a model the catalog says nothing about makes no issue.
func TestCheckUnknownIsNoIssue(t *testing.T) {
	temp := 0.3
	r := &neutral.Request{Temperature: &temp, Tools: []neutral.Tool{{Builtin: "web_search"}}, ServiceMode: "flex",
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartImage, Media: &neutral.Media{URL: "u"}}}}}}
	if d := check(r, EncodeOptions{Model: &catalog.Model{ID: "m"}}); len(d.Issues) != 0 {
		t.Errorf("unknown facts: %v", d.Issues)
	}
}

// A condition met at a boundary the sources leave open makes the constraint undecided, not applying.
func TestCheckUndecided(t *testing.T) {
	m := &catalog.Model{ID: "m", Parameters: []catalog.Parameter{{Name: "n", Min: numberPtr("1"), Max: numberPtr("10")}},
		Constraints: []catalog.Constraint{{Target: "request_fields.quality", Effect: "unavailable",
			When: []catalog.Condition{{Attr: "parameters.n", Op: ">", Number: numberPtr("4"), Boundary: "unstated"}}}}}
	n := 4
	r := &neutral.ImageRequest{N: &n, Quality: "high"}
	d := &Diagnosis{Check: true}
	CheckImage("", r, EncodeOptions{Model: m}, d)
	if len(d.Issues) != 1 || d.Issues[0].Kind != Undecided || d.Issues[0].Path != "quality" || len(d.Issues[0].Actions) != 0 {
		t.Errorf("at the boundary: %+v", d.Issues)
	}
	n = 5
	d = &Diagnosis{Check: true}
	CheckImage("", r, EncodeOptions{Model: m}, d)
	if len(d.Issues) != 1 || d.Issues[0].Kind != Unsupported || d.Issues[0].Code != "field_unavailable" {
		t.Errorf("past the boundary: %+v", d.Issues)
	}
	n = 3
	d = &Diagnosis{Check: true}
	CheckImage("", r, EncodeOptions{Model: m}, d)
	if len(d.Issues) != 0 {
		t.Errorf("below the boundary: %+v", d.Issues)
	}
}

func numberPtr(s string) *json.Number { n := json.Number(s); return &n }

// Foreign reports another dialect's data with the action that removes it, and allocates nothing for a
// request with none.
func TestForeign(t *testing.T) {
	r := &neutral.Request{Messages: []neutral.Message{{Role: neutral.RoleAssistant, Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "a", Origin: "b.x"},
		{Type: neutral.PartReasoning, Origin: "b.x", Signature: "s", Reasoning: &neutral.Reasoning{Text: "r"}},
		{Type: neutral.PartOpaque, Origin: "b.x", Raw: json.RawMessage(`{}`)},
	}}}, Extra: neutral.Extra{"b.x": {"k": json.RawMessage(`1`), "@private": json.RawMessage(`1`)}}}
	d := &Diagnosis{}
	Foreign(r, d, "a.y")
	var paths []string
	for _, i := range d.Issues {
		paths = append(paths, i.Path)
		if i.Scope != ScopeDialect || i.Kind != Unrepresentable || len(i.Actions) != 1 || i.Actions[0].Edits[0].Path != i.Path {
			t.Errorf("issue %+v", i)
		}
	}
	if got := strings.Join(paths, " "); got != "extra[b.x][k] messages[0].parts[1].signature messages[0].parts[2]" {
		t.Errorf("paths %s", got)
	}
	own := &neutral.Request{Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "a", Origin: "a.y"}}}}}
	if n := testing.AllocsPerRun(10, func() { Foreign(own, &Diagnosis{}, "a.y") }); n > 0 {
		t.Errorf("a request with nothing foreign: %v allocations", n)
	}
}

func TestToolIDs(t *testing.T) {
	r := &neutral.Request{Messages: []neutral.Message{
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "f"}},
			{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "g", ID: "call_0_0"}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{Name: "f"}},
			{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "call_0_0"}}}},
	}}
	d := &Diagnosis{}
	ToolIDs(r, d, ToolIDRules{Names: true})
	if len(d.Issues) != 1 || d.Issues[0].Kind != Required || len(d.Issues[0].Actions) != 1 {
		t.Fatalf("issues %+v", d.Issues)
	}
	a := d.Issues[0].Actions[0]
	if a.Impact != ImpactChangesToolIdentity {
		t.Errorf("impact %s", a.Impact)
	}
	fixed, err := ApplyEdits(r, a.Edits)
	if err != nil {
		t.Fatal(err)
	}
	call, res := fixed.Messages[0].Parts[0].ToolCall, fixed.Messages[1].Parts[0].ToolResult
	if call.ID == "" || call.ID == "call_0_0" || res.CallID != call.ID || fixed.Messages[1].Parts[1].ToolResult.Name != "g" {
		t.Errorf("paired: %+v %+v %+v", call, res, fixed.Messages[1].Parts[1].ToolResult)
	}
	if r.Messages[0].Parts[0].ToolCall.ID != "" || r.Messages[1].Parts[0].ToolResult.CallID != "" {
		t.Error("the request checked changed")
	}
	again := &Diagnosis{}
	ToolIDs(fixed, again, ToolIDRules{Names: true})
	if len(again.Issues) != 0 {
		t.Errorf("after the action: %+v", again.Issues)
	}
}

// A constraint of effect unstated says neither that the target holds nor that it does not: an Undecided
// issue without an action, never Unsupported, even where another fact would say unsupported.
func TestCheckUnstated(t *testing.T) {
	onChat := []catalog.Condition{{Attr: "dialect", Op: "is", String: "openai.chat_completions"}}
	m := &catalog.Model{ID: "m", Dialect: "openai.chat_completions", Cache: &catalog.Cache{Modes: []string{"automatic"}},
		Constraints: []catalog.Constraint{{Target: "cache.modes.breakpoints", Effect: "unstated", When: onChat},
			{Target: "request_fields.top_k", Effect: "unstated", Value: json.RawMessage(`5`)}}}
	k := 5
	r := &neutral.Request{TopK: &k, Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "a", Cache: &neutral.Cache{}}}}}}
	d := check(r, EncodeOptions{Model: m})
	kinds := map[string]Kind{}
	for _, i := range d.Issues {
		kinds[i.Path] = i.Kind
		if i.Kind != Undecided || len(i.Actions) != 0 {
			t.Errorf("issue %+v", i)
		}
	}
	if kinds["messages[0].parts[0].cache"] != Undecided || kinds["cache.modes.breakpoints"] != Undecided || kinds["top_k"] != Undecided {
		t.Errorf("issues %+v", d.Issues)
	}
	// where the condition does not hold, the catalog's other facts speak
	d = check(r, EncodeOptions{Model: &catalog.Model{ID: "m", Dialect: "openai.responses", Cache: m.Cache, Constraints: m.Constraints[:1]}})
	if len(d.Issues) != 1 || d.Issues[0].Kind != Unsupported {
		t.Errorf("elsewhere: %+v", d.Issues)
	}
}

// A value the catalog keeps only because the schema needs one, which its sources dispute, is no fact: what
// rests on it is Undecided.
func TestCheckDisputed(t *testing.T) {
	m := &catalog.Model{ID: "m", Modes: []catalog.Mode{{Name: "standard"}},
		Conflicts: []catalog.Conflict{{About: "modes.priority", Detail: "Whether the model offers priority inference.", Undecided: true},
			{About: "regions", Undecided: true}},
		Offer: &catalog.Offer{IDs: []catalog.OfferID{{ID: "us.m", UndecidedRegions: []string{"eu-west-1"}}, {ID: "global.m", Undecided: true}}}}
	d := check(&neutral.Request{Model: "us.m", ServiceMode: "priority"}, EncodeOptions{Model: m, Region: "eu-west-1"})
	got := map[string]int{}
	for _, i := range d.Issues {
		if i.Kind != Undecided || len(i.Actions) != 0 {
			t.Errorf("issue %+v", i)
		}
		got[i.Path]++
	}
	// the mode: disputed, not unsupported; the id in that region; the regions
	if got["service_mode"] != 2 || got["model"] != 2 {
		t.Errorf("issues %+v", d.Issues)
	}
	d = check(&neutral.Request{Model: "global.m"}, EncodeOptions{Model: m})
	if len(d.Issues) != 1 || d.Issues[0].Path != "model" || !strings.Contains(d.Issues[0].Message, "served at all") {
		t.Errorf("an id disputed everywhere: %+v", d.Issues)
	}
	if d := check(&neutral.Request{Model: "us.m"}, EncodeOptions{Model: m}); len(d.Issues) != 0 {
		t.Errorf("nothing disputed is relied on: %+v", d.Issues)
	}
}

// A chat condition met exactly at a boundary the sources leave open is Undecided (tri-state evaluation);
// past it the constraint applies.
func TestCheckChatBoundary(t *testing.T) {
	m := &catalog.Model{ID: "m", Dialect: "d", Parameters: []catalog.Parameter{{Name: "max_tokens", Min: numberPtr("1"), Max: numberPtr("100000")}},
		Constraints: []catalog.Constraint{{Target: "request_fields.temperature", Effect: "unavailable",
			When: []catalog.Condition{{Attr: "parameters.max_tokens", Op: ">", Number: numberPtr("4096"), Boundary: "unstated"}}}}}
	temp := 0.5
	at := func(n string) *Diagnosis {
		r := &neutral.Request{Temperature: &temp}
		r.Extra.Set("d", "max_tokens", json.RawMessage(n))
		return check(r, EncodeOptions{Model: m})
	}
	if d := at("4096"); len(d.Issues) != 1 || d.Issues[0].Kind != Undecided || d.Issues[0].Path != "temperature" {
		t.Errorf("at the boundary: %+v", d.Issues)
	}
	if d := at("5000"); len(d.Issues) != 1 || d.Issues[0].Kind != Unsupported {
		t.Errorf("past it: %+v", d.Issues)
	}
	if d := at("100"); len(d.Issues) != 0 {
		t.Errorf("below it: %+v", d.Issues)
	}
}

// Access conditions are the account's to meet: Restricted, the status unknown; one limited to accounts
// whose condition is met at an open boundary is Undecided.
func TestCheckAccess(t *testing.T) {
	m := &catalog.Model{ID: "m", Parameters: []catalog.Parameter{{Name: "n", Min: numberPtr("1"), Max: numberPtr("10")}},
		AccessConditions: []catalog.AccessCondition{{Kind: "top_up_at_least", Amount: "10", Currency: "USD", Boundary: "unstated"},
			{Kind: "plan_required", When: []catalog.Condition{{Attr: "parameters.n", Op: ">", Number: numberPtr("4"), Boundary: "unstated"}}}}}
	n := 4
	d := &Diagnosis{Check: true}
	CheckImage("", &neutral.ImageRequest{N: &n}, EncodeOptions{Model: m}, d)
	if len(d.Issues) != 2 || d.Issues[0].Kind != Restricted || d.Issues[0].Status != StatusUnknown ||
		!strings.Contains(d.Issues[0].Message, "exactly that amount") || d.Issues[1].Kind != Undecided {
		t.Errorf("issues %+v", d.Issues)
	}
	n = 2
	d = &Diagnosis{Check: true}
	CheckImage("", &neutral.ImageRequest{N: &n}, EncodeOptions{Model: m}, d)
	if len(d.Issues) != 1 {
		t.Errorf("below the boundary: %+v", d.Issues)
	}
}
