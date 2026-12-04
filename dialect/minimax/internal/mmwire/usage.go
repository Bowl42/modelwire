package mmwire

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Integer reads a metering number MiniMax documents as an integer (its OpenAPI documents type such
// members integer): a JSON integer of 0 or more, as a decimal; ok false for anything else (a fraction, a
// string, a negative number), which is no count of it.
func Integer(v []byte) (neutral.Decimal, bool) {
	n, stated, ok := jsonscan.Count(v)
	if !ok || !stated {
		return "", false
	}
	return neutral.Decimal(strconv.Itoa(n)), true
}

// ReadTokens reads the token usage of the newer endpoints, {"total_tokens", "input_tokens",
// "output_tokens", ...}: input_tokens all input, output_tokens all output (TakeTokens). Only a usage that
// is not a JSON object is an error.
func ReadTokens(raw json.RawMessage, origin string) (*neutral.Usage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("usage: %w", err)
	}
	u := &neutral.Usage{}
	TakeTokens(o, u, origin, "input_tokens", "output_tokens")
	mediawire.Keep(&u.Extra, origin, o.Rest())
	return u, nil
}

// The marks of a usage TakeTokens reads (neutral.Usage.Marks, of origin): the count it left out, or sent
// as null, not written again.
const (
	NoInputTokens uint32 = 1 << iota
	NoOutputTokens
	NoTotalTokens
)

// TakeTokens takes a usage object's token counts from o into u: in all input, out all output, and
// total_tokens. A total that is not their sum, and counts left out (or null), are kept in the usage's
// Extra (under origin) so PutTokens writes the object as it came. A count that is not one (a string, a
// fraction, a negative number) is left out, named in the usage's Unread, and stays in o as it came, for
// the Extra; a total_tokens that is not one stays in o alike (it is no count of the neutral form).
func TakeTokens(o wirejson.Object, u *neutral.Usage, origin, in, out string) {
	for _, f := range [...]struct {
		name string
		v    *int
		bit  neutral.UsageFields
		no   uint32
	}{{in, &u.InputTokens, neutral.UsageInputTokens, NoInputTokens}, {out, &u.OutputTokens, neutral.UsageOutputTokens, NoOutputTokens}} {
		v, ok := o[f.name]
		switch {
		case !ok || jsonscan.IsNull(v):
			delete(o, f.name)
			u.Marks.Set(origin, f.no)
		case wire.ReadCount(u, f.name, v, f.v, neutral.CountOf(f.bit)): // stated, a zero too
			delete(o, f.name)
		}
	}
	v, ok := o["total_tokens"]
	switch {
	case !ok || jsonscan.IsNull(v):
		delete(o, "total_tokens")
		u.Marks.Set(origin, NoTotalTokens)
	default:
		if total, stated, ok := jsonscan.Count(v); ok && stated {
			delete(o, "total_tokens")
			// kept as it came where the counts do not make it (PutTokens writes a sum only of two
			// counts stated, in a usage with no unread count)
			if total != u.InputTokens+u.OutputTokens || len(u.Unread) > 0 ||
				!u.Reported.Has(neutral.UsageInputTokens) || !u.Reported.Has(neutral.UsageOutputTokens) {
				u.Extra.Set(origin, "total_tokens", mediawire.JSON(total))
			}
		}
	}
}

// WriteTokens writes usage as ReadTokens reads it.
func WriteTokens(u *neutral.Usage, origin string) json.RawMessage {
	var b wirejson.Builder
	x := u.Extra.Of(origin)
	PutTokens(&b, u, x, origin, "input_tokens", "output_tokens")
	b.Merge(mediawire.Wire(u.Extra, origin))
	return b.Bytes()
}

// PutTokens writes the token counts TakeTokens takes, x the usage's Extra under origin: total_tokens, in
// and out. Only a count the usage states (neutral.Usage.States) is written, never a negative one; one
// that came as no count (kept in x) is written by the Extra as it came, and one left out is not written.
// The total is the one kept, else the sum where both counts are stated and none is unread. MiniMax's
// schemas require none of these members (H3ImageContextIRUsage in
// https://platform.minimax.io/docs/api-reference/image-generation-h3-context-ir.md, VideoTaskUsage in
// https://platform.minimax.io/docs/api-reference/video-generation-v2-query.md; checked 2026-11-22), so a
// count not stated is left out without a loss (wire.UsageUnstated).
func PutTokens(b *wirejson.Builder, u *neutral.Usage, x map[string]json.RawMessage, origin, in, out string) {
	stated := func(n int, f neutral.UsageFields) bool { return n >= 0 && u.States(neutral.CountOf(f)) }
	if t, ok := x["total_tokens"]; ok {
		b.Set("total_tokens", t)
	} else if len(u.Unread) == 0 && !u.Marks.Has(origin, NoTotalTokens) &&
		stated(u.InputTokens, neutral.UsageInputTokens) && stated(u.OutputTokens, neutral.UsageOutputTokens) {
		b.Set("total_tokens", u.InputTokens+u.OutputTokens)
	}
	for _, f := range [...]struct {
		name string
		n    int
		bit  neutral.UsageFields
	}{{in, u.InputTokens, neutral.UsageInputTokens}, {out, u.OutputTokens, neutral.UsageOutputTokens}} {
		if stated(f.n, f.bit) {
			b.Set(f.name, f.n)
		}
	}
}

// Unit is the amount of the billing unit meter a usage states, to be written: ok false where it states
// none, or a negative one (no amount of a unit), which is not written.
func Unit(u *neutral.Usage, meter string) (neutral.Decimal, bool) {
	if u == nil {
		return "", false
	}
	d, ok := u.Units[meter]
	return d, ok && d.Sign() >= 0
}
