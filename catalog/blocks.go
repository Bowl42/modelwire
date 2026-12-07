package catalog

import (
	"encoding/json"
	"strconv"

	"github.com/Bowl42/modelwire/neutral"
)

// The blocks below are the rest of a model file, typed under their JSON names. TestEveryPropertyIsTyped walks
// the schemas beside these types, so every property the schema gives a model, offer or provider has a field.

// Source is a page a fact was read from, and when it was last checked against it.
type Source struct {
	// Ref is a key of the provider's source table (Provider.Sources; Registry.Sources for registry entries).
	Ref  string `json:"ref"`
	Note string `json:"note,omitempty"`
}

// Page is an entry of a source table: a page and when it was last checked against it.
type Page struct {
	URL        string `json:"url"`
	VerifiedAt string `json:"verified_at"`
}

// Conflict is where a publisher's own pages disagree about the fact at About.
type Conflict struct {
	About      string `json:"about"`
	Detail     string `json:"detail,omitempty"`
	Statements []struct {
		Says   string `json:"says"`
		Source Source `json:"source"`
	} `json:"statements"`
	// Written says which statement the file follows, and why.
	Written string `json:"written,omitempty"`
	// Undecided: the file carries a value at About only because the schema needs one there (a required
	// field, or membership in a list such as dialects, ids, regions, sites or modes); the pages dispute it
	// and none says which governs, so it is not a fact.
	Undecided bool `json:"undecided,omitempty"`
}

// Amount is a quantity of a meter as the file writes it: a count (1000000) or an ISO 8601 duration (PT1H).
type Amount string

func (a *Amount) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*a = Amount(s)
		return nil
	}
	*a = Amount(b)
	return nil
}

// MarshalJSON writes a count as the JSON number it is, anything else as a string, so that reading it back
// gives the same Amount.
func (a Amount) MarshalJSON() ([]byte, error) {
	if _, err := neutral.ParseDecimal(string(a)); err == nil {
		return []byte(a), nil
	}
	return json.Marshal(string(a))
}

// Range is a range of exact decimals as the source states it: Min and Max included unless MinExclusive or
// MaxExclusive; Default where stated. AsPublished holds bounds printed only abbreviated ("110K"), whose exact
// count is unknown (no Min, Max or Default then); Formula the rule printed beside them, as printed.
type Range struct {
	Min          string            `json:"min,omitempty"`
	Max          string            `json:"max,omitempty"`
	Default      string            `json:"default,omitempty"`
	MinExclusive bool              `json:"min_exclusive,omitempty"`
	MaxExclusive bool              `json:"max_exclusive,omitempty"`
	AsPublished  *RangeAsPublished `json:"as_published,omitempty"`
	Formula      string            `json:"formula,omitempty"`
}

// RangeAsPublished are a range's bounds as printed, where the source prints them only abbreviated.
type RangeAsPublished struct {
	Min     string `json:"min,omitempty"`
	Max     string `json:"max,omitempty"`
	Default string `json:"default,omitempty"`
}

// FeatureBilling is how a feature with no price of its own is billed, where the source says: Free (not
// billed), Promotional (for a limited time), between EffectiveFrom and EffectiveUntil where stated.
type FeatureBilling struct {
	Free           bool    `json:"free"`
	Promotional    bool    `json:"promotional,omitempty"`
	EffectiveFrom  string  `json:"effective_from,omitempty"`
	EffectiveUntil string  `json:"effective_until,omitempty"`
	Note           string  `json:"note,omitempty"`
	Source         *Source `json:"source,omitempty"`
}

// Holds reports whether v is inside the range; bounds the range does not state hold.
func (r *Range) Holds(v float64) bool {
	if r == nil {
		return true
	}
	if lo, err := strconv.ParseFloat(r.Min, 64); err == nil && (v < lo || r.MinExclusive && v == lo) {
		return false
	}
	if hi, err := strconv.ParseFloat(r.Max, 64); err == nil && (v > hi || r.MaxExclusive && v == hi) {
		return false
	}
	return true
}

