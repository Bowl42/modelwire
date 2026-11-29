package runtime

import (
	"strings"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// What the Bedrock codecs' checks share.

// ExtraPath is the path of a field kept in a dialect's Extra.
func ExtraPath(dialectName, field string) string { return "extra[" + dialectName + "][" + field + "]" }

// UnsentExtra reports the fields of a dialect's Extra that its body has no place for: all but keep and
// private markers.
func UnsentExtra(d *wire.Diagnosis, dialectName string, x neutral.Extra, keep ...string) {
	fs := x.Of(dialectName)
	for _, k := range wire.SortedKeys(fs) {
		if !wirejson.Private(k) && !contains(keep, k) {
			d.Add(wire.Unrep("field_unrepresentable", ExtraPath(dialectName, k), wire.ImpactRemovesMetadata, "the body of %s has no field %s", dialectName, k))
		}
	}
}

// ModelRequired reports a request that names no model id, which the InvokeModel path needs.
func ModelRequired(d *wire.Diagnosis, model string) {
	if model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "the request names no model id for the path"})
	}
}

// NoStream reports a request that asks for a stream of a dialect AWS documents no stream for.
func NoStream(d *wire.Diagnosis, dialectName string, stream bool) {
	if stream {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "stream",
			Message: "AWS documents no stream format for " + dialectName + " bodies; send the request without stream"})
	}
}

// CheckInvokeChat reports what InvokeModel requires of a Chat Completions body (dialectName's) beyond the
// chat codec's rules: a model id for the path, no stream, no stream_options, and no field of the
// dialect's Extra but keep.
func CheckInvokeChat(d *wire.Diagnosis, dialectName string, r *neutral.Request, keep ...string) {
	ModelRequired(d, r.Model)
	NoStream(d, dialectName, r.Stream)
	if _, ok := r.Extra.Of(chat.Name)["stream_options"]; ok {
		d.Add(wire.Unrep("field_unrepresentable", ExtraPath(chat.Name, "stream_options"), wire.ImpactRemovesSetting,
			"%s does not stream; the body takes no stream_options", dialectName))
	}
	UnsentExtra(d, dialectName, r.Extra, keep...)
}

// CheckOneTurn reports a request that is not one user message, for a body that takes one prompt (a text the
// caller renders in the model's own chat template); false: it is not.
func CheckOneTurn(d *wire.Diagnosis, r *neutral.Request) bool {
	if len(r.System) > 0 || len(r.Messages) != 1 || r.Messages[0].Role != neutral.RoleUser {
		d.Add(wire.Issue{Code: "one_turn_required", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "messages",
			Message: "the body takes one prompt, a text in the model's own chat template; render the conversation (system instructions included) into one user message"})
		return false
	}
	return true
}

// CheckFields reports, for a chat body codec of InvokeModel named name, what such codecs check alike:
// the data of other dialects, features (a header the catalog names for them is sent), the thinking
// controls (the body's fields, where the registry lists any), and the request fields the body has no
// place for (takes: the JSON names of those it has). The catalog's checks (wire.CheckChat) are the
// caller's, at the end of its check.
func CheckFields(d *wire.Diagnosis, name string, r *neutral.Request, opt wire.EncodeOptions, takes ...string) {
	wire.Foreign(r, d, name, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(name, r, opt, d)
	}
	if _, err := wire.EncodeThinking(opt.For(name), "", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	wire.UnsentFields(d, name, r, takes, wire.ChatSkip...)
}

// Cache reports a part's cache breakpoint (at the part's path) a body has no place for.
func Cache(d *wire.Diagnosis, at func() string, p *neutral.Part) {
	if p.Cache != nil {
		d.Add(wire.Unrep("cache_unrepresentable", at()+".cache", wire.ImpactRemovesMetadata, "the body takes no cache breakpoints"))
	}
}

// CheckOutput reports an async invocation without the s3:// output location it writes to.
func CheckOutput(d *wire.Diagnosis, out *neutral.Media) {
	if out == nil || !strings.HasPrefix(out.URL, "s3://") {
		d.Add(wire.Issue{Code: "output_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "output",
			Message: "an async invocation needs an s3:// output location"})
	}
}
