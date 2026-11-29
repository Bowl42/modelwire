// Package generatecontent is the codec of the Gemini API's generateContent and streamGenerateContent
// methods (google.generate_content).
//
// Wire format from the publisher's documentation:
//   - https://aistudio.google.com/api-reference/generate-content/generate-content.md (request, response,
//     Content, Part, Tool, Candidate, UsageMetadata)
//   - https://aistudio.google.com/api-reference/generate-content/stream-generate-content.md (alt=sse)
//   - https://aistudio.google.com/docs/api-errors.md?generate-content=true (error body, status codes)
//   - https://aistudio.google.com/docs/thinking.md?generate-content=true (thinkingConfig)
//   - https://aistudio.google.com/docs/thought-signatures.md?generate-content=true (signatures, the
//     validator-skipping signature for calls the model did not make, streamed signatures)
//   - https://aistudio.google.com/docs/function-calling.md?generate-content=true (ids, modes,
//     multimodal function responses)
//   - https://aistudio.google.com/docs/google-search.md?generate-content=true (groundingMetadata,
//     per-query billing), .../maps-grounding.md, .../code-execution.md, .../media-resolution.md,
//     .../flex-inference.md and .../priority-inference.md (service_tier)
//   - https://aistudio.google.com/docs/speech-generation.md (audio output: responseModalities,
//     speechConfig, responseFormat.audio; the mimeType values' table is in audio.go)
package generatecontent

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "google.generate_content"

// APIVersion is the API version the encoder puts in the path.
const APIVersion = "v1beta"

// skipSignature is the documented thought signature that lets a function call the model did not make
// (one from another model's history) pass the signature check.
const skipSignature = "skip_thought_signature_validator"

type codec struct{}

// GenerateContent is the Gemini generateContent API (google.generate_content).
var GenerateContent = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// ---------------------------------------------------------------- paths

// path is the request path for a model: v1beta/models/{model}:generateContent, or
// :streamGenerateContent?alt=sse when streaming. A model naming its own collection (tunedModels/x)
// keeps it.
func path(model string, stream bool) string {
	res := model
	if !strings.Contains(res, "/") {
		res = "models/" + res
	}
	if stream {
		return APIVersion + "/" + res + ":streamGenerateContent?alt=sse"
	}
	return APIVersion + "/" + res + ":generateContent"
}

// parsePath reads the model and the stream flag from a request path.
func parsePath(p string) (model string, stream bool) {
	model, method := gc.ParsePath(p)
	return model, method == "streamGenerateContent"
}

// ---------------------------------------------------------------- requests

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("model: generateContent names the model in the path")
	}
	m := opt.Model
	e := &encoder{model: m, freeform: freeformCalls(r.Messages)}
	headers := wire.FeatureHeaders(Name, r, opt, nil)
	ex := copyMap(r.Extra.Of(Name))
	var b obj
	contents, err := e.contents(r.Messages)
	if err != nil {
		return nil, err
	}
	b.set("contents", contents)
	if len(r.System) > 0 {
		var sys []neutral.Part
		for _, p := range r.System {
			if p.Type == neutral.PartText { // CheckRequest reports the others
				sys = append(sys, p)
			}
		}
		ps, err := e.parts("system", sys)
		if err != nil {
			return nil, err
		}
		b.set("systemInstruction", map[string]any{"parts": ps})
	}
	if len(r.Tools) > 0 {
		ts, err := e.tools(r.Tools)
		if err != nil {
			return nil, err
		}
		if len(ts) > 0 {
			b.set("tools", ts)
		}
	}
	var tc obj
	if c := r.ToolChoice; c != nil {
		var fcc obj
		switch c.Mode {
		case neutral.ToolAuto:
			fcc.set("mode", "AUTO")
		case neutral.ToolNone:
			fcc.set("mode", "NONE")
		case neutral.ToolRequired:
			fcc.set("mode", "ANY")
		case neutral.ToolNamed:
			fcc.set("mode", "ANY")
			fcc.set("allowedFunctionNames", []string{c.Name})
		}
		if !fcc.empty() {
			tc.set("functionCallingConfig", &fcc)
		}
	}
	tc.merge(takeRem(ex, "toolConfig"))
	if !tc.empty() {
		b.set("toolConfig", &tc)
	}
	thinking, err := wire.EncodeThinking(opt.For(Name), "generationConfig", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	gc := generationConfig(r, m, remObject(takeRem(ex, "generationConfig")), thinking)
	if !gc.empty() {
		b.set("generationConfig", gc)
	}
	if r.ServiceMode == "flex" || r.ServiceMode == "priority" {
		b.set("serviceTier", r.ServiceMode)
	}
	if r.Store != nil {
		b.set("store", *r.Store)
	}
	if len(r.Metadata) > 0 || r.User != "" {
		labels := map[string]string{}
		for k, v := range r.Metadata {
			labels[k] = v
		}
		if r.User != "" {
			labels["safety_identifier"] = r.User
		}
		b.set("labels", labels)
	}
	b.merge(rest(wirejson.Object(ex)))
	return wire.WithHeaders(&wire.Outbound{Method: "POST", Path: path(r.Model, r.Stream),
		Headers: wire.JSONHeader(), Body: body.Bytes(b.bytes())}, headers), nil
}

