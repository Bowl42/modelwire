package dialect

import (
	"fmt"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
)

// DefaultContext is where a request's omitted fields get their meaning: the dialect, and where known the
// catalog endpoint and model, the caller wrote the request for (a gateway: its inbound API and the
// endpoint it presents). A request that leaves response_format out of an OpenAI speech request means mp3;
// sent to an endpoint whose default is pcm, the same omission means pcm.
type DefaultContext struct {
	Dialect string
	// Endpoint is the catalog endpoint the request was written for; nil: not known.
	Endpoint *catalog.Endpoint
	// Model is the catalog model the request was written for, viewed for Dialect (a view for another
	// dialect is viewed for Dialect first); nil: not known.
	Model *catalog.Model
}

// WithSourceDefaults has Check compare, for each field the request leaves out, the effective default of
// the source context with the target's (the dialect checked for, WithModel's view, the endpoint WithSite
// names or the one serving the dialect on the model's site). A side's effective default is the most
// specific it states: the model's request_field_defaults whose conditions hold for the request, else the
// endpoint's dialect_behavior field_defaults, else the registry dialect's field_defaults; a conditional
// default that cannot be decided for the request leaves that side unknown, with no fall-through.
// Defaults are compared on neutral paths and values, through each dialect codec's field table (a format
// word as the audio format it describes):
//
//   - known and equal: a Note defaults_equivalent;
//   - unknown on either side: a Note defaults_unknown, saying which side and why;
//   - known and different: an issue default_differs, Kind Differs, ScopeEndpoint, whose action sets the
//     field to the source's default.
//
// Without it nothing is compared: an omitted field keeps the target's meaning, which is what an omission
// means to a request written for the target. Fields only a dialect whose codec states a field table
// (FieldPaths) are compared.
func WithSourceDefaults(src DefaultContext) CheckOption { return sourceDefaults{src} }

type sourceDefaults struct{ src DefaultContext }

func (o sourceDefaults) applyCheck(c *encodeConfig) { c.src = &o.src }

// compareDefaults compares the request's omitted fields' defaults in the source context with the
// target's.
func (a *API[Req, Resp, E]) compareDefaults(req *Req, c *encodeConfig, d *wire.Diagnosis) error {
	own, _ := any(a.codec).(wire.FieldPaths)
	if own == nil {
		return nil
	}
	src := *c.src
	sm := src.Model
	if sm != nil && sm.Dialect != src.Dialect && src.Dialect != "" {
		v, err := sm.For(src.Dialect)
		if err != nil {
			return fmt.Errorf("%s: source defaults: %w", a.info.name, err)
		}
		sm = v
	}
	var srcPaths []wire.FieldPath
	if src.Dialect == a.info.name {
		srcPaths = own.FieldPaths()
	} else if fp, err := wire.CodecOf[wire.FieldPaths](src.Dialect); err == nil {
		srcPaths = fp.FieldPaths()
	}
	name := c.enc.For(a.info.name)
	target := wire.DefaultSide{Dialect: name, Endpoint: wire.TargetEndpoint(c.enc, name), Model: c.enc.Model,
		Paths: own.FieldPaths(), Attrs: wire.RequestAttrs(req, c.enc)}
	srcOpt := wire.EncodeOptions{Model: sm, Dialect: src.Dialect}
	if src.Endpoint != nil {
		srcOpt.Endpoint = src.Endpoint.Key
	}
	source := wire.DefaultSide{Dialect: src.Dialect, Endpoint: src.Endpoint, Model: sm, Paths: srcPaths, Attrs: wire.RequestAttrs(req, srcOpt)}
	wire.CompareDefaults(req, target, source, d)
	return nil
}