// AspectRange bounds an aspect ratio (width to height), each end a decimal or a W:H ratio as written.
type AspectRange struct {
	Min string `json:"min,omitempty"`
	Max string `json:"max,omitempty"`
}

// Bounds are an inclusive count range; a nil end is unknown.
type Bounds struct {
	Min *int `json:"min,omitempty"`
	Max *int `json:"max,omitempty"`
}

// Breaks reports whether n is outside the bounds the catalog states.
func (b *Bounds) Breaks(n int) bool {
	return b != nil && ((b.Min != nil && n < *b.Min) || (b.Max != nil && n > *b.Max))
}

// ServedVia is where another request uses the model inside it: a built-in tool's model field.
type ServedVia struct {
	Tool     string   `json:"tool"`
	Dialects []string `json:"dialects,omitempty"`
	Field    string   `json:"field,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// ParameterCount is the model's parameters as the source writes them (117B).
type ParameterCount struct {
	Total        string `json:"total,omitempty"`
	Active       string `json:"active,omitempty"`
	ActiveInput  string `json:"active_input,omitempty"`
	ActiveOutput string `json:"active_output,omitempty"`
}

// Clusters are where the publisher runs the model, by its own names.
type Clusters struct {
	Names  []string `json:"names"`
	Note   string   `json:"note,omitempty"`
	Source *Source  `json:"source,omitempty"`
}

// Watermark is the marks the model's output carries.
type Watermark struct {
	// Available false: the source says the output carries no watermark.
	Available *bool           `json:"available,omitempty"`
	Marks     []WatermarkMark `json:"marks,omitempty"`
	Note      string          `json:"note,omitempty"`
	Sources   []Source        `json:"sources,omitempty"`
}

// WatermarkMark is one mark: Kind visible_label, invisible, c2pa or metadata (empty: unstated), Name the
// publisher's (SynthID), Default whether output carries it unasked, OptOut how that changes (request_field
// with Field, account, project, endpoint).
type WatermarkMark struct {
	Kind string `json:"kind,omitempty"`
	Name string `json:"name,omitempty"`
	// Text is what a visible label shows, as printed; Position where it sits (bottom_right, ...).
	Text     string `json:"text,omitempty"`
	Position string `json:"position,omitempty"`
	// Standard is the standard the mark follows (GB 45438-2025); Fields what a metadata mark writes.
	Standard  string   `json:"standard,omitempty"`
	Fields    []string `json:"fields,omitempty"`
	Lifecycle string   `json:"lifecycle,omitempty"`
	Default   *bool    `json:"default,omitempty"`
	OptOut    string   `json:"opt_out,omitempty"`
	Field     string   `json:"field,omitempty"`
	Header    string   `json:"header,omitempty"`
	// Billing is how using the mark is billed, where the source says (free for a limited time).
	Billing *FeatureBilling `json:"billing,omitempty"`
	Note    string          `json:"note,omitempty"`
}

// FallbackCredit is a refusal's credit token, redeemed by a later request to another model. A header it
// needs is a constraint on fallback_credit.
type FallbackCredit struct {
	Issues       bool     `json:"issues"`
	TokenField   string   `json:"token_field,omitempty"`
	RedeemableOn []string `json:"redeemable_on,omitempty"`
	ValidFor     string   `json:"valid_for,omitempty"`
	SameEndpoint *bool    `json:"same_endpoint,omitempty"`
	Endpoints    []string `json:"endpoints,omitempty"`
	Note         string   `json:"note,omitempty"`
	Sources      []Source `json:"sources,omitempty"`
}

// TokenCounting is how to estimate the model's token counts locally.
type TokenCounting struct {
	SameAs string        `json:"same_as,omitempty"`
	Added  []AddedTokens `json:"added,omitempty"`
}

// AddedTokens are input tokens the API adds to a request, Per request, tools (once), tool (each) or
// tool_type (each of ToolType).
type AddedTokens struct {
	Tokens     int      `json:"tokens"`
	Per        string   `json:"per"`
	ToolChoice []string `json:"tool_choice,omitempty"`
	ToolType   string   `json:"tool_type,omitempty"`
	Dialect    string   `json:"dialect,omitempty"`
	Note       string   `json:"note,omitempty"`
}

// Document is document files as input beyond PDF.
type Document struct {
	MaxFiles *int     `json:"max_files,omitempty"`
	MaxSize  string   `json:"max_size,omitempty"`
	Formats  []string `json:"formats,omitempty"`
	Note     string   `json:"note,omitempty"`
	Sources  []Source `json:"sources,omitempty"`
}

type PDF struct {
	Available  *bool    `json:"available,omitempty"`
	MaxPages   *int     `json:"max_pages,omitempty"`
	MaxSize    string   `json:"max_size,omitempty"`
	InputForms []string `json:"input_forms,omitempty"`
	Sources    []Source `json:"sources,omitempty"`
}

type Tools struct {
	// ResultImages: whether a tool result may carry images (false: the API rejects them).
	ResultImages *bool `json:"result_images,omitempty"`
	// ResultMedia: whether a tool result may carry audio, video and documents (false: the API rejects
	// them).
	ResultMedia  *bool `json:"result_media,omitempty"`
	Function     *bool `json:"function,omitempty"`
	Freeform     *bool `json:"freeform,omitempty"`
	Namespace    *bool `json:"namespace,omitempty"`
	Choice       *bool `json:"choice,omitempty"`
	ForcedChoice *bool `json:"forced_choice,omitempty"`
	Parallel     *bool `json:"parallel,omitempty"`
	// Server and Client are built-in tools the API runs, and those the client runs.
	Server              []BuiltinTool `json:"server,omitempty"`
	Client              []BuiltinTool `json:"client,omitempty"`
	ProgrammaticCalling *bool         `json:"programmatic_calling,omitempty"`
	Async               *bool         `json:"async,omitempty"`
	// Blocking: a client tool call can block the model until its result comes; false: asynchronous calls only.
	Blocking *bool `json:"blocking,omitempty"`
	// StrictDefault is true, false or "when_compatible"; nil: unknown.
	StrictDefault any `json:"strict_default,omitempty"`
	// TokenEfficient: tool calls can use the publisher's token-efficient encoding.
	TokenEfficient *bool `json:"token_efficient,omitempty"`
	// InputExamples: a tool definition can carry example inputs.
	InputExamples *bool    `json:"input_examples,omitempty"`
	Sources       []Source `json:"sources,omitempty"`
}

// BuiltinTool is a tool the publisher defines: Name is neutral, Types are the API's own type names,
// oldest first as the catalog lists them.
type BuiltinTool struct {
	Name      string   `json:"name"`
	Types     []string `json:"types"`
	Lifecycle string   `json:"lifecycle,omitempty"`
	// Invocation: model_decides (whether and how often to call it), always.
	Invocation string `json:"invocation,omitempty"`
	// ForcedChoice false: tool_choice cannot name it.
	ForcedChoice *bool `json:"forced_choice,omitempty"`
	// Exclusive: a request with it takes no other tools or functions.
	Exclusive *bool `json:"exclusive,omitempty"`
	// Requires are account features it needs; InputModalities the input it takes.
	Requires        []string `json:"requires,omitempty"`
	InputModalities []string `json:"input_modalities,omitempty"`
	// Models are the models the tool can run as.
	Models  []string `json:"models,omitempty"`
	Options []string `json:"options,omitempty"`
	// OptionLimits are limits of its options, by option name.
	OptionLimits map[string]struct {
		MaxItems *int `json:"max_items,omitempty"`
	} `json:"option_limits,omitempty"`
	MaxInputSize   string `json:"max_input_size,omitempty"`
	MaxInputPixels *int   `json:"max_input_pixels,omitempty"`
	// UsageField is the response usage field that counts its calls.
	UsageField string `json:"usage_field,omitempty"`
	// ResultsBilledAs is the meter the results the model reads are billed as, on top of the tool's price.
	ResultsBilledAs string `json:"results_billed_as,omitempty"`
	// Billing is how using the tool is billed where it has no price of its own (free for a limited time).
	Billing *FeatureBilling `json:"billing,omitempty"`
	Note    string          `json:"note,omitempty"`
}

type StructuredOutput struct {
	Available *bool    `json:"available,omitempty"`
	Formats   []string `json:"formats,omitempty"`
	// Keywords are the JSON Schema keywords the source lists as supported; what one does beyond that is a
	// constraint on structured_output.keywords.<keyword> or on its class (Model.KeywordConstraints), what an
	// unlisted one gets is KeywordsUnlisted.
	Keywords         map[string]bool `json:"keywords,omitempty"`
	KeywordsUnlisted string          `json:"keywords_unlisted,omitempty"`
	// StrictDefault is true, false or "when_compatible"; nil: unknown.
	StrictDefault         any      `json:"strict_default,omitempty"`
	KeyOrder              string   `json:"key_order,omitempty"`
	StringFormats         []string `json:"string_formats,omitempty"`
	StringFormatsUnlisted string   `json:"string_formats_unlisted,omitempty"`
	EnumCasePreserved     *bool    `json:"enum_case_preserved,omitempty"`
	GrammarCache          string   `json:"grammar_cache,omitempty"`
	SchemaDialect         *struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"schema_dialect,omitempty"`
	SchemaLimits *SchemaLimits `json:"schema_limits,omitempty"`
	Sources      []Source      `json:"sources,omitempty"`
}

