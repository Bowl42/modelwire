package dialect

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

// UsageReport is a usage object read on its own (API.DecodeUsage).
type UsageReport struct {
	// Usage is the object's counts as the dialect's decoders read the same object inside an answer or a
	// stream event: Reported says which counts the object states, the members it does not model stay in
	// Extra, a count it states that cannot be read (written as no count) is left out and named in Unread
	// (the usage is then partial, its other counts read), and Raw is the object (the bytes given, white
	// space around it aside, not copied).
	Usage neutral.Usage
	// ServiceMode is the catalog mode the object itself says the call was served in, as the decoders
	// set the answer's ServiceMode from it: Anthropic's service_tier (batch, priority) and speed (fast),
	// Gemini's serviceTier (flex, priority). "" where the object states none, which is not the standard
	// service where the dialect states its mode outside the usage object (Chat Completions' and
	// Responses' service_tier are members of the answer, not of its usage).
	ServiceMode string
}

// Attrs returns a with the request attributes the report itself states, where a does not set them
// already: mode (ServiceMode). The counts' attributes are pricing.UsageAttrs's. a's maps are not
// modified.
func (r UsageReport) Attrs(a catalog.Attrs) catalog.Attrs {
	if r.ServiceMode == "" {
		return a
	}
	if _, ok := a.Strings["mode"]; ok {
		return a
	}
	s := make(map[string]string, len(a.Strings)+1)
	for k, v := range a.Strings {
		s[k] = v
	}
	s["mode"] = r.ServiceMode
	a.Strings = s
	return a
}

// ErrNoUsage is wrapped by the UsageError of bytes that hold no usage: JSON null, nothing, or an object
// that states no count, whatever the dialect ({}, every count null, Bedrock's invocation metrics without
// their token counts; a count it states that cannot be read is stated): there is nothing to price
// (neutral.UsageUnavailable).
var ErrNoUsage = errors.New("no usage object")

// UsageError is the error DecodeUsage returns for bytes that are not a usage object of the dialect: not
// one JSON object, an object naming a member twice, an object stating no count (ErrNoUsage), or an object
// the dialect's decoder cannot read at all (neutral.UsageUnreadable). A count that is not one is no
// error: it is left out of the usage read (neutral.Usage.Unread), the usage partial.
type UsageError struct {
	// Dialect is the catalog dialect name.
	Dialect string
	Err     error
}

func (e *UsageError) Error() string {
	return fmt.Sprintf("%s: usage object: %v", e.Dialect, e.Err)
}

func (e *UsageError) Unwrap() error { return e.Err }

// DecodeUsage reads a usage object on its own, as the dialect's answers carry it (Anthropic's usage, Chat
// Completions' usage, Responses' response.usage, Gemini's usageMetadata, Bedrock Converse's usage, ...):
// the same function the dialect's response and stream decoders read it with, so that a usage recorded
// apart from its answer (raw: the object as neutral.Usage.Raw kept it) reads as the answer's did. A
// stream that reports usage over several events reads each event's object so (Anthropic's message_start
// and message_delta); the stream's usage is their merge, which one object does not hold.
//
// Facts outside the object are the caller's to supply for pricing (catalog.Attrs): the model (a
// catalog model or offer view), the request's own attributes (inference_geo, thinking, tools, the
// parameters a tariff tests) and, where the object does not state it, the service mode
// (UsageReport.Attrs adds the one it states; pricing.UsageAttrs the counts'). So are counts the answer
// states outside its usage object: Responses' tool calls (its web_search_call and file_search_call items,
// a compatible API's top-level tool_usage) and Gemini's grounding uses are the answer's, which the
// response decoders and raw scanners read into ToolUses and this does not; record them with the usage
// where they are priced.
//
// Bytes that are not one JSON object, an object naming a member twice (at any depth: readers disagree on
// which value it has), or one the dialect's decoder cannot read at all give a *UsageError; an object
// stating no count wraps ErrNoUsage. A count the object states that is not one (a string, a fraction, a
// negative number) is left out of the usage and named in its Unread, the other counts read, as the
// answer carrying the object reads it; members the dialect does not read as counts stay in Extra. A dialect whose answers carry no usage object
// (its counts are members of the body, headers, or none) gives an error wrapping errors.ErrUnsupported.
// It allocates only what the decoder does.
func (a *API[Req, Resp, E]) DecodeUsage(raw []byte) (UsageReport, error) {
	if a.usage == nil {
		return UsageReport{}, unsupported(a.info.name, "its answers carry no usage object")
	}
	start := jsonscan.SkipSpace(raw, 0)
	end := len(raw)
	for end > start && (raw[end-1] == ' ' || raw[end-1] == '\t' || raw[end-1] == '\n' || raw[end-1] == '\r') {
		end--
	}
	obj := raw[start:end:end]
	switch {
	case jsonscan.IsNull(obj):
		return UsageReport{}, &UsageError{Dialect: a.info.name, Err: ErrNoUsage}
	case len(obj) == 0 || obj[0] != '{':
		return UsageReport{}, &UsageError{Dialect: a.info.name, Err: errors.New("not a JSON object")}
	}
	if !json.Valid(obj) {
		// the decoders skip members they do not read without checking them: a standalone object is
		// checked whole here, so Raw and Extra never carry malformed JSON
		return UsageReport{}, &UsageError{Dialect: a.info.name, Err: errors.New("not one valid JSON object")}
	}
	if err := jsonscan.UniqueMembers(obj); err != nil {
		// decoders read such an object differently (the first, the last, both): no one count to price
		return UsageReport{}, &UsageError{Dialect: a.info.name, Err: err}
	}
	u, mode, err := a.usage.DecodeUsage(obj)
	if err != nil {
		return UsageReport{}, &UsageError{Dialect: a.info.name, Err: err}
	}
	if u == nil || !statesCounts(u) {
		// an object without the counts the dialect's usage holds ({}, every count null): no usage
		return UsageReport{}, &UsageError{Dialect: a.info.name, Err: ErrNoUsage}
	}
	r := UsageReport{Usage: *u, ServiceMode: mode}
	r.Usage.Raw = obj
	return r, nil
}

// statesCounts reports whether a usage states any count: a scalar count reported (a reported 0 too) or
// not zero, a key of a count map, a charge, or a count that could not be read.
func statesCounts(u *neutral.Usage) bool {
	return len(u.Unread) != 0 || u.Reported != 0 || u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheReadTokens != 0 ||
		u.ReasoningTokens != 0 || u.ToolInputTokens != 0 || len(u.CacheWriteTokens) != 0 ||
		len(u.InputByModality) != 0 || len(u.CacheReadByModality) != 0 || len(u.OutputByModality) != 0 ||
		len(u.ToolUses) != 0 || len(u.Units) != 0 || u.Cost != nil
}
