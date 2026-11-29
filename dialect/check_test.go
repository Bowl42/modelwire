package dialect_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

func lookupChat(t *testing.T, name string) *dialect.Chat {
	t.Helper()
	api, err := dialect.Lookup[*dialect.Chat](name)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func find(is []dialect.Issue, path, code string) (dialect.Issue, bool) {
	for _, i := range is {
		if i.Path == path && (code == "" || i.Code == code) {
			return i, true
		}
	}
	return dialect.Issue{}, false
}

// Check sorts its issues: the dialect's own rules (Encoding), and the catalog's facts (Compatibility),
// each with its scope, a stable code, the fact behind it and the actions that resolve it.
func TestCheckSets(t *testing.T) {
	m := offerView(t, "amazon", "us.anthropic.claude-haiku-4-5-20251001-v1:0", "bedrock.anthropic_messages")
	r := &neutral.Request{Model: "x", Messages: hello(), Output: &neutral.OutputFormat{Type: "json"}}
	r.Extra.Set("openai.chat_completions", "logprobs", []byte("true"))
	api := lookupChat(t, "bedrock.anthropic_messages")
	c, err := api.Check(dialect.NewSnapshot(r), dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	if is, ok := find(c.Encoding, "extra[openai.chat_completions][logprobs]", "foreign_field"); !ok || is.Kind != dialect.Unrepresentable ||
		is.Actions[0].Edits[0].Op != dialect.EditRemove || string(is.Actions[0].Edits[0].Before.(json.RawMessage)) != "true" {
		t.Errorf("foreign field: %+v", c.Encoding)
	}
	// the Messages API requires max_tokens: the action sets the model's limit, from the catalog
	is, ok := find(c.Encoding, "max_output_tokens", "max_tokens_required")
	if !ok || is.Kind != dialect.Required || len(is.Actions) != 1 || is.Actions[0].Impact != dialect.ImpactInsertsLimit ||
		is.Source.Fact != "text.max_output_tokens" || is.Actions[0].Reason == "" {
		t.Errorf("max_tokens: %+v", is)
	}
	if is, ok := find(c.Compatibility, "output", "output_format_unsupported"); !ok || is.Scope != dialect.ScopeModel ||
		is.Source.Model == "" || is.Source.Fact != "structured_output.formats.json_object" {
		t.Errorf("json output: %+v", c.Compatibility)
	}
	if c.Encodable() || c.OK() {
		t.Error("the request is neither encodable nor compatible as it is")
	}
	fixed, err := c.Apply(dialect.FirstActions(c.Issues())...)
	if err != nil {
		t.Fatal(err)
	}
	again, err := api.Check(dialect.NewSnapshot(fixed), dialect.WithModel(m))
	if err != nil || !again.Encodable() {
		t.Errorf("after every first action: %v %+v", err, again.Encoding)
	}
}

// Capabilities layer caller-supplied facts over the catalog: what they say against a request is an issue
// of the caller's scope, apart from the catalog's facts.
func TestCapabilities(t *testing.T) {
	m := offerView(t, "amazon", "us.anthropic.claude-haiku-4-5-20251001-v1:0", "bedrock.anthropic_messages")
	png := neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte{1}}}
	temp, max := 0.5, 64
	r := &neutral.Request{Model: "x", Temperature: &temp, MaxOutputTokens: &max,
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}, png}}},
		Tools:    []neutral.Tool{{Name: "f", Parameters: []byte(`{"type":"object"}`)}}}
	api := lookupChat(t, "bedrock.anthropic_messages")
	caps := catalog.Capabilities{"modalities.input.image": false, "tools.function": false, "request_fields.temperature": false}
	c, err := api.Check(dialect.NewSnapshot(r), dialect.WithModel(m), dialect.WithCapabilities(caps))
	if err != nil {
		t.Fatal(err)
	}
	if reads, _ := m.Reads("image"); !reads {
		t.Fatal("the view itself was changed")
	}
	for path, impact := range map[string]dialect.Impact{"messages[0].parts[1]": dialect.ImpactRemovesInput, "tools[0]": dialect.ImpactRemovesTool,
		"temperature": dialect.ImpactRemovesSetting} {
		is, ok := find(c.Compatibility, path, "")
		if !ok || is.Scope != dialect.ScopeCaller || is.Source.Ref != "caller" || is.Actions[0].Impact != impact {
			t.Errorf("%s: %+v", path, c.Compatibility)
		}
	}
	for _, bad := range []string{"tools", "nonsense", "tools.server", "model.x", "thinking.colors.x", "tools.server_tools"} {
		if _, err := api.Check(dialect.NewSnapshot(r), dialect.WithModel(m), dialect.WithCapabilities(catalog.Capabilities{bad: false})); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	c, err = api.Check(dialect.NewSnapshot(&neutral.Request{Model: "x", Messages: hello(), MaxOutputTokens: &max,
		Thinking: &neutral.Thinking{Mode: "enabled"}}), dialect.WithModel(m),
		dialect.WithCapabilities(catalog.Capabilities{"model": false, "thinking.modes.enabled": false}))
	if err != nil {
		t.Fatal(err)
	}
	if is, ok := find(c.Compatibility, "model", "model_unavailable"); !ok || is.Scope != dialect.ScopeCaller || len(is.Actions) != 0 {
		t.Errorf("a model not served: %+v", c.Compatibility)
	}
	if _, ok := find(c.Compatibility, "thinking.mode", "thinking_mode_unsupported"); !ok {
		t.Errorf("a mode not taken: %+v", c.Compatibility)
	}
}

