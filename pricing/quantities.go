package pricing

import (
	"fmt"
	"math/big"
	"sort"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Usage to meters. Every quantity is a count of the neutral usage (whose fields are defined in
// neutral/neutral.go) under the registry meter that names what it counts (catalog/registry.json meters):
//
//	text_in             InputTokens - CacheReadTokens - Σ CacheWriteTokens - the uncached image, audio, video
//	                    and document parts below. Registry: "Text input tokens; where a publisher prices all
//	                    input alike, every input token." Tool prompt tokens (ToolInputTokens) are input the
//	                    API counts in InputTokens; the usage splits them by modality only where the dialect
//	                    does, so they stay here unless InputByModality holds them.
//	image_in            InputByModality["image"] - CacheReadByModality["image"]. Registry: "Image input tokens."
//	audio_in            InputByModality["audio"] - CacheReadByModality["audio"]. Registry: "Audio input tokens."
//	video_in            InputByModality["video"] - CacheReadByModality["video"]. Registry: "Video input tokens."
//	document_in         InputByModality["document"] - CacheReadByModality["document"]. Registry: "Input tokens
//	                    of documents (files the model reads as documents)."
//	cache_read          CacheReadTokens - the cache_read_<modality> parts. Registry: "Input tokens read from
//	                    the prompt cache."
//	cache_read_image    CacheReadByModality["image"]. Registry: "Image input tokens read from the prompt cache."
//	cache_read_video    CacheReadByModality["video"]. Registry: "Video input tokens read from the prompt cache."
//	cache_read_audio    CacheReadByModality["audio"]. Registry: "Audio input tokens read from the prompt cache."
//	cache_write_<L>     CacheWriteTokens[L] (L a catalog lifetime name: 5m, 30m, 1h, 12h, in_memory, 24h).
//	                    Registry: "Input tokens written to the cache with a <L> lifetime" (in_memory, 24h:
//	                    "with in-memory retention", "with 24-hour retention").
//	cache_write         CacheWriteTokens[""] (the dialect does not say which lifetime), Split over the
//	                    model's lifetimes' cache_write_<L> meters (every registry lifetime without a model);
//	                    a model with exactly one lifetime has it. Registry: "Input tokens written to the
//	                    cache, where the source states no cache lifetime for the price."
//	text_out            OutputTokens - ReasoningTokens - the image, audio and video parts below. Registry:
//	                    "Output tokens, reasoning included unless reasoning_out prices it." For a model whose
//	                    catalog output modalities are one non-text modality, with no OutputByModality, the
//	                    tokens are that modality's (image_out, audio_out, video_out).
//	reasoning_out       ReasoningTokens. Registry: "Reasoning (internal, thinking) output tokens, where a price
//	                    is stated for them apart from text_out."
//	image_out           OutputByModality["image"]. Registry: "Image output tokens."
//	audio_out           OutputByModality["audio"]. Registry: "Audio output tokens."
//	video_out           OutputByModality["video"]. Registry: "Video output tokens."
//	<meter>             ToolUses[meter] and Units[meter], as the dialect reported them by registry meter
//	                    (neutral: "by the catalog meter they are priced by").
//
// No usage yields the meters whose quantity the source leaves open (unmeasured): output_count ("a unit the
// source prints as \"1 count\" without saying what it counts"), input_count (the same for inputs),
// tokens_unstated ("a price per token where the page does not say which tokens") and concurrency (slots
// bought for a period, not used per request). A price on them is copied as published and never applied to a
// use: a usage reporting one under ToolUses or Units is an error, so a quote for them is never guessed and
// the call's own meters stay Missing where nothing else prices them.
//
// The modality counts are parts of InputTokens, CacheReadTokens and OutputTokens (neutral: "splits ... by
// modality"); a key that names no metered modality (text, or a dialect's own detail) stays in the
// remainder. Where the usage leaves a split open, the quantity carries Split instead of a guess: cache reads
// that are not split by modality while the input has image, audio or video tokens, and uncached input with
// such tokens beside cache writes (which no modality split covers).
//
// A total the usage does not state (InputTokens or OutputTokens not in Usage.Reported, neutral.Usage.States:
// the wire left it out, or it could not be read; for input stated apart from the cache counts,
// InputSplit, the uncached input) has no remainder: the parts the usage does state
// (InputByModality, the cache counts, OutputByModality, ReasoningTokens) are quantities on their own, and
// text_in or text_out is not derived. Reported is the record of what was stated: a usage a caller makes
// sets it for the totals it states.
//
// Every quantity is From FromReport. Its Basis is BasisUnknown, except a Units key of a meter of unit
// duration on a model whose transcription block says what its usage reports (catalog
// Transcription.UsageReports): billed gives BasisBillable, audio_length BasisMeasured. Tokens and counts
// have no rule that transforms them, so an unknown basis prices them alike.
//
// A usage that adds up several calls (Calls > 1, neutral.Sum) is refused with ErrSummedUsage: price each
// call's own usage (CallQuantities). A usage with counts the upstream stated that could not be read
// (Unread) is refused with an error wrapping ErrUnreadUsage: its quantities would price the call wrong
// (Settle prices it).
func Quantities(u neutral.Usage, m *catalog.Model) ([]Quantity, error) {
	if u.Calls > 1 {
		return nil, ErrSummedUsage
	}
	if len(u.Unread) > 0 {
		return nil, fmt.Errorf("%w: %w", ErrUnreadUsage, u.UnreadErr())
	}
	return quantities(u, m)
}

// quantities is Quantities of the counts a usage states, its unread counts (neutral.Usage.Unstated) giving
// none: Settle's, which takes those from the estimate.
func quantities(u neutral.Usage, m *catalog.Model) ([]Quantity, error) {
	// room for every quantity the usage can give: text_in, cache_read, text_out and reasoning_out, and one
	// per key of its maps
	out := make([]Quantity, 0, 4+len(u.CacheWriteTokens)+len(u.InputByModality)+len(u.CacheReadByModality)+
		len(u.OutputByModality)+len(u.ToolUses)+len(u.Units))
	add := func(meter string, n int, split ...string) {
		if n != 0 {
			out = append(out, Quantity{Meter: meter, Quantity: new(big.Rat).SetInt64(int64(n)), Split: split, From: FromReport})
		}
	}
	for name, v := range map[string]int{"input_tokens": u.InputTokens, "cache_read_tokens": u.CacheReadTokens,
		"output_tokens": u.OutputTokens, "reasoning_tokens": u.ReasoningTokens, "tool_input_tokens": u.ToolInputTokens} {
		if v < 0 {
			return nil, fmt.Errorf("pricing: usage %s is negative", name)
		}
	}
	for k := range unmeasured {
		_, tool := u.ToolUses[k]
		_, units := u.Units[k]
		if tool || units {
			return nil, fmt.Errorf("pricing: usage reports meter %s, which no usage measures", k)
		}
	}
	for _, mm := range []map[string]int{u.CacheWriteTokens, u.InputByModality, u.CacheReadByModality, u.OutputByModality, u.ToolUses} {
		for k, v := range mm {
			if v < 0 {
				return nil, fmt.Errorf("pricing: usage count %s is negative", k)
			}
		}
	}

	// cache reads
	cached := u.CacheReadTokens
	var nonText []string // modalities with input tokens and an input meter
	for _, mo := range inputModalities {
		if u.InputByModality[mo.name] > 0 {
			nonText = append(nonText, mo.name)
		}
	}
	readsKnown := cached == 0 || u.CacheReadByModality != nil || len(nonText) == 0
	if readsKnown {
		rest := cached
		for _, mo := range inputModalities {
			if mo.cacheRead != "" {
				add(mo.cacheRead, u.CacheReadByModality[mo.name])
				rest -= u.CacheReadByModality[mo.name]
			}
		}
		switch {
		case rest < 0 && u.Unstated(neutral.CountOf(neutral.UsageCacheReadTokens)):
			// the total could not be read: cache_read is unknown (Settle), not an inconsistency
		case rest < 0:
			return nil, fmt.Errorf("pricing: cache reads by modality exceed CacheReadTokens")
		default:
			add("cache_read", rest)
		}
	} else {
		var split []string
		for _, mo := range nonText {
			if m := inputModality(mo).cacheRead; m != "" {
				split = append(split, m)
			}
		}
		add("cache_read", cached, split...)
	}

	// cache writes
	written := 0
	for _, l := range sortedKeys(u.CacheWriteTokens) {
		n := u.CacheWriteTokens[l]
		written += n
		if l != "" {
			add("cache_write_"+l, n)
			continue
		}
		ls := lifetimes(m)
		if len(ls) == 1 && m != nil {
			add(ls[0], n)
		} else {
			add("cache_write", n, ls...)
		}
	}

	// uncached input
	uncached := u.InputTokens - cached - written
	switch {
	case !inputStated(&u) && !u.InputSplit && u.Unstated(neutral.CountOf(neutral.UsageInputTokens)):
		// the total could not be read: the whole input family is unknown (Settle); stated apart from the
		// cache counts, the input is no total, and the modalities stand on their own below
	case !inputStated(&u):
		// no total: the modalities the usage names stand on their own, and there is no remainder
		if !readsKnown || written != 0 && len(nonText) != 0 {
			return nil, fmt.Errorf("pricing: input by modality beside cache reads or writes it does not split, with no input total")
		}
		for _, mo := range inputModalities {
			in, ok := u.InputByModality[mo.name]
			if !ok {
				continue
			}
			n := in - u.CacheReadByModality[mo.name]
			if n < 0 {
				return nil, fmt.Errorf("pricing: %s cache reads exceed its input tokens", mo.name)
			}
			add(mo.in, n)
		}
	case uncached < 0:
		return nil, fmt.Errorf("pricing: cache reads and writes (%d) exceed InputTokens (%d)", cached+written, u.InputTokens)
	case readsKnown && (written == 0 || len(nonText) == 0):
		rest := uncached
		for _, mo := range inputModalities {
			n := u.InputByModality[mo.name] - u.CacheReadByModality[mo.name]
			if n < 0 && u.Unstated(neutral.CountIn(neutral.UsageInputByModality, mo.name)) {
				n = 0 // its input could not be read: its meter is unknown (Settle), not an inconsistency
			}
			if n < 0 {
				return nil, fmt.Errorf("pricing: %s cache reads exceed its input tokens", mo.name)
			}
			add(mo.in, n)
			rest -= n
		}
		switch {
		case rest < 0 && modalityUnread(&u):
			// a modality count read as none: text_in is unknown (Settle), not an inconsistency
		case rest < 0:
			return nil, fmt.Errorf("pricing: input tokens by modality exceed uncached input")
		default:
			add("text_in", rest)
		}
	default:
		var split []string
		for _, mo := range nonText {
			split = append(split, inputModality(mo).in)
		}
		add("text_in", uncached, split...)
	}

	// output
	rest := u.OutputTokens - u.ReasoningTokens
	outStated := u.States(neutral.CountOf(neutral.UsageOutputTokens))
	if rest < 0 && outStated {
		return nil, fmt.Errorf("pricing: ReasoningTokens exceed OutputTokens")
	}
	for _, mo := range outputModalities {
		add(mo.out, u.OutputByModality[mo.name])
		rest -= u.OutputByModality[mo.name]
	}
	if outStated {
		// with no total, the modalities and reasoning stand on their own, and there is no remainder
		if rest < 0 {
			return nil, fmt.Errorf("pricing: output tokens by modality exceed OutputTokens less reasoning")
		}
		add(soleOutputMeter(u, m), rest)
	}
	add("reasoning_out", u.ReasoningTokens)

	// tool uses and units, by meter
	derived := map[string]bool{}
	for _, q := range out {
		derived[q.Meter] = true
	}
	for _, k := range sortedKeys(u.ToolUses) {
		if derived[k] {
			return nil, fmt.Errorf("pricing: usage reports meter %s twice", k)
		}
		derived[k] = true
		// a present key is a report, zero included: a use of zero is still a use a per-use tariff prices
		out = append(out, Quantity{Meter: k, Quantity: new(big.Rat).SetInt64(int64(u.ToolUses[k])), From: FromReport})
	}
	for _, k := range sortedKeys(u.Units) {
		if derived[k] {
			return nil, fmt.Errorf("pricing: usage reports meter %s twice", k)
		}
		v := u.Units[k]
		if _, err := neutral.ParseDecimal(string(v)); v != "" && err != nil {
			return nil, fmt.Errorf("pricing: usage units %s: %w", k, err)
		}
		if v.Sign() < 0 {
			return nil, fmt.Errorf("pricing: usage units %s is negative", k)
		}
		// a present key is a report, zero included (a measured zero still takes a per-use minimum)
		out = append(out, Quantity{Meter: k, Quantity: v.Rat(), Basis: unitsBasis(k, m), From: FromReport})
	}
	return out, nil
}

// modalityUnread reports whether an input or cache read count of a metered modality (one with an input
// meter, whose uncached input text_in leaves out) could not be read. Settle lists text_in for each.
func modalityUnread(u *neutral.Usage) bool {
	for i := range u.Unread {
		c := u.Unread[i].Count
		if (c.Map == neutral.UsageInputByModality || c.Map == neutral.UsageCacheReadByModality) && inputModality(c.Key).in != "" && u.Unstated(c) {
			return true
		}
	}
	return false
}

// unitsBasis is the basis of a usage's Units[meter]: for a meter of unit duration, what the model's
// transcription block says its usage reports; else unknown.
func unitsBasis(meter string, m *catalog.Model) Basis {
	if m == nil || m.Transcription == nil || catalog.Vocabulary().Meters[meter].Unit != "duration" {
		return BasisUnknown
	}
	switch m.Transcription.UsageReports {
	case "billed":
		return BasisBillable
	case "audio_length":
		return BasisMeasured
	}
	return BasisUnknown
}

// unmeasured are the registry meters no usage measures (Quantities).
var unmeasured = map[string]bool{"output_count": true, "input_count": true, "tokens_unstated": true, "concurrency": true}

type modality struct{ name, in, cacheRead, out string }

// inputModalities are the input modalities with meters of their own, in a fixed order.
var inputModalities = []modality{
	{name: "image", in: "image_in", cacheRead: "cache_read_image"},
	{name: "audio", in: "audio_in", cacheRead: "cache_read_audio"},
	{name: "video", in: "video_in", cacheRead: "cache_read_video"},
	{name: "document", in: "document_in"},
}

var outputModalities = []modality{{name: "image", out: "image_out"}, {name: "audio", out: "audio_out"}, {name: "video", out: "video_out"}}

func inputModality(name string) modality {
	for _, m := range inputModalities {
		if m.name == name {
			return m
		}
	}
	return modality{}
}

// soleOutputMeter is the meter of the output tokens no modality split names: text_out, or, for a model whose
// catalog output modalities are a single non-text one and a usage without an output split, that one's.
func soleOutputMeter(u neutral.Usage, m *catalog.Model) string {
	if m != nil && m.Modalities != nil && len(m.Modalities.Output) == 1 && u.OutputByModality == nil {
		for _, mo := range outputModalities {
			if mo.name == m.Modalities.Output[0] {
				return mo.out
			}
		}
	}
	return "text_out"
}

// lifetimes are the cache_write_<L> meters a write of unstated lifetime may be: the model's lifetimes, or
// without a model every registry lifetime meter.
func lifetimes(m *catalog.Model) []string {
	var out []string
	if m != nil && m.Cache != nil && len(m.Cache.Lifetimes) > 0 {
		for _, l := range m.Cache.Lifetimes {
			out = append(out, "cache_write_"+l.Name)
		}
		return out
	}
	for _, x := range cacheWriteLifetimes {
		out = append(out, x)
	}
	return out
}

var cacheWriteLifetimes = []string{"cache_write_5m", "cache_write_30m", "cache_write_1h", "cache_write_12h",
	"cache_write_in_memory", "cache_write_24h"}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// UsageAttrs returns a with the request attributes the usage measures, where a does not set them already
// (registry attrs): input_tokens ("everything the model reads: cached and uncached prompt, images, audio,
// tool definitions": InputTokens), output_tokens ("reasoning included": OutputTokens),
// input_video_seconds and output_video_seconds (Units video_in_seconds and video_out_seconds). A count the
// usage reports as zero is left unset. a's maps are not modified. A usage with counts that could not be
// read gives what was read: input_tokens left unset where the total could not be read, and short of the
// call's where the input is stated apart from a cache count that could not be (InputSplit), so that a
// condition on it may select a lower tier than the call's: a price assessed so is not known to be the
// call's even for the meters it prices.
func UsageAttrs(u neutral.Usage, a catalog.Attrs) catalog.Attrs {
	set := map[string]*big.Rat{}
	if u.InputTokens > 0 {
		set["input_tokens"] = big.NewRat(int64(u.InputTokens), 1)
	}
	if u.OutputTokens > 0 {
		set["output_tokens"] = big.NewRat(int64(u.OutputTokens), 1)
	}
	for _, x := range [...]struct{ meter, attr string }{{"video_in_seconds", "input_video_seconds"}, {"video_out_seconds", "output_video_seconds"}} {
		if v := u.Units[x.meter]; v.Sign() > 0 {
			set[x.attr] = v.Rat()
		}
	}
	nums := make(map[string]*big.Rat, len(a.Numbers)+len(set))
	for k, v := range a.Numbers {
		nums[k] = v
	}
	for k, v := range set {
		if _, ok := nums[k]; !ok {
			nums[k] = v
		}
	}
	a.Numbers = nums
	return a
}

// AssessUsage prices one call's usage: Quantities (m may be nil), UsageAttrs, then Assess; the usage's
// reported charge is passed through as Reported. A usage summing several calls is refused
// (ErrSummedUsage): price CallQuantities with Assess instead. A usage with counts that could not be read
// is refused (ErrUnreadUsage): Settle it (against an estimate, or nil), which leaves every meter that
// depends on them out (Missing where nothing gives it), and Assess the rest as partial
// (WithUsageStatus(neutral.UsagePartial)). Clearing Unread instead would price remainders that take the
// counts not read.
func AssessUsage(src Source, u neutral.Usage, m *catalog.Model, a catalog.Attrs, opts ...Option) (*Assessment, error) {
	qs, err := Quantities(u, m)
	if err != nil {
		return nil, err
	}
	as, err := Assess(src, qs, UsageAttrs(u, a), opts...)
	if err != nil {
		return nil, err
	}
	as.Reported = u.Cost
	return as, nil
}