// hasCache reports whether a request sets a cache breakpoint anywhere.
func hasCache(r *neutral.Request) bool {
	if partsCache(r.System) {
		return true
	}
	for _, t := range r.Tools {
		if t.Cache != nil {
			return true
		}
	}
	for _, m := range r.Messages {
		if partsCache(m.Parts) {
			return true
		}
	}
	return false
}

func partsCache(ps []neutral.Part) bool {
	for _, p := range ps {
		if p.Cache != nil || p.ToolResult != nil && partsCache(p.ToolResult.Content) {
			return true
		}
	}
	return false
}

// generationConfig renders sampling, output format, audio output and the thinking fields (paths in
// generationConfig), merged with the kept fields.
func generationConfig(r *neutral.Request, m *catalog.Model, kept wirejson.Object, thinking []wire.ThinkingField) *obj {
	var gc obj
	if r.Temperature != nil {
		gc.set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		gc.set("topP", *r.TopP)
	}
	if r.TopK != nil {
		gc.set("topK", *r.TopK)
	}
	if r.MaxOutputTokens != nil {
		gc.set("maxOutputTokens", *r.MaxOutputTokens)
	}
	if len(r.Stop) > 0 {
		gc.set("stopSequences", r.Stop)
	}
	if r.Seed != nil {
		gc.set("seed", *r.Seed)
	}
	if o := r.Output; o != nil {
		switch o.Type {
		case "json_schema":
			gc.set("responseMimeType", "application/json")
			if len(o.Schema) > 0 {
				if old, ok := kept["responseSchema"]; ok && jsonEqual(old, o.Schema) {
					gc.set("responseSchema", old)
				} else {
					gc.set("responseJsonSchema", o.Schema)
				}
			}
			delete(kept, "responseSchema")
		case "json":
			gc.set("responseMimeType", "application/json")
		case "text":
			gc.set("responseMimeType", "text/plain")
		}
	}
	var tb wirejson.Builder
	for _, f := range thinking {
		tb.SetPath(f.Path, f.Value)
	}
	if o, err := wirejson.Parse(tb.Bytes()); err == nil {
		names := make([]string, 0, len(o))
		for k := range o {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			gc.set(k, o[k])
		}
	}
	encodeAudio(&gc, r, m)
	gc.merge(rest(kept))
	return &gc
}

// answers reports whether a message answers calls: a tool message, or a user message of tool results
// only.
func answers(m neutral.Message) bool {
	if m.Role == neutral.RoleTool {
		return true
	}
	if m.Role != neutral.RoleUser || len(m.Parts) == 0 {
		return false
	}
	for _, p := range m.Parts {
		if p.Type != neutral.PartToolResult {
			return false
		}
	}
	return true
}

// contents renders the conversation: a tool message becomes user content, joined to the user content
// before it, so a turn's function responses go together in one content, as the API expects parallel
// calls answered. A user message after them is a content of its own: what is sent is what the request
// says.
func (e *encoder) contents(ms []neutral.Message) ([]json.RawMessage, error) {
	type turn struct {
		role  string
		parts []neutral.Part
		paths []string
		from  []int
		extra map[string]json.RawMessage
	}
	var turns []turn
	for i, m := range ms {
		if m.Role == neutral.RoleSystem {
			continue // CheckRequest reports it
		}
		role := "user"
		if m.Role == neutral.RoleAssistant {
			role = "model"
		}
		var paths []string
		for j := range m.Parts {
			paths = append(paths, fmt.Sprintf("messages[%d].parts[%d]", i, j))
		}
		if n := len(turns); n > 0 && role == "user" && turns[n-1].role == "user" && answers(m) {
			ps := turns[n-1].parts
			turns[n-1].parts = append(ps[:len(ps):len(ps)], m.Parts...) // a copy: never the request's array
			turns[n-1].paths = append(turns[n-1].paths, paths...)
			turns[n-1].from = append(turns[n-1].from, i)
			continue
		}
		turns = append(turns, turn{role: role, parts: m.Parts, paths: paths, from: []int{i}, extra: m.Extra.Of(Name)})
	}
	out := make([]json.RawMessage, 0, len(turns))
	for _, t := range turns {
		ps, err := e.turnParts(t.paths, t.role, t.parts)
		if err != nil {
			return nil, err
		}
		ex := copyMap(t.extra)
		var b obj
		if role, ok := ex["role"]; ok {
			b.set("role", role)
			delete(ex, "role")
		} else {
			b.set("role", t.role)
		}
		b.set("parts", ps)
		b.merge(rest(wirejson.Object(ex)))
		out = append(out, b.bytes())
	}
	return out, nil
}