// An overlay's capabilities layer over the catalog like WithCapabilities, on the model and every view of it
// (an offer's here): Check reports them as issues of the caller's scope with Source.Ref RefOverlay, and the
// caller's own capabilities win where both name a path.
func TestOverlayCapabilities(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	o, err := catalog.LoadOverlay(strings.NewReader(`{"models": {"claude-haiku-4-5-20251001": {"capabilities":
		{"modalities.input.image": false, "tools.function": false}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	over, err := cat.WithOverlay(o)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := over.Provider("amazon")
	off, ok := p.Offer("us.anthropic.claude-haiku-4-5-20251001-v1:0")
	if !ok {
		t.Fatal("no offer")
	}
	ov, err := off.Model()
	if err != nil {
		t.Fatal(err)
	}
	m, err := ov.For("bedrock.anthropic_messages")
	if err != nil {
		t.Fatal(err)
	}
	png := neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte{1}}}
	temp, max := 0.5, 64
	r := &neutral.Request{Model: "x", Temperature: &temp, MaxOutputTokens: &max,
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}, png}}},
		Tools:    []neutral.Tool{{Name: "f", Parameters: []byte(`{"type":"object"}`)}}}
	api := lookupChat(t, "bedrock.anthropic_messages")
	c, err := api.Check(dialect.NewSnapshot(r), dialect.WithModel(m),
		dialect.WithCapabilities(catalog.Capabilities{"request_fields.temperature": false, "tools.function": false}))
	if err != nil {
		t.Fatal(err)
	}
	for path, ref := range map[string]string{"messages[0].parts[1]": dialect.RefOverlay, "tools[0]": dialect.RefCaller,
		"temperature": dialect.RefCaller} {
		is, ok := find(c.Compatibility, path, "")
		if !ok || is.Scope != dialect.ScopeCaller || is.Source.Ref != ref || is.Source.Model != "claude-haiku-4-5-20251001" {
			t.Errorf("%s: want %s, got %+v", path, ref, c.Compatibility)
		}
	}
	if reads, _ := m.Reads("image"); !reads {
		t.Fatal("the view itself was changed")
	}
	// the same request against the catalog alone: the image is no issue
	c, err = api.Check(dialect.NewSnapshot(r), dialect.WithModel(offerView(t, "amazon", "us.anthropic.claude-haiku-4-5-20251001-v1:0",
		"bedrock.anthropic_messages")))
	if err != nil {
		t.Fatal(err)
	}
	if is, ok := find(c.Compatibility, "messages[0].parts[1]", ""); ok {
		t.Errorf("without the overlay: %+v", is)
	}
}

// PDF input is one capability under both its spellings (modalities.input.pdf, pdf.available): an overlay
// that refuses it under either is reported as the overlay's, never as a catalog fact; the caller's
// capabilities win over the overlay's, under either spelling too.
func TestOverlayCapabilitySpellings(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	pdf := neutral.Part{Type: neutral.PartDocument, Media: &neutral.Media{MIMEType: "application/pdf", Data: []byte("%PDF-1.4")}}
	r := &neutral.Request{Model: "x", MaxOutputTokens: new(int),
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}, pdf}}}}
	api := lookupChat(t, "anthropic.messages")
	view := func(overlay string) *catalog.Model {
		t.Helper()
		o, err := catalog.LoadOverlay(strings.NewReader(`{"models": {"claude-haiku-4-5-20251001": {"capabilities": {` + overlay + `}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		over, err := cat.WithOverlay(o)
		if err != nil {
			t.Fatal(err)
		}
		m, ok := over.Model("claude-haiku-4-5-20251001")
		if !ok {
			t.Fatal("no model")
		}
		v, err := m.For("anthropic.messages")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if reads, known := view(`"tools.function": true`).Reads("pdf"); !known || !reads {
		t.Fatalf("the catalog's model does not read PDF input (%v, %v): pick another", reads, known)
	}
	for _, x := range []struct {
		overlay string
		caller  catalog.Capabilities
		ref     string // "": no issue
	}{
		{`"pdf.available": false`, nil, dialect.RefOverlay},
		{`"modalities.input.pdf": false`, nil, dialect.RefOverlay},
		{`"pdf.available": false`, catalog.Capabilities{"modalities.input.pdf": true}, ""},
		{`"modalities.input.pdf": false`, catalog.Capabilities{"pdf.available": true}, ""},
		{`"modalities.input.pdf": true`, catalog.Capabilities{"pdf.available": false}, dialect.RefCaller},
		{`"pdf.available": true`, catalog.Capabilities{"modalities.input.pdf": false}, dialect.RefCaller},
	} {
		c, err := api.Check(dialect.NewSnapshot(r), dialect.WithModel(view(x.overlay)), dialect.WithCapabilities(x.caller))
		if err != nil {
			t.Fatal(err)
		}
		is, ok := find(c.Compatibility, "messages[0].parts[1]", "")
		switch {
		case x.ref == "" && ok:
			t.Errorf("overlay %s, caller %v: %+v", x.overlay, x.caller, is)
		case x.ref != "" && (!ok || is.Scope != dialect.ScopeCaller || is.Source.Ref != x.ref):
			t.Errorf("overlay %s, caller %v: want %s, got %+v", x.overlay, x.caller, x.ref, c.Compatibility)
		}
	}
	// one set naming the fact twice, true and false, is refused
	if _, err := (catalog.Capabilities{"pdf.available": false, "modalities.input.pdf": true}).Apply(view(`"tools.function": true`)); err == nil {
		t.Error("contradictory spellings were taken")
	}
}

// The gateway policy of the README: drop optional settings the target does not take, refuse a request
// that would lose input, fill a limit the dialect requires from the catalog. NewRequest renders what the
// policy made; it never enforces the catalog's facts itself.
func TestGatewayPolicy(t *testing.T) {
	m := offerView(t, "amazon", "us.anthropic.claude-haiku-4-5-20251001-v1:0", "bedrock.anthropic_messages")
	api := lookupChat(t, "bedrock.anthropic_messages")
	learned := catalog.Capabilities{"request_fields.temperature": false}
	opts := []dialect.CheckOption{dialect.WithModel(m), dialect.WithCapabilities(learned)}
	base := dialect.WithBaseURL("https://bedrock-runtime.us-east-1.amazonaws.com")
	policy := func(c *dialect.Checked[neutral.Request]) ([]dialect.Action, error) {
		var ids []dialect.Action
		for _, is := range c.Issues() {
			switch {
			case is.Kind == dialect.Required && len(is.Actions) > 0 && is.Actions[0].Impact == dialect.ImpactInsertsLimit:
				ids = append(ids, is.Actions[0])
			case (is.Kind == dialect.Unsupported || is.Kind == dialect.Unrepresentable) && len(is.Actions) > 0 &&
				is.Actions[0].Impact == dialect.ImpactRemovesSetting:
				ids = append(ids, is.Actions[0])
			default:
				return nil, errors.New(is.Code + " at " + is.Path)
			}
		}
		return ids, nil
	}
	temp := 0.5
	r := &neutral.Request{Model: "x", Messages: hello(), Temperature: &temp}
	c, err := api.Check(dialect.NewSnapshot(r), opts...)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := policy(c)
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := c.Apply(ids...)
	if err != nil {
		t.Fatal(err)
	}
	req, _, err := api.NewRequest(context.Background(), fixed, base, dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(req.Body)
	if strings.Contains(string(b), "temperature") || !strings.Contains(string(b), `"max_tokens":`) || r.Temperature == nil || r.MaxOutputTokens != nil {
		t.Errorf("sent %s", b)
	}
	// input the target does not read is essential: the policy refuses
	png := neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte{1}}}
	img := &neutral.Request{Model: "x", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}, png}}}}
	learned["modalities.input.image"] = false
	c, err = api.Check(dialect.NewSnapshot(img), opts...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy(c); err == nil || !strings.Contains(err.Error(), "messages[0].parts[1]") {
		t.Errorf("the image: %v", err)
	}
	// NewRequest does not enforce the catalog: a caller that knowingly sends the image may
	max := 64
	img.MaxOutputTokens = &max
	if _, _, err := api.NewRequest(context.Background(), img, base, dialect.WithModel(m), dialect.WithCapabilities(learned)); err != nil {
		t.Errorf("a compatibility issue refused: %v", err)
	}
}

// NewRequest refuses what the dialect's format cannot carry or requires, with the same issues Check
// reports as Encoding, and renders nothing; a request without such issues is rendered as it is.
func TestNewRequestRefusesEncodingIssues(t *testing.T) {
	ctx := context.Background()
	api := lookupChat(t, "anthropic.messages")
	limit := 4096
	m := &catalog.Model{ID: "claude-x", Dialect: "anthropic.messages", Text: &catalog.Text{MaxOutputTokens: &limit}}
	req := &neutral.Request{Model: "claude-x", Messages: hello()}
	base := dialect.WithBaseURL("https://api.anthropic.com")
	var ie *dialect.IssueError
	hr, _, err := api.NewRequest(ctx, req, base)
	if !errors.As(err, &ie) || hr != nil || len(ie.Issues) != 1 || ie.Issues[0].Code != "max_tokens_required" || len(ie.Issues[0].Actions) != 0 {
		t.Fatalf("no limit known: %v", err)
	}
	_, _, err = api.NewRequest(ctx, req, base, dialect.WithModel(m))
	c, cerr := api.Check(dialect.NewSnapshot(req), dialect.WithModel(m))
	if !errors.As(err, &ie) || cerr != nil || len(ie.Issues) != 1 || len(c.Encoding) != 1 || ie.Issues[0].Code != c.Encoding[0].Code {
		t.Fatalf("a limit known: %v / %+v", err, c)
	}
	fixed, err := c.Apply(c.Encoding[0].Actions[0])
	if err != nil || *fixed.MaxOutputTokens != limit || req.MaxOutputTokens != nil {
		t.Fatalf("applied: %v %+v", err, fixed)
	}
	for _, target := range []string{"https://a.example", "https://b.example"} {
		hr, notes, err := api.NewRequest(ctx, fixed, dialect.WithBaseURL(target), dialect.WithModel(m), dialect.WithHeader("X-Trace", "1"))
		if err != nil || len(notes) != 0 || hr.URL.Host != target[len("https://"):] || hr.Header.Get("X-Trace") != "1" {
			t.Fatalf("%s: %v %v", target, notes, err)
		}
		b, _ := io.ReadAll(hr.Body)
		if !strings.Contains(string(b), `"max_tokens":4096`) {
			t.Errorf("body %s", b)
		}
	}
}

// Apply takes the IDs of its own check's actions only, in any order, atomically, and never changes the
// snapshot.
func TestApply(t *testing.T) {
	api := lookupChat(t, "anthropic.messages")
	limit := 4096
	lo, hi := json.Number("0"), json.Number("1")
	m := &catalog.Model{ID: "claude-x", Dialect: "anthropic.messages", Text: &catalog.Text{MaxOutputTokens: &limit},
		Constraints: []catalog.Constraint{{Target: "request_fields.temperature", Effect: "range", Min: &lo, Max: &hi}}}
	temp := 1.5
	r := &neutral.Request{Model: "claude-x", Temperature: &temp, Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "f", Arguments: []byte(`{}`)}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{Name: "f"}}}},
	}, Tools: []neutral.Tool{{Name: "f", Parameters: []byte(`{"type":"object"}`)}, {Freeform: true, Name: "g"}, {Name: "h"}}}
	before, _ := json.Marshal(r)
	snap := dialect.NewSnapshot(r)
	c, err := api.Check(snap, dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]dialect.Action{}
	for _, is := range c.Issues() {
		for _, a := range is.Actions {
			ids[is.Code+":"+a.Key] = a
		}
	}
	pair, freeform, clamp, remove := ids["tool_call_id_required:pair_ids"], ids["freeform_tool_unrepresentable:remove"],
		ids["field_out_of_range:clamp"], ids["field_out_of_range:remove"]
	if pair.ID == "" || freeform.ID == "" || clamp.ID == "" || remove.ID == "" {
		t.Fatalf("actions %v", ids)
	}
	// a coupled change: the call's id and every reference with it
	a, _ := c.Action(pair.ID)
	if len(a.Edits) != 2 || a.Impact != dialect.ImpactChangesToolIdentity {
		t.Errorf("pairing: %+v", a)
	}
	// any order, and the same ID twice, give one request
	x, err := c.Apply(pair, freeform, clamp, ids["max_tokens_required:set_limit"])
	if err != nil {
		t.Fatal(err)
	}
	y, err := c.Apply(ids["max_tokens_required:set_limit"], clamp, freeform, pair, pair)
	if err != nil || !reflect.DeepEqual(x, y) {
		t.Errorf("order: %v", err)
	}
	if len(x.Tools) != 2 || x.Tools[1].Name != "h" || *x.Temperature != 1 || x.Messages[1].Parts[0].ToolCall.ID == "" ||
		x.Messages[2].Parts[0].ToolResult.CallID != x.Messages[1].Parts[0].ToolCall.ID {
		t.Errorf("applied: %+v", x)
	}
	if after, _ := json.Marshal(r); !bytes.Equal(before, after) || snap.Request() != r {
		t.Error("the snapshot changed")
	}
	// alternatives of one issue contradict each other: nothing is applied
	if out, err := c.Apply(clamp, remove); err == nil || out != nil {
		t.Errorf("contradicting actions: %v", err)
	}
	// an action of another check, even one of the same ID on the same request, or of none, is an error
	other, err := api.Check(snap, dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	same, ok := other.Action(clamp.ID)
	if !ok {
		t.Fatal("the other check offers no action of that ID")
	}
	if _, err := other.Apply(clamp); err == nil {
		t.Error("an action of another check was applied")
	}
	if _, err := c.Apply(same); err == nil {
		t.Error("the other check's action of the same ID was applied")
	}
	forged := clamp
	forged.Edits = []dialect.Edit{{Path: "model", Op: dialect.EditSet, After: json.RawMessage(`"x"`)}}
	if out, err := c.Apply(forged); err != nil || out.Model != r.Model || *out.Temperature != 1 {
		t.Errorf("an action's edits are the check's, whatever the copy given says: %v", err)
	}
	if _, err := c.Apply(dialect.Action{ID: clamp.ID, Edits: clamp.Edits}); err == nil {
		t.Error("an action of no check was applied")
	}
	// an action handed out is the caller's copy: changing its edits in place changes nothing of the check's
	held := c.Encoding[0].Actions[0]
	for _, is := range c.Issues() {
		if is.Code == "field_out_of_range" {
			held = is.Actions[1] // clamp
		}
	}
	held.Edits[0].Path = "model"
	held.Edits[0].After[0] = '9'
	if out, err := c.Apply(held); err != nil || out.Model != r.Model || *out.Temperature != 1 {
		t.Errorf("changed in place: %v %+v", err, out)
	}
	if again, _ := c.Action(clamp.ID); again.Edits[0].Path != "temperature" || string(again.Edits[0].After) != "1" {
		t.Errorf("the check's action changed: %+v", again.Edits)
	}
	if _, err := c.Apply(dialect.Action{ID: "nothing@here:remove"}); err == nil {
		t.Error("an action of no ID of this check was applied")
	}
	if out, err := c.Apply(); err != nil || out != r {
		t.Errorf("no action: %v", err)
	}
	// the result checks again: what was resolved is gone
	again, err := api.Check(dialect.NewSnapshot(x), dialect.WithModel(m))
	if err != nil || !again.OK() {
		t.Errorf("checked again: %v %+v", err, again.Issues())
	}
}