// SchemaLimits are the limits a json_schema must keep; nil fields are unknown.
type SchemaLimits struct {
	PatternLookaround       *bool `json:"pattern_lookaround,omitempty"`
	MaxProperties           *int  `json:"max_properties,omitempty"`
	MaxNestingDepth         *int  `json:"max_nesting_depth,omitempty"`
	MaxEnumValues           *int  `json:"max_enum_values,omitempty"`
	MaxStringCharacters     *int  `json:"max_string_characters,omitempty"`
	MaxEnumStringCharacters *struct {
		Count       int `json:"count"`
		AboveValues int `json:"above_values"`
	} `json:"max_enum_string_characters,omitempty"`
	MaxStrictTools                   *int   `json:"max_strict_tools,omitempty"`
	MaxOptionalParametersPerRequest  *int   `json:"max_optional_parameters_per_request,omitempty"`
	MaxOptionalParametersPerSchema   *int   `json:"max_optional_parameters_per_schema,omitempty"`
	MaxUnionTypeParametersPerRequest *int   `json:"max_union_type_parameters_per_request,omitempty"`
	MaxUnionTypeParametersPerSchema  *int   `json:"max_union_type_parameters_per_schema,omitempty"`
	CompileTimeout                   string `json:"compile_timeout,omitempty"`
	Recursion                        *bool  `json:"recursion,omitempty"`
	OptionalFields                   *bool  `json:"optional_fields,omitempty"`
	// AdditionalProperties is false_only, boolean or any.
	AdditionalProperties        string `json:"additional_properties,omitempty"`
	AdditionalPropertiesDefault *bool  `json:"additional_properties_default,omitempty"`
	RootObjectOnly              *bool  `json:"root_object_only,omitempty"`
	Backreferences              *bool  `json:"backreferences,omitempty"`
	WordBoundaries              *bool  `json:"word_boundaries,omitempty"`
	LargeRepetitionRanges       *bool  `json:"large_repetition_ranges,omitempty"`
	UnicodePropertyEscapes      *bool  `json:"unicode_property_escapes,omitempty"`
	InlineModifiers             *bool  `json:"inline_modifiers,omitempty"`
	ImplicitAnchors             *bool  `json:"implicit_anchors,omitempty"`
	ExternalRefs                *bool  `json:"external_refs,omitempty"`
	EnumComplexValues           *bool  `json:"enum_complex_values,omitempty"`
	AllOfWithRef                *bool  `json:"all_of_with_ref,omitempty"`
	// AllOfMultiple is enforced or not_enforced.
	AllOfMultiple          string `json:"all_of_multiple,omitempty"`
	EmptyVariants          *bool  `json:"empty_variants,omitempty"`
	BooleanPropertySchemas *bool  `json:"boolean_property_schemas,omitempty"`
	ItemsArray             *bool  `json:"items_array,omitempty"`
	SizeLimited            *bool  `json:"size_limited,omitempty"`
}

