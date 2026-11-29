package dsapi

import (
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Envelope is the body of a native DashScope request, {"model", "input": {...}, "parameters": {...}}, read
// field by field. Fields a codec does not take are kept in Extra under the dialect: those of input and
// parameters as the objects "input" and "parameters", the others by name; EnvelopeBuilder writes them
// back in place.
type Envelope struct {
	Model      string
	Input      wirejson.Object
	Parameters wirejson.Object
	Top        wirejson.Object
	// HasParameters says the body had a parameters object, even an empty one.
	HasParameters bool
}

// ParseEnvelope reads a request body.
func ParseEnvelope(dialect string, body []byte) (*Envelope, error) {
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", dialect, err)
	}
	e := &Envelope{Model: o.String("model"), Top: o, Input: wirejson.Object{}, Parameters: wirejson.Object{}}
	for name, dst := range map[string]*wirejson.Object{"input": &e.Input, "parameters": &e.Parameters} {
		if raw, ok := o.TakeRaw(name); ok && string(raw) != "null" {
			sub, err := wirejson.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("%s request: %s: %w", dialect, name, err)
			}
			*dst = sub
			e.HasParameters = e.HasParameters || name == "parameters"
		}
	}
	return e, nil
}

// Keep stores the fields left in Extra.
func (e *Envelope) Keep(x *neutral.Extra, dialect string) {
	for name, sub := range map[string]wirejson.Object{"input": e.Input, "parameters": e.Parameters} {
		if len(sub) > 0 {
			raw, _ := json.Marshal(map[string]json.RawMessage(sub))
			x.Set(dialect, name, raw)
		}
	}
	for k, v := range e.Top {
		x.Set(dialect, k, v)
	}
}

// EnvelopeBuilder writes a native request body.
type EnvelopeBuilder struct {
	Top, Input, Parameters wirejson.Builder
	// EmptyParameters writes "parameters": {} when no parameter is set.
	EmptyParameters bool
}

// Bytes writes model, input and parameters (parameters only when set), with the Extra fields kept for
// dialect merged into each.
func (b *EnvelopeBuilder) Bytes(model string, x neutral.Extra, dialect string) []byte {
	var out wirejson.Builder
	out.Set("model", model)
	kept := x.Of(dialect)
	for _, s := range []struct {
		name string
		b    *wirejson.Builder
	}{{"input", &b.Input}, {"parameters", &b.Parameters}} {
		if raw, ok := kept[s.name]; ok {
			if o, err := wirejson.Parse(raw); err == nil {
				s.b.Merge(o)
			}
		}
		if s.name == "input" || len(s.b.Bytes()) > 2 || b.EmptyParameters {
			out.Set(s.name, json.RawMessage(s.b.Bytes()))
		}
	}
	top := map[string]json.RawMessage{}
	for k, v := range kept {
		if k != "input" && k != "parameters" {
			top[k] = v
		}
	}
	b.Top.Merge(top)
	out.Merge(map[string]json.RawMessage(objectOf(b.Top)))
	return out.Bytes()
}

func objectOf(b wirejson.Builder) wirejson.Object {
	o, _ := wirejson.Parse(b.Bytes())
	return o
}

// Response is the envelope of a native response: {"request_id", "output", "usage"} (and code and message
// on errors), read field by field.
type Response struct {
	RequestID string
	Output    wirejson.Object
	Usage     wirejson.Object
	// UsageRaw is the usage object as it came (neutral.Usage.Raw).
	UsageRaw json.RawMessage
	Top      wirejson.Object
}

// ParseResponse reads a response body.
func ParseResponse(dialect string, body []byte) (*Response, error) {
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", dialect, err)
	}
	r := &Response{RequestID: o.String("request_id"), Top: o}
	for name, dst := range map[string]*wirejson.Object{"output": &r.Output, "usage": &r.Usage} {
		if raw, ok := o.TakeRaw(name); ok && string(raw) != "null" {
			sub, err := wirejson.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("%s response: %s: %w", dialect, name, err)
			}
			*dst = sub
			if name == "usage" {
				r.UsageRaw = raw
			}
		}
	}
	return r, nil
}

// ParseUsage reads a usage object on its own as ParseResponse reads an answer's usage member.
func ParseUsage(dialect string, raw []byte) (wirejson.Object, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s response: usage: %w", dialect, err)
	}
	return o, nil
}

// Keep stores the request id and the fields left in Extra: those of output as the object "output", of
// usage as "usage" (unless the caller keeps them elsewhere, nil), the others by name.
func (r *Response) Keep(x *neutral.Extra, dialect string) {
	if r.RequestID != "" {
		x.Set(dialect, "request_id", mustJSON(r.RequestID))
	}
	for name, sub := range map[string]wirejson.Object{"output": r.Output, "usage": r.Usage} {
		if len(sub) > 0 {
			raw, _ := json.Marshal(map[string]json.RawMessage(sub))
			x.Set(dialect, name, raw)
		}
	}
	for k, v := range r.Top {
		x.Set(dialect, k, v)
	}
}

// ResponseBuilder writes a native response body.
type ResponseBuilder struct {
	Output, Usage wirejson.Builder
	// NoUsage leaves usage out even when Extra keeps fields of it.
	NoUsage bool
}

// Bytes writes request_id, output and usage (usage only when set), with the Extra fields kept for
// dialect merged into each.
func (b *ResponseBuilder) Bytes(x neutral.Extra, dialect string) []byte {
	kept := x.Of(dialect)
	var out wirejson.Builder
	if raw, ok := kept["request_id"]; ok {
		out.Set("request_id", raw)
	}
	for _, s := range []struct {
		name string
		b    *wirejson.Builder
	}{{"output", &b.Output}, {"usage", &b.Usage}} {
		if raw, ok := kept[s.name]; ok {
			if o, err := wirejson.Parse(raw); err == nil {
				s.b.Merge(o)
			}
		}
		if s.name == "output" || (!b.NoUsage && len(s.b.Bytes()) > 2) {
			out.Set(s.name, json.RawMessage(s.b.Bytes()))
		}
	}
	rest := map[string]json.RawMessage{}
	for k, v := range kept {
		if k != "request_id" && k != "output" && k != "usage" {
			rest[k] = v
		}
	}
	out.Merge(rest)
	return out.Bytes()
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