// Checking a long conversation for several candidates copies none of it: what a check allocates does
// not grow with the history.
func TestCheckCopiesNothing(t *testing.T) {
	api := lookupChat(t, "anthropic.messages")
	limit := 4096
	m := &catalog.Model{ID: "claude-x", Dialect: "anthropic.messages", Text: &catalog.Text{MaxOutputTokens: &limit}}
	conv := func(n int) *dialect.Snapshot[neutral.Request] {
		r := &neutral.Request{Model: "claude-x", MaxOutputTokens: &limit}
		for i := 0; i < n; i++ {
			r.Messages = append(r.Messages, neutral.Message{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"},
				{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: bytes.Repeat([]byte{1}, 1024)}}}},
				neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hello"}}})
		}
		return dialect.NewSnapshot(r)
	}
	short, long := conv(2), conv(200)
	allocs := func(s *dialect.Snapshot[neutral.Request]) float64 {
		return testing.AllocsPerRun(20, func() {
			if _, err := api.Check(s, dialect.WithModel(m)); err != nil {
				t.Fatal(err)
			}
		})
	}
	if a, b := allocs(short), allocs(long); b > a {
		t.Errorf("a check of 2 turns allocates %v, of 200 turns %v", a, b)
	}
}

// A response writer refuses content its dialect cannot carry unless the caller allowed its code, before
// writing any of it.
func TestResponseLoss(t *testing.T) {
	api := lookupChat(t, "openai.chat_completions")
	cite := neutral.Citation{Type: "url", URL: "https://example.com", Title: "Example"}
	resp := &neutral.Response{ID: "r", Model: "m", StopReason: neutral.StopEnd, Parts: []neutral.Part{
		{Type: neutral.PartText, Origin: "anthropic.messages", Text: "Hi", Citations: []neutral.Citation{cite}}}}
	h := http.Header{}
	var ie *dialect.IssueError
	if b, _, err := api.EncodeResponse(h, resp); !errors.As(err, &ie) || b != nil || len(h) != 0 {
		t.Fatalf("citations lost: %v", err)
	}
	codes := map[string]bool{}
	for _, is := range ie.Issues {
		codes[is.Code] = true
		if is.Kind != dialect.Unrepresentable || len(is.Actions) != 0 {
			t.Errorf("loss %+v", is)
		}
	}
	if !codes["citations"] {
		t.Fatalf("codes %v", codes)
	}
	allow := make([]string, 0, len(codes))
	for c := range codes {
		allow = append(allow, c)
	}
	b, lost, err := api.EncodeResponse(h, resp, dialect.WithResponseLoss(allow...))
	if err != nil || len(b) == 0 || len(lost) != len(ie.Issues) {
		t.Fatalf("allowed: %v %v", err, lost)
	}

	// a stream: the event that would lose the citation is refused, and none of it written
	var out bytes.Buffer
	sw := api.NewStreamWriter(&out, describe(t, api))
	events := []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}},
		{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartText, Origin: "anthropic.messages"}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "Hi"}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Citation: &cite}}}
	var werr error
	n := 0
	for _, e := range events {
		before := out.Len()
		if werr = sw.Write(e); werr != nil {
			if out.Len() != before {
				t.Error("the refused event was written")
			}
			break
		}
		n++
	}
	if !errors.As(werr, &ie) || n != 3 || ie.Issues[0].Code != "citations" {
		t.Errorf("stream: wrote %d events, %v", n, werr)
	}
	if sw.Write(events[0]) == nil {
		t.Error("a refused stream took more events")
	}
	// allowed, the stream goes on and lists the loss
	out.Reset()
	sw = api.NewStreamWriter(&out, describe(t, api), dialect.WithResponseLoss("citations"))
	for _, e := range append(events, neutral.Event{Type: neutral.EventPartEnd, Index: 0}, neutral.Event{Type: neutral.EventEnd,
		Response: &neutral.Response{StopReason: neutral.StopEnd}}) {
		if err := sw.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := sw.Close(); err != nil || len(sw.Losses()) == 0 || !strings.Contains(out.String(), "Hi") {
		t.Errorf("allowed stream: %v %v %s", err, sw.Losses(), out.String())
	}
}