// turnParts renders a turn's parts. With a model, the first function call of a model turn that came
// from elsewhere gets the validator-skipping signature: Gemini 3 and later reject a turn whose first
// call has no signature.
func (e *encoder) turnParts(paths []string, role string, parts []neutral.Part) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	first := true
	for i, p := range parts {
		b, err := e.part(paths[i], p)
		if err != nil {
			return nil, err
		}
		if b == nil {
			continue
		}
		if p.Type == neutral.PartToolCall && role == "model" && first {
			first = false
			if e.model != nil && p.Origin != Name {
				b = mergeRaw(b, mustJSON(map[string]string{"thoughtSignature": skipSignature}))
			}
		}
		out = append(out, b)
	}
	return out, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	o, err := parse(w.Body)
	if err != nil {
		return nil, err
	}
	model, stream := parsePath(w.Path)
	r := &neutral.Request{Model: model, Stream: stream}
	if r.Model == "" {
		var s string
		if raw, ok := o["model"]; ok && json.Unmarshal(raw, &s) == nil {
			r.Model = strings.TrimPrefix(s, "models/")
		}
	}
	var contents []json.RawMessage
	if _, err := o.Take("contents", &contents); err != nil {
		return nil, fmt.Errorf("contents: %w", err)
	}
	for i, raw := range contents {
		ms, err := decodeContent(raw)
		if err != nil {
			return nil, fmt.Errorf("contents[%d]: %w", i, err)
		}
		r.Messages = append(r.Messages, ms...)
	}
	if raw, ok := o["systemInstruction"]; ok {
		if sys, ok := decodeSystem(raw); ok {
			r.System = sys
			delete(o, "systemInstruction")
		}
	}
	var tools []json.RawMessage
	if _, err := o.Take("tools", &tools); err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	if r.Tools, err = decodeTools(tools); err != nil {
		return nil, err
	}
	if raw, ok := o.TakeRaw("toolConfig"); ok {
		tc, err := parse(raw)
		if err != nil {
			return nil, fmt.Errorf("toolConfig: %w", err)
		}
		if fr, ok := tc["functionCallingConfig"]; ok {
			if choice, ok := decodeChoice(fr); ok {
				r.ToolChoice = choice
				delete(tc, "functionCallingConfig")
			}
		}
		if rem := rest(tc); rem != nil {
			r.Extra.Set(Name, "toolConfig", rem)
		}
	}
	if raw, ok := o.TakeRaw("generationConfig"); ok {
		rem, err := decodeGenerationConfig(raw, r)
		if err != nil {
			return nil, fmt.Errorf("generationConfig: %w", err)
		}
		if rem != nil {
			r.Extra.Set(Name, "generationConfig", rem)
		}
	}
	if raw, ok := o["serviceTier"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil && (s == "flex" || s == "priority") {
			r.ServiceMode = s
			delete(o, "serviceTier")
		}
	}
	var store bool
	if raw, ok := o["store"]; ok && json.Unmarshal(raw, &store) == nil {
		r.Store = &store
		delete(o, "store")
	}
	if raw, ok := o["labels"]; ok {
		var labels map[string]string
		if json.Unmarshal(raw, &labels) == nil {
			delete(o, "labels")
			for k, v := range labels {
				if k == "safety_identifier" {
					r.User = v
					continue
				}
				if r.Metadata == nil {
					r.Metadata = map[string]string{}
				}
				r.Metadata[k] = v
			}
		}
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

// decodeContent reads one Content; user content holding function responses splits into a tool
// message for them and user messages for the rest, in order.
func decodeContent(raw json.RawMessage) ([]neutral.Message, error) {
	o, err := parse(raw)
	if err != nil {
		return nil, err
	}
	var rawParts []json.RawMessage
	if _, err := o.Take("parts", &rawParts); err != nil {
		return nil, fmt.Errorf("parts: %w", err)
	}
	parts, err := decodeParts(rawParts)
	if err != nil {
		return nil, err
	}
	wireRole := ""
	if r, ok := o["role"]; ok {
		_ = json.Unmarshal(r, &wireRole)
	}
	switch wireRole {
	case "user", "":
		delete(o, "role")
	case "model":
		delete(o, "role")
		m := neutral.Message{Role: neutral.RoleAssistant, Parts: parts}
		if r := o.Rest(); r != nil {
			m.Extra = neutral.Extra{Name: r}
		}
		return []neutral.Message{m}, nil
	}
	// a role this package does not know stays in Extra
	var out []neutral.Message
	for _, p := range parts {
		want := neutral.RoleUser
		if p.Type == neutral.PartToolResult {
			want = neutral.RoleTool
		}
		if n := len(out); n > 0 && out[n-1].Role == want {
			out[n-1].Parts = append(out[n-1].Parts, p)
		} else {
			out = append(out, neutral.Message{Role: want, Parts: []neutral.Part{p}})
		}
	}
	if len(out) == 0 {
		out = []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{}}}
	}
	if r := o.Rest(); r != nil {
		out[0].Extra = neutral.Extra{Name: r}
	}
	return out, nil
}