type Cache struct {
	Available *bool    `json:"available,omitempty"`
	Modes     []string `json:"modes,omitempty"`
	// CanTurnOff false: the automatic cache cannot be turned off.
	CanTurnOff *bool `json:"can_turn_off,omitempty"`
	// MinTokens holds in every mode ByMode does not give a minimum for.
	MinTokens *int `json:"min_tokens,omitempty"`
	// ByMode are facts of one mode (and a variant of it): its minimum, how a request selects it, what it needs.
	ByMode []CacheMode `json:"by_mode,omitempty"`
	// RecommendedMinTokens is the prompt length the source recommends caching (not a minimum).
	RecommendedMinTokens *int `json:"recommended_min_tokens,omitempty"`
	MaxBreakpoints       *int `json:"max_breakpoints,omitempty"`
	// LookbackBlocks is how many blocks before a breakpoint the API checks for an earlier entry.
	LookbackBlocks   *int     `json:"lookback_blocks,omitempty"`
	BreakpointFields []string `json:"breakpoint_fields,omitempty"`
	// Routing lists the request fields or headers that send a request to the server holding its cache.
	Routing []struct {
		Field  string `json:"field,omitempty"`
		Header string `json:"header,omitempty"`
	} `json:"routing,omitempty"`
	Lifetimes []CacheLifetime `json:"lifetimes,omitempty"`
	Note      string          `json:"note,omitempty"`
	Sources   []Source        `json:"sources,omitempty"`
}

