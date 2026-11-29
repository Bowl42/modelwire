package titanembed

import (
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.BodyPatcher): the count is a member of the body itself, which is therefore the usage
// object a patch adds members to; the body names no model.

func spec(name string) *patch.Spec {
	return patch.Cached(name, func() *patch.Spec {
		return &patch.Spec{
			Body:      &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{memberEmbedding: nil, memberByType: nil, memberTokens: nil, "message": nil}},
			BodyUsage: bodyUsage,
			// the vector (one of its forms) and the count, which every answer carries (the model
			// parameters pages of titan.go)
			Identity: []patch.Ident{patch.AnyOf(memberEmbedding, memberByType), patch.Is(memberTokens)},
		}
	})
}

// bodyUsage reads inputTextTokenCount, passing over the vector unread.
func bodyUsage(body []byte) (*neutral.Usage, error) {
	v, _ := jsonscan.Find(body, memberTokens)
	return tokensUsage(v), nil
}

// tokensUsage reads the value v of inputTextTokenCount, as the decoder and the body scan do: nil where
// it states none (left out, null). A value that is no count (a string, a fraction, a negative number) is
// left out, never a count of 0, and named in Unread: the usage holds only that.
func tokensUsage(v []byte) *neutral.Usage {
	if jsonscan.IsNull(v) {
		return nil
	}
	u := &neutral.Usage{}
	wire.ReadCount(u, memberTokens, v, &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	return u
}

func (textCodec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec(TextName).PatchBody(dst, body, p, add)
}

func (textCodec) ScanBody(body []byte) (wire.BodyScan, error) { return spec(TextName).ScanBody(body) }

func (textCodec) ReportsModel() bool { return false }

func (textCodec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (mmCodec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec(MultimodalName).PatchBody(dst, body, p, add)
}

func (mmCodec) ScanBody(body []byte) (wire.BodyScan, error) {
	return spec(MultimodalName).ScanBody(body)
}

func (mmCodec) ReportsModel() bool { return false }

func (mmCodec) BodyReasoning([]byte) (bool, error) { return false, nil }