// decodeSystem reads systemInstruction when it is text parts only.
func decodeSystem(raw json.RawMessage) ([]neutral.Part, bool) {
	o, err := parse(raw)
	if err != nil {
		return nil, false
	}
	var rawParts []json.RawMessage
	if _, err := o.Take("parts", &rawParts); err != nil || len(o) > 0 {
		return nil, false
	}
	parts, err := decodeParts(rawParts)
	if err != nil {
		return nil, false
	}
	for _, p := range parts {
		if p.Type != neutral.PartText || p.Extra != nil || p.Signature != "" {
			return nil, false
		}
	}
	return parts, true
}

func decodeChoice(raw json.RawMessage) (*neutral.ToolChoice, bool) {
	o, err := parse(raw)
	if err != nil {
		return nil, false
	}
	mode := o.String("mode")
	var names []string
	_, _ = o.Take("allowedFunctionNames", &names)
	if len(o) > 0 {
		return nil, false
	}
	switch {
	case mode == "AUTO" && names == nil:
		return &neutral.ToolChoice{Mode: neutral.ToolAuto}, true
	case mode == "NONE" && names == nil:
		return &neutral.ToolChoice{Mode: neutral.ToolNone}, true
	case mode == "ANY" && names == nil:
		return &neutral.ToolChoice{Mode: neutral.ToolRequired}, true
	case mode == "ANY" && len(names) == 1:
		return &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: names[0]}, true
	}
	return nil, false
}

// decodeGenerationConfig takes the modeled fields into r and returns the rest.
func decodeGenerationConfig(raw json.RawMessage, r *neutral.Request) (json.RawMessage, error) {
	gc, err := parse(raw)
	if err != nil {
		return nil, err
	}
	var f float64
	if ok, _ := gc.Take("temperature", &f); ok {
		v := f
		r.Temperature = &v
	}
	if ok, _ := gc.Take("topP", &f); ok {
		v := f
		r.TopP = &v
	}
	var n int
	if ok, _ := gc.Take("topK", &n); ok {
		v := n
		r.TopK = &v
	}
	if ok, _ := gc.Take("maxOutputTokens", &n); ok {
		v := n
		r.MaxOutputTokens = &v
	}
	_, _ = gc.Take("stopSequences", &r.Stop)
	var seed int64
	if ok, _ := gc.Take("seed", &seed); ok {
		r.Seed = &seed
	}
	if tr, ok := gc["thinkingConfig"]; ok {
		// the API takes snake_case names too; the registry's paths are the reference's lowerCamelCase
		if tc, err := parse(tr); err == nil && len(tc) > 0 {
			gc["thinkingConfig"] = rest(tc)
		}
	}
	r.Thinking = wire.DecodeThinking(Name, "generationConfig", gc)
	var mime string
	if raw, ok := gc["responseMimeType"]; ok {
		_ = json.Unmarshal(raw, &mime)
	}
	jsonSchema, hasJSON := gc["responseJsonSchema"]
	oldSchema, hasOld := gc["responseSchema"]
	switch {
	case mime == "application/json" && hasJSON:
		r.Output = &neutral.OutputFormat{Type: "json_schema", Schema: jsonSchema}
		delete(gc, "responseMimeType")
		delete(gc, "responseJsonSchema")
	case mime == "application/json" && hasOld:
		// the OpenAPI-subset schema: the neutral form carries it, the kept field says where it came
		r.Output = &neutral.OutputFormat{Type: "json_schema", Schema: oldSchema}
		delete(gc, "responseMimeType")
	case mime == "application/json":
		r.Output = &neutral.OutputFormat{Type: "json"}
		delete(gc, "responseMimeType")
	case mime == "text/plain" && !hasJSON && !hasOld:
		r.Output = &neutral.OutputFormat{Type: "text"}
		delete(gc, "responseMimeType")
	}
	decodeAudio(gc, r)
	return rest(gc), nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, stream := parsePath(w.Path)
	if model == "" {
		var p struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(w.Body, &p); err != nil {
			return wire.Peek{}, err
		}
		model = strings.TrimPrefix(p.Model, "models/")
	}
	if model == "" {
		return wire.Peek{}, fmt.Errorf("no model in the path %q", w.Path)
	}
	return wire.Peek{Model: model, Stream: stream}, nil
}