// CacheMode is what holds for one cache mode (and a variant of it the publisher names): the minimum prompt
// it caches, how a request selects it, and the account features it requires.
type CacheMode struct {
	Mode      string       `json:"mode"`
	Variant   string       `json:"variant,omitempty"`
	MinTokens *int         `json:"min_tokens,omitempty"`
	NoMinimum bool         `json:"no_minimum,omitempty"`
	Select    []ModeSelect `json:"select,omitempty"`
	Requires  []string     `json:"requires,omitempty"`
	Note      string       `json:"note,omitempty"`
}

// MinTokensFor returns the least a prompt must have to be cached in a mode and variant (empty: none named):
// known is false when the catalog does not say; min 0 with known: no minimum.
func (c *Cache) MinTokensFor(mode, variant string) (min int, known bool) {
	if c == nil {
		return 0, false
	}
	for _, x := range c.ByMode {
		if x.Mode == mode && x.Variant == variant && (x.NoMinimum || x.MinTokens != nil) {
			if x.NoMinimum {
				return 0, true
			}
			return *x.MinTokens, true
		}
	}
	if c.MinTokens != nil {
		return *c.MinTokens, true
	}
	return 0, false
}

// CacheLifetime is a lifetime a request can choose for a cache entry, under the name the API takes.
type CacheLifetime struct {
	Name    string `json:"name"`
	TTL     string `json:"ttl,omitempty"`
	Min     string `json:"min,omitempty"`
	Max     string `json:"max,omitempty"`
	Default bool   `json:"default,omitempty"`
	// DefaultWhen limits Default to requests where these conditions hold.
	DefaultWhen []Condition `json:"default_when,omitempty"`
	// Expiry is sliding, fixed_at_write or absolute; Field the request field that carries it; DefaultTTL, for
	// an absolute expiry, the lifetime from creation an entry gets when the request sets none.
	Expiry string `json:"expiry,omitempty"`
	Field  string `json:"field,omitempty"`
	// FieldUnit is what Field's value is: unix_seconds, seconds.
	FieldUnit string `json:"field_unit,omitempty"`
	// AppliesTo is what else the lifetime bounds (stored_response).
	AppliesTo  []string `json:"applies_to,omitempty"`
	DefaultTTL string   `json:"default_ttl,omitempty"`
	Note       string   `json:"note,omitempty"`
}

type Conversation struct {
	System             *bool    `json:"system,omitempty"`
	MidSystem          *bool    `json:"mid_system,omitempty"`
	AssistantPrefill   *bool    `json:"assistant_prefill,omitempty"`
	Compaction         *bool    `json:"compaction,omitempty"`
	MidOutputConfig    *bool    `json:"mid_output_config,omitempty"`
	InlineTools        *bool    `json:"inline_tools,omitempty"`
	MidToolChanges     *bool    `json:"mid_tool_changes,omitempty"`
	AssistantDocuments *bool    `json:"assistant_documents,omitempty"`
	UserCitations      *bool    `json:"user_citations,omitempty"`
	Sources            []Source `json:"sources,omitempty"`
	Note               string   `json:"note,omitempty"`
}

type Delivery struct {
	Streaming *bool `json:"streaming,omitempty"`
	Websocket *bool `json:"websocket,omitempty"`
	// ResultURLTTL is how long a result URL stays valid; MaxDownloads how often it can be downloaded.
	ResultURLTTL string     `json:"result_url_ttl,omitempty"`
	MaxDownloads *int       `json:"max_downloads,omitempty"`
	AsyncTask    *AsyncTask `json:"async_task,omitempty"`
	Sources      []Source   `json:"sources,omitempty"`
}

// AsyncTask is how a request that runs as a task is kept, called back and cancelled.
type AsyncTask struct {
	Retention []struct {
		Of       string `json:"of"` // task, draft, cancelled_task, ...
		Duration string `json:"duration"`
		// From is what Duration runs from: creation, completion.
		From           string `json:"from,omitempty"`
		EffectiveFrom  string `json:"effective_from,omitempty"`
		EffectiveUntil string `json:"effective_until,omitempty"`
		Note           string `json:"note,omitempty"`
	} `json:"retention,omitempty"`
	Callback *struct {
		Field string `json:"field,omitempty"`
		// SentOn is when it is called (status_change, terminal); Body what it carries (task).
		SentOn      string   `json:"sent_on,omitempty"`
		Body        string   `json:"body,omitempty"`
		Retries     *int     `json:"retries,omitempty"`
		RetryStates []string `json:"retry_states,omitempty"`
		AckTimeout  string   `json:"ack_timeout,omitempty"`
		Note        string   `json:"note,omitempty"`
	} `json:"callback,omitempty"`
	// States are the states a task can be in; CancelStates and DeleteStates those it can be cancelled and
	// deleted in.
	States       []string `json:"states,omitempty"`
	CancelStates []string `json:"cancel_states,omitempty"`
	DeleteStates []string `json:"delete_states,omitempty"`
	// Expiry: a task not finished the time Field sets after it starts ends in State.
	Expiry *struct {
		Field string `json:"field"`
		From  string `json:"from,omitempty"`
		State string `json:"state"`
		Note  string `json:"note,omitempty"`
	} `json:"expiry,omitempty"`
	Note    string   `json:"note,omitempty"`
	Sources []Source `json:"sources,omitempty"`
}

// PixelTokenRule is how tokens are counted from pixels: (sum of width x height x frames) / PixelsPerToken,
// at most Max per image or frame, rounded as Rounding says (floor, ceil, unstated); for output video, frames
// are fps times the Seconds summed (output_video, input_video at the output's size and fps).
type PixelTokenRule struct {
	PixelsPerToken int      `json:"pixels_per_token"`
	Max            *int     `json:"max,omitempty"`
	Seconds        []string `json:"seconds,omitempty"`
	Rounding       string   `json:"rounding,omitempty"`
	UsageField     string   `json:"usage_field,omitempty"`
	Note           string   `json:"note,omitempty"`
	Sources        []Source `json:"sources,omitempty"`
}