// ---------------------------------------------------------------- responses

// Content filtering, as the GenerateContentResponse reference documents it
// (https://aistudio.google.com/api-reference/generate-content, checked 2026-11-22), is part of a
// successful answer, never an error status, and is read as a stop, not an error (as Interactions reads a
// blocked interaction's status): the answer is billed (it carries usageMetadata), which an error would
// not carry, and it is forwarded as it came.
//
//   - A blocked prompt: promptFeedback.blockReason set ("If set, the prompt was blocked and no candidates
//     are returned"), whatever its value (SAFETY, OTHER, BLOCKLIST, PROHIBITED_CONTENT, IMAGE_SAFETY), is
//     StopContentFilter with StopDetail the blockReason, the answer having no parts.
//   - A candidate stopped by a filter: the finish reasons stopReasons maps to StopContentFilter, those the
//     reference describes as content flagged or generation stopped for policy, safety or content (SAFETY,
//     RECITATION, LANGUAGE, BLOCKLIST, PROHIBITED_CONTENT, SPII, the IMAGE_ ones but NO_IMAGE, ESCALATION,
//     PUP_LIMITED_DISABLED): the same set the Interactions API lists as its "generation blocked" codes,
//     with StopDetail the finishReason. The parts generated before the stop are the answer's.
//
// The stream decoder, the stream scanner (Facts: a chunk with either is Complete, Error nil) and the body
// scanner read both the same way.
var stopReasons = map[string]neutral.StopReason{
	"STOP": neutral.StopEnd, "MAX_TOKENS": neutral.StopMaxTokens, "CONTINUATION": neutral.StopPause,
	"SAFETY": neutral.StopContentFilter, "RECITATION": neutral.StopContentFilter, "LANGUAGE": neutral.StopContentFilter,
	"BLOCKLIST": neutral.StopContentFilter, "PROHIBITED_CONTENT": neutral.StopContentFilter,
	"SPII": neutral.StopContentFilter, "IMAGE_SAFETY": neutral.StopContentFilter, "IMAGE_OTHER": neutral.StopContentFilter,
	"IMAGE_PROHIBITED_CONTENT": neutral.StopContentFilter, "IMAGE_RECITATION": neutral.StopContentFilter,
	"ESCALATION": neutral.StopContentFilter, "PUP_LIMITED_DISABLED": neutral.StopContentFilter,
}

// wireStops is the finish reason written for a neutral reason when the wire value is not known.
var wireStops = map[neutral.StopReason]string{
	neutral.StopEnd: "STOP", neutral.StopSequence: "STOP", neutral.StopToolCall: "STOP",
	neutral.StopMaxTokens: "MAX_TOKENS", neutral.StopContextFull: "MAX_TOKENS", neutral.StopPause: "CONTINUATION",
	neutral.StopContentFilter: "SAFETY", neutral.StopRefusal: "SAFETY", neutral.StopOther: "OTHER",
}

// stopReason maps a finish reason; a stop with a function call means the model waits for results.
func stopReason(s string, calls bool) neutral.StopReason {
	if s == "" {
		return ""
	}
	r, ok := stopReasons[s]
	if !ok {
		r = neutral.StopOther
	}
	if r == neutral.StopEnd && calls {
		r = neutral.StopToolCall
	}
	return r
}

func wireStop(r neutral.StopReason, detail string, calls bool) string {
	if detail != "" && stopReason(detail, calls) == r {
		return detail
	}
	if s, ok := wireStops[r]; ok {
		return s
	}
	return "OTHER"
}

func hasCall(ps []neutral.Part) bool {
	for _, p := range ps {
		if p.Type == neutral.PartToolCall {
			return true
		}
	}
	return false
}

func (codec) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	body := wr.Body
	o, err := parse(body)
	if err != nil {
		return nil, err
	}
	if _, ok := o["error"]; ok {
		return nil, fmt.Errorf("the body is an error: %s", body)
	}
	r := &neutral.Response{Origin: Name, Parts: []neutral.Part{}} // no parts is an empty list, as the other decoders give it
	if raw, ok := o["responseId"]; ok && json.Unmarshal(raw, &r.ID) == nil {
		delete(o, "responseId")
	}
	if raw, ok := o["modelVersion"]; ok && json.Unmarshal(raw, &r.Model) == nil {
		delete(o, "modelVersion")
	}
	var grounding json.RawMessage
	if raw, ok := o.TakeRaw("candidates"); ok {
		c, err := decodeCandidates(raw)
		if err != nil {
			return nil, err
		}
		r.Parts, r.StopReason, r.StopDetail, grounding = c.parts, c.stop, c.detail, c.grounding
		r.Extra.Set(Name, "candidates", c.kept)
	}
	if br := blockReason(o["promptFeedback"]); br != "" && r.StopReason == "" {
		r.StopReason, r.StopDetail = neutral.StopContentFilter, br // a blocked prompt, whatever its reason
	}
	if raw, ok := o.TakeRaw("usageMetadata"); ok {
		u, mode, err := decodeUsage(raw)
		if err != nil {
			return nil, fmt.Errorf("usageMetadata: %w", err)
		}
		u.ToolUses = groundingUses(grounding, nil)
		u.Raw = raw
		r.Usage, r.ServiceMode = u, mode
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

// blockReason is a promptFeedback's blockReason; empty where there is none.
func blockReason(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var pf struct {
		BlockReason string `json:"blockReason"`
	}
	_ = json.Unmarshal(raw, &pf)
	return pf.BlockReason
}

type candidates struct {
	parts     []neutral.Part
	stop      neutral.StopReason
	detail    string
	grounding json.RawMessage
	// kept is the candidates array with the first candidate's parts and finish reason taken out
	kept json.RawMessage
}

// decodeCandidates reads the first candidate; the others are kept whole.
func decodeCandidates(raw json.RawMessage) (candidates, error) {
	var c candidates
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return c, fmt.Errorf("candidates: %w", err)
	}
	if len(list) == 0 {
		c.kept = raw
		return c, nil
	}
	cand, err := parse(list[0])
	if err != nil {
		return c, fmt.Errorf("candidates[0]: %w", err)
	}
	if cr, ok := cand["content"]; ok {
		content, err := parse(cr)
		if err != nil {
			return c, fmt.Errorf("candidates[0].content: %w", err)
		}
		var rawParts []json.RawMessage
		if _, err := content.Take("parts", &rawParts); err != nil {
			return c, fmt.Errorf("candidates[0].content.parts: %w", err)
		}
		if c.parts, err = decodeParts(rawParts); err != nil {
			return c, fmt.Errorf("candidates[0].content: %w", err)
		}
		answerOrigin(c.parts)
		cand["content"] = mustJSON(map[string]json.RawMessage(content))
	}
	fr := cand.String("finishReason")
	c.stop, c.detail = stopReason(fr, hasCall(c.parts)), fr
	c.grounding = cand["groundingMetadata"]
	citations(c.parts, c.grounding, cand["citationMetadata"], true)
	list[0] = mustJSON(map[string]json.RawMessage(cand))
	c.kept = mustJSON(list)
	return c, nil
}

// answerOrigin marks the text parts of an answer as this dialect's: the model wrote them here, and the
// answer may give them this dialect's opaque data (a thoughtSignature, citations in its own form). A stream
// opens each text part before it knows whether a later chunk signs or cites it, so every answer's text
// is marked alike, whole or streamed; text a caller writes in a request has no origin.
func answerOrigin(parts []neutral.Part) {
	for i := range parts {
		if parts[i].Type == neutral.PartText {
			parts[i].Origin = Name
		}
	}
}