// Tokens counts output tokens for outputs of width x height pixels and frames each (an image: 1 frame).
// ok is false where the rule's rounding is unstated and the count is not whole.
func (r *PixelTokenRule) Tokens(outputs [][3]int) (tokens int, ok bool) {
	if r.Max == nil {
		var sum int64
		for _, o := range outputs {
			sum += int64(o[0]) * int64(o[1]) * int64(o[2])
		}
		return r.round(sum)
	}
	// capped per image or frame: each counted alone, then capped
	for _, o := range outputs {
		n, ok := r.round(int64(o[0]) * int64(o[1]))
		if !ok {
			return 0, false
		}
		tokens += min(n, *r.Max) * o[2]
	}
	return tokens, true
}

func (r *PixelTokenRule) round(pixels int64) (int, bool) {
	n, rem := pixels/int64(r.PixelsPerToken), pixels%int64(r.PixelsPerToken)
	switch {
	case rem == 0 || r.Rounding == "floor":
		return int(n), true
	case r.Rounding == "ceil":
		return int(n + 1), true
	}
	return 0, false
}

// RejectedHeader is a request header value the source says the API rejects.
type RejectedHeader struct {
	Name    string   `json:"name"`
	Value   string   `json:"value"`
	Note    string   `json:"note,omitempty"`
	Sources []Source `json:"sources,omitempty"`
}

// Page resolves a citation of one of the provider's files against its source table.
func (p *Provider) Page(s Source) (Page, bool) {
	x, ok := p.Sources[s.Ref]
	return x, ok
}

// SourceKey is the key of a page in the provider's source table.
func (p *Provider) SourceKey(url string) (string, bool) {
	for k, x := range p.Sources {
		if x.URL == url {
			return k, true
		}
	}
	return "", false
}

// Page resolves a citation of a registry entry.
func (r *Registry) Page(s Source) (Page, bool) {
	x, ok := r.Sources[s.Ref]
	return x, ok
}

// Session is a live session, streamed over one or more WebSocket or WebRTC connections: how long it lasts
// and how the model takes part in it. Durations are ISO 8601; MaxDuration and MaxDurationWithVideo (with
// video input) are the limits without context window compression where UnlimitedWithCompression; a
// session outlives ConnectionDuration only with Resumption. ProactiveAudio (the model may
// leave input that is not relevant unanswered) is always, optional or unavailable; ProactiveVideo: the
// model can speak unprompted when the video input changes.
type Session struct {
	MaxDuration                   string   `json:"max_duration,omitempty"`
	MaxDurationWithVideo          string   `json:"max_duration_with_video,omitempty"`
	UnlimitedWithCompression      *bool    `json:"unlimited_with_compression,omitempty"`
	ConnectionDuration            string   `json:"connection_duration,omitempty"`
	ConnectionDurationApproximate bool     `json:"connection_duration_approximate,omitempty"`
	Resumption                    *bool    `json:"resumption,omitempty"`
	ProactiveAudio                string   `json:"proactive_audio,omitempty"`
	ProactiveVideo                *bool    `json:"proactive_video,omitempty"`
	AffectiveDialogue             *bool    `json:"affective_dialogue,omitempty"`
	Note                          string   `json:"note,omitempty"`
	Sources                       []Source `json:"sources,omitempty"`
}

// Decision is what one request of a decision model asks: up to MaxQuestions typed questions over shared
// input, choice questions with ChoiceOptions options, score questions with ScoreLevels levels.
type Decision struct {
	MaxQuestions  *int     `json:"max_questions,omitempty"`
	QuestionTypes []string `json:"question_types,omitempty"`
	ChoiceOptions *Range   `json:"choice_options,omitempty"`
	ScoreLevels   *Range   `json:"score_levels,omitempty"`
	Note          string   `json:"note,omitempty"`
	Sources       []Source `json:"sources,omitempty"`
}