// citations puts grounding supports and citation sources on the text parts they cite, where the part
// is clear: the support names it (segment.partIndex) or the answer has one text part. Offsets are the
// API's, in bytes of the part's text.
//
// whole says parts are all the answer's: a support without segment.partIndex, and a citation source
// (which names no part), are placed only then, on the answer's one text part. The reference gives
// partIndex as a plain integer, so an absent one is ambiguous: a 0 that proto3 JSON leaves out, or a
// support naming no part. It is not read as 0: an answer whose part 0 is a thought (thinking models
// answer thought first) would have its supports put on the thought, or on no text part. startIndex is
// read as 0 when absent: it is an offset within a part already chosen, where a missing 0 is the only
// reading that names an offset at all, and a wrong one moves a citation within its text rather than to
// another part.
func citations(parts []neutral.Part, grounding, citation json.RawMessage, whole bool) {
	only := -1
	for i, p := range parts {
		if p.Type == neutral.PartText {
			if only >= 0 {
				only = -2
				break
			}
			only = i
		}
	}
	if !whole {
		only = -1
	}
	add := func(i int, c neutral.Citation) {
		if i >= 0 && i < len(parts) && parts[i].Type == neutral.PartText {
			parts[i].Citations = append(parts[i].Citations, c)
			parts[i].Origin = Name
		}
	}
	if grounding != nil {
		var g struct {
			Chunks []struct {
				Web  *struct{ URI, Title string } `json:"web"`
				Maps *struct{ URI, Title string } `json:"maps"`
				Ctx  *struct{ URI, Title string } `json:"retrievedContext"`
			} `json:"groundingChunks"`
			Supports []json.RawMessage `json:"groundingSupports"`
		}
		_ = json.Unmarshal(grounding, &g)
		for _, sr := range g.Supports {
			var s struct {
				Segment struct {
					PartIndex  *int   `json:"partIndex"`
					StartIndex *int   `json:"startIndex"`
					EndIndex   *int   `json:"endIndex"`
					Text       string `json:"text"`
				} `json:"segment"`
				Chunks []int `json:"groundingChunkIndices"`
			}
			if json.Unmarshal(sr, &s) != nil {
				continue
			}
			pi := only
			if s.Segment.PartIndex != nil {
				pi = *s.Segment.PartIndex
			}
			for _, ci := range s.Chunks {
				if ci < 0 || ci >= len(g.Chunks) {
					continue
				}
				ch := g.Chunks[ci]
				src := ch.Web
				if src == nil {
					src = ch.Maps
				}
				if src == nil {
					src = ch.Ctx
				}
				if src == nil || src.URI == "" {
					continue
				}
				start := 0
				if s.Segment.StartIndex != nil {
					start = *s.Segment.StartIndex
				}
				add(pi, neutral.Citation{Type: "url", URL: src.URI, Title: src.Title, CitedText: s.Segment.Text,
					Start: &start, End: s.Segment.EndIndex, Raw: sr})
			}
		}
	}
	if citation != nil && only >= 0 {
		var cm struct {
			Sources []json.RawMessage `json:"citationSources"`
		}
		_ = json.Unmarshal(citation, &cm)
		for _, sr := range cm.Sources {
			var s struct {
				Start *int   `json:"startIndex"`
				End   *int   `json:"endIndex"`
				URI   string `json:"uri"`
			}
			if json.Unmarshal(sr, &s) == nil && s.URI != "" {
				add(only, neutral.Citation{Type: "url", URL: s.URI, Start: s.Start, End: s.End, Raw: sr})
			}
		}
	}
}

// groundingUses counts billed grounding from groundingMetadata, by the catalog's price meters:
// grounded prompts (Gemini 2.5) and unique non-empty search queries (Gemini 3 and later). Queries
// count for Maps when only Maps sources grounded the answer. seen collects queries across stream
// chunks.
func groundingUses(grounding json.RawMessage, seen map[string]bool) map[string]int {
	if grounding == nil {
		if len(seen) == 0 {
			return nil
		}
	}
	var g struct {
		Queries []string                     `json:"webSearchQueries"`
		Chunks  []map[string]json.RawMessage `json:"groundingChunks"`
	}
	_ = json.Unmarshal(grounding, &g)
	if seen == nil {
		seen = map[string]bool{}
	}
	for _, q := range g.Queries {
		if strings.TrimSpace(q) != "" {
			seen[q] = true
		}
	}
	web, maps := false, false
	for _, c := range g.Chunks {
		web = web || c["web"] != nil || c["image"] != nil
		maps = maps || c["maps"] != nil
	}
	return groundingCount(web, maps, len(seen))
}

// groundingCount is groundingUses of grounding by web (or image) and Maps sources and queries unique
// queries.
func groundingCount(web, maps bool, queries int) map[string]int {
	out := map[string]int{}
	switch {
	case maps && !web:
		out["google_maps_grounded_prompts"] = 1
		if queries > 0 {
			out["google_maps_queries"] = queries
		}
	case web || queries > 0:
		out["google_search_grounded_prompts"] = 1
		if queries > 0 {
			out["google_search_queries"] = queries
		}
		if maps {
			out["google_maps_grounded_prompts"] = 1
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// DecodeUsage reads a usageMetadata object as the response and stream decoders do (wire.UsageDecoder);
// mode is what its serviceTier says.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) { return decodeUsage(raw) }

// decodeUsage reads usageMetadata (gc.ReadUsage).
func decodeUsage(raw json.RawMessage) (*neutral.Usage, string, error) { return gc.ReadUsage(Name, raw) }

// encodeUsage writes usageMetadata (gc.AppendUsage).
func encodeUsage(u *neutral.Usage, mode string) json.RawMessage {
	return gc.AppendUsage(nil, Name, u, mode)
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	e := &encoder{response: true}
	ex := copyMap(resp.Extra.Of(Name))
	var b obj
	kept := takeRem(ex, "candidates")
	var list []json.RawMessage
	if kept != nil {
		if err := json.Unmarshal(kept, &list); err != nil {
			return nil, fmt.Errorf("kept candidates: %w", err)
		}
	}
	blocked := kept == nil && len(resp.Parts) == 0 && blockReason(ex["promptFeedback"]) != ""
	if !blocked && (kept == nil || len(list) > 0) {
		first, err := e.candidate(resp, list)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			list = []json.RawMessage{first}
		} else {
			list[0] = first
		}
	}
	if !blocked {
		b.set("candidates", list)
	}
	if resp.Usage != nil {
		b.set("usageMetadata", encodeUsage(resp.Usage, resp.ServiceMode))
	}
	if resp.Model != "" {
		b.set("modelVersion", resp.Model)
	}
	if resp.ID != "" {
		b.set("responseId", resp.ID)
	}
	b.merge(rest(wirejson.Object(ex)))
	if opt.Diag != nil {
		lost := &wire.Diagnosis{}
		checkParts(lost, func() string { return "parts" }, resp.Parts, nil, false, Name)
		opt.LostAll(lost)
	}
	writes := []string{"id", "model", "usage.input_tokens", "usage.output_tokens", "usage.cache_read_tokens",
		"usage.input_by_modality", "usage.cache_read_by_modality", "usage.output_by_modality"}
	// the tool-use and reasoning counts, but where a part of a sum not stated (lost)
	for _, f := range [...]string{"usage.tool_input_tokens", "usage.reasoning_tokens"} {
		if !slices.Contains(gc.UsagePartsLeftOut(resp.Usage, Name), f) {
			writes = append(writes, f)
		}
	}
	calls := hasCall(resp.Parts)
	finish := wireStop(resp.StopReason, resp.StopDetail, calls)
	writes = append(writes, wire.StopDetailWrites(resp, finish)...)
	if stopReason(finish, calls) == resp.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "generateContent has no finish reason for stop reason %s", resp.StopReason)
	}
	if resp.ServiceMode == "flex" || resp.ServiceMode == "priority" {
		writes = append(writes, "service_mode")
	}
	if u := resp.Usage; u != nil && len(u.ToolUses) > 0 && !blocked && len(list) > 0 {
		// billed grounding is counted from the first candidate's groundingMetadata: the counts the
		// metadata written tells are written
		var first struct {
			Grounding json.RawMessage `json:"groundingMetadata"`
		}
		_ = json.Unmarshal(list[0], &first)
		for meter, n := range groundingUses(first.Grounding, nil) {
			if have, ok := u.ToolUses[meter]; ok && have == n {
				writes = append(writes, "usage.tool_uses["+meter+"]")
			}
		}
	}
	wire.Unwritten([]string{Name}, resp, opt, writes...)
	return wire.JSONResponse(b.bytes()), nil
}

// candidate renders the first candidate: the parts and finish reason, with its kept fields.
func (e *encoder) candidate(resp *neutral.Response, list []json.RawMessage) (json.RawMessage, error) {
	var rem wirejson.Object
	if len(list) > 0 {
		var err error
		if rem, err = wirejson.Parse(list[0]); err != nil {
			return nil, fmt.Errorf("kept candidate: %w", err)
		}
	}
	var c obj
	ps, err := e.parts("parts", resp.Parts)
	if err != nil {
		return nil, err
	}
	keptContent, hadContent := rem["content"]
	delete(rem, "content")
	if len(ps) > 0 || hadContent || rem == nil {
		var content obj
		if len(ps) > 0 || !hadContent {
			content.set("parts", ps)
		}
		if !hadContent {
			content.set("role", "model")
		}
		content.merge(keptContent)
		c.set("content", &content)
	}
	if resp.StopReason != "" {
		c.set("finishReason", wireStop(resp.StopReason, resp.StopDetail, hasCall(resp.Parts)))
	}
	c.merge(rest(rem))
	return c.bytes(), nil
}

// ---------------------------------------------------------------- errors

func (codec) DecodeError(wr *wire.Response) *neutral.Error {
	return gc.DecodeError(Name, wr.Status, wr.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(gc.EncodeError(Name, e))
}

func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newStreamDecoder(r, sc.Buffers())
}

// StreamContentType is that of server-sent events, or of JSON for a stream written as one JSON array.
func (codec) StreamContentType(d wire.StreamDescriptor) string {
	if d.Resolved == neutral.FramingJSONArray {
		return "application/json"
	}
	return wire.ContentTypeSSE
}

// framings are the framings a stream is written in: server-sent events (alt=sse), or one JSON array of
// the events' objects (streamGenerateContent without alt=sse).
var framings = []neutral.StreamFraming{neutral.FramingEvents, neutral.FramingJSONArray}

func (codec) Framings() []neutral.StreamFraming { return framings }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	return wire.ReportLost(lossKey, newStreamEncoder(w, d.Resolved == neutral.FramingJSONArray), opt, codec{}.EncodeResponse)
}

// lossKey is the key of what this dialect's stream encoder loses (wire.ReportLost): it reads no option to decide.
var lossKey = wire.LossKey(Name)
