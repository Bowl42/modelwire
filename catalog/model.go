package catalog

import (
	"encoding/json"
	"fmt"
	"math/big"
	"math/bits"
	"strings"
	"time"
)

// Model is a catalog/embedded/<publisher>/models/<id>.json, or an offer's merged view. Every field of the file
// is typed, under its JSON name (Raw keeps the file as written). A nil pointer or empty slice means the catalog
// does not know.
type Model struct {
	ID          string `json:"id"`
	Family      string `json:"family"`
	DisplayName string `json:"display_name"`
	Description string `json:"description,omitempty"`
	// Tasks say what the model does (chat, image_generation, image_edit, video_generation, ...).
	Tasks     []string    `json:"tasks,omitempty"`
	ServedVia []ServedVia `json:"served_via,omitempty"`
	// Aliases are other ids the API takes for the model (AliasIDs lists them as strings).
	Aliases []Alias `json:"aliases,omitempty"`
	// Versioning is snapshot or moving (the publisher updates the model behind the id in place); empty: unknown.
	Versioning string    `json:"versioning,omitempty"`
	Versions   []Version `json:"versions,omitempty"`
	// VariantOf is the model this one is a variant of, as the publisher says.
	VariantOf *VariantOf `json:"variant_of,omitempty"`
	// LegacyIDs are retired models' ids the API still answers with this model.
	LegacyIDs []LegacyID `json:"legacy_ids,omitempty"`
	Source    *Source    `json:"source,omitempty"`
	Sources   []Source   `json:"sources,omitempty"`
	Lifecycle string     `json:"lifecycle,omitempty"`
	// SupportClass is standard or lts, as the publisher defines LTS.
	SupportClass string `json:"support_class,omitempty"`
	// Migration is where the publisher moves the model's users: suggested ids and the automatic steps.
	Migration        *Migration        `json:"migration,omitempty"`
	Access           string            `json:"access,omitempty"` // public, restricted
	AccessConditions []AccessCondition `json:"access_conditions,omitempty"`
	ReleasedAt       string            `json:"released_at,omitempty"`
	Dates            *LifecycleDates   `json:"dates,omitempty"`
	KnowledgeCutoff  string            `json:"knowledge_cutoff,omitempty"`
	// TrainingDataCutoff is the end of the training data, where the source states it apart.
	TrainingDataCutoff    string          `json:"training_data_cutoff,omitempty"`
	OpenWeights           *bool           `json:"open_weights,omitempty"`
	OpenWeightsPromisedBy string          `json:"open_weights_promised_by,omitempty"`
	License               string          `json:"license,omitempty"`
	ParameterCount        *ParameterCount `json:"parameter_count,omitempty"`

	Dialects []string `json:"dialects"`
	// Sites are the provider's sites that serve the model, each with what differs there. Nil: every site
	// serving its dialects serves it under ID; empty and non-nil: none of the provider's own sites does.
	Sites   []SiteListing `json:"sites"`
	Regions []string      `json:"regions,omitempty"`
	// Scopes are the deployment scopes (site scopes) the model is served in; empty: unknown.
	Scopes            []string `json:"scopes,omitempty"`
	ProcessingRegions []string `json:"processing_regions,omitempty"`
	// InferenceGeos are where inference can run, as the request's inference_geo chooses it.
	InferenceGeos *Choices   `json:"inference_geos,omitempty"`
	Clusters      *Clusters  `json:"clusters,omitempty"`
	Watermark     *Watermark `json:"watermark,omitempty"`
	// RejectedHeaders are header values the API rejects (a beta flag returning 400).
	RejectedHeaders []RejectedHeader `json:"rejected_headers,omitempty"`
	Modes           []Mode           `json:"modes,omitempty"`
	MaxRequestSize  string           `json:"max_request_size,omitempty"`
	Text            *Text            `json:"text,omitempty"`
	TextModes       []TextMode       `json:"text_modes,omitempty"`
	Thinking        *Thinking        `json:"thinking,omitempty"`
	Image           *Image           `json:"image,omitempty"`
	Video           *Video           `json:"video,omitempty"`
	Audio           *Audio           `json:"audio,omitempty"`
	// Speech, Transcription and Embedding are the facts of the model's speech synthesis, transcription and
	// embedding views (dialects of those kinds, or a chat dialect with audio in or out).
	Speech        *Speech        `json:"speech,omitempty"`
	Transcription *Transcription `json:"transcription,omitempty"`
	Embedding     *Embedding     `json:"embedding,omitempty"`
	// Decision is what one request of a decision model asks (google.decisions).
	Decision *Decision `json:"decision,omitempty"`
	// Parameters are request fields beyond the dialect's vocabulary, with the values they take.
	Parameters []Parameter `json:"parameters,omitempty"`
	// RecommendedSampling are sampling values the publisher recommends; RequestFieldDefaults the defaults the
	// API applies to dialect request fields a request leaves out (FieldDefault).
	RecommendedSampling  map[string]string     `json:"recommended_sampling,omitempty"`
	RequestFieldDefaults []RequestFieldDefault `json:"request_field_defaults,omitempty"`
	Cache                *Cache                `json:"cache,omitempty"`
	TokenCounting        *TokenCounting        `json:"token_counting,omitempty"`
	TokenCountAPI        *bool                 `json:"token_count_api,omitempty"`
	Modalities           *Modalities           `json:"modalities,omitempty"`
	Tools                *Tools                `json:"tools,omitempty"`
	Conversation         *Conversation         `json:"conversation,omitempty"`
	Delivery             *Delivery             `json:"delivery,omitempty"`
	Session              *Session              `json:"session,omitempty"`
	RequestFields        map[string]bool       `json:"request_fields,omitempty"`
	StructuredOutput     *StructuredOutput     `json:"structured_output,omitempty"`
	FallbackCredit       *FallbackCredit       `json:"fallback_credit,omitempty"`
	Constraints          []Constraint          `json:"constraints,omitempty"`
	PDF                  *PDF                  `json:"pdf,omitempty"`
	Document             *Document             `json:"document,omitempty"`
	Note                 string                `json:"note,omitempty"`
	Prices               []PriceBook           `json:"prices,omitempty"`
	// APIs say where one dialect differs from the rest of the file (For merges them in).
	APIs      []API      `json:"apis,omitempty"`
	Conflicts []Conflict `json:"conflicts,omitempty"`

	// Publisher is the provider that publishes the model.
	Publisher *Provider `json:"-"`
	// Provider is the provider whose API serves the model in this value: the publisher for a model file,
	// the platform for an offer's view (Offer.Model).
	Provider *Provider `json:"-"`
	// Offer is set on an offer's view: the platform offer the facts come from.
	Offer *Offer `json:"-"`
	// Location is set on a view made by At: the site, region and scope whose listing is merged in.
	Location Location `json:"-"`
	// Dialect is set on a view made by For: the dialect whose facts these are.
	Dialect string `json:"-"`
	// Overlay is what an overlay says of the model (Catalog.WithOverlay), on the model and its views; nil
	// for the catalog's facts alone. It changes no fact: Name, Options and the dialects' checks read it.
	Overlay *ModelOverlay `json:"-"`
	// DialectLifecycle is, on a view, the dialect's status for this model when the publisher labels it
	// (deprecated: still served).
	DialectLifecycle string `json:"dialect_lifecycle,omitempty"`
	raw              json.RawMessage
}

// Raw is the model file as JSON (for a view, the merged facts).
func (m *Model) Raw() json.RawMessage { return m.raw }

// Alias is another id the API takes for the model; the file writes it as a string, or as an object where the
// alias has a lifecycle of its own.
type Alias struct {
	ID        string          `json:"id"`
	Lifecycle string          `json:"lifecycle,omitempty"`
	Dates     *LifecycleDates `json:"dates,omitempty"`
	Note      string          `json:"note,omitempty"`
}

func (a *Alias) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		*a = Alias{}
		return json.Unmarshal(b, &a.ID)
	}
	type plain Alias
	return json.Unmarshal(b, (*plain)(a))
}

// AliasIDs are the aliases' ids.
func (m *Model) AliasIDs() []string {
	out := make([]string, len(m.Aliases))
	for i, a := range m.Aliases {
		out[i] = a.ID
	}
	return out
}

func parseModel(b []byte) (*Model, error) {
	var m Model
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	m.raw = append(json.RawMessage(nil), b...)
	return &m, nil
}

// Serves reports whether the model is served on a dialect.
func (m *Model) Serves(dialect string) bool {
	for _, d := range m.Dialects {
		if d == dialect {
			return true
		}
	}
	return false
}

// ServedOn reports whether a site of the serving provider serves the model, and the listing that says what
// differs there (nil: nothing differs).
func (m *Model) ServedOn(site string) (bool, *SiteListing) {
	if m.Sites == nil {
		return true, nil
	}
	for i := range m.Sites {
		if m.Sites[i].Site == site {
			return true, &m.Sites[i]
		}
	}
	return false, nil
}

// SiteListing is how one site, or the part of it its Regions, Scopes and Endpoints name, lists a model where it
// differs from the file; a site may have several listings with disjoint parts. Its capability blocks (Blocks)
// merge in as an apis block does (Model.At), its own APIs last.
type SiteListing struct {
	Site string `json:"site"`
	// IDs are the ids this site's requests name for the model instead of its id.
	IDs              []OfferID         `json:"ids,omitempty"`
	Lifecycle        string            `json:"lifecycle,omitempty"`
	Dates            *LifecycleDates   `json:"dates,omitempty"`
	ReleasedAt       string            `json:"released_at,omitempty"`
	Regions          []string          `json:"regions,omitempty"`
	Scopes           []string          `json:"scopes,omitempty"`
	Endpoints        []string          `json:"endpoints,omitempty"`
	AccessConditions []AccessCondition `json:"access_conditions,omitempty"`
	Migration        *Migration        `json:"migration,omitempty"`
	Note             string            `json:"note,omitempty"`
	Sources          []Source          `json:"sources,omitempty"`
	Unknown          []string          `json:"unknown,omitempty"`
	APIs             []API             `json:"apis,omitempty"`
	// Models are, on a service's listing, the models the service accepts on this site.
	Models []string `json:"models,omitempty"`
	Blocks
}

// API is how one dialect differs from the rest of a file (or of a site listing).
type API struct {
	Dialect string `json:"dialect"`
	// DialectLifecycle is the dialect's status for the model (deprecated: still served, slated to go);
	// DialectDates its lifecycle stages on this dialect where they differ from the file's.
	DialectLifecycle  string          `json:"dialect_lifecycle,omitempty"`
	DialectDates      *LifecycleDates `json:"dialect_dates,omitempty"`
	Regions           []string        `json:"regions,omitempty"`
	ProcessingRegions []string        `json:"processing_regions,omitempty"`
	Note              string          `json:"note,omitempty"`
	Sources           []Source        `json:"sources,omitempty"`
	// Unknown are paths of facts this dialect's documentation does not state.
	Unknown []string `json:"unknown,omitempty"`
	Blocks
}

// Blocks are the capability blocks an apis block or a site listing may carry, merged into the file's.
type Blocks struct {
	Text                 *Text                 `json:"text,omitempty"`
	Thinking             *Thinking             `json:"thinking,omitempty"`
	Modalities           *Modalities           `json:"modalities,omitempty"`
	Tools                *Tools                `json:"tools,omitempty"`
	Conversation         *Conversation         `json:"conversation,omitempty"`
	Delivery             *Delivery             `json:"delivery,omitempty"`
	Cache                *Cache                `json:"cache,omitempty"`
	TokenCountAPI        *bool                 `json:"token_count_api,omitempty"`
	RequestFields        map[string]bool       `json:"request_fields,omitempty"`
	StructuredOutput     *StructuredOutput     `json:"structured_output,omitempty"`
	Constraints          []Constraint          `json:"constraints,omitempty"`
	PDF                  *PDF                  `json:"pdf,omitempty"`
	Document             *Document             `json:"document,omitempty"`
	Image                *Image                `json:"image,omitempty"`
	MaxRequestSize       string                `json:"max_request_size,omitempty"`
	Modes                []Mode                `json:"modes,omitempty"`
	TextModes            []TextMode            `json:"text_modes,omitempty"`
	Video                *Video                `json:"video,omitempty"`
	Audio                *Audio                `json:"audio,omitempty"`
	Speech               *Speech               `json:"speech,omitempty"`
	Transcription        *Transcription        `json:"transcription,omitempty"`
	Embedding            *Embedding            `json:"embedding,omitempty"`
	Parameters           []Parameter           `json:"parameters,omitempty"`
	RecommendedSampling  map[string]string     `json:"recommended_sampling,omitempty"`
	RequestFieldDefaults []RequestFieldDefault `json:"request_field_defaults,omitempty"`
	TokenCounting        *TokenCounting        `json:"token_counting,omitempty"`
	FallbackCredit       *FallbackCredit       `json:"fallback_credit,omitempty"`
	Watermark            *Watermark            `json:"watermark,omitempty"`
}

// LifecycleDates are the lifecycle stages the source announces, each an instant (ParseInstant).
type LifecycleDates struct {
	AnnouncedAt      string `json:"announced_at,omitempty"`
	DeprecatedAt     string `json:"deprecated_at,omitempty"`
	EndOfSaleAt      string `json:"end_of_sale_at,omitempty"`
	RetiresAt        string `json:"retires_at,omitempty"`
	RetiresNotBefore string `json:"retires_not_before,omitempty"`
	ExtendedAccessAt string `json:"extended_access_at,omitempty"`
}

// Migration is where a publisher moves a model's users.
type Migration struct {
	// Suggested are ids the publisher suggests: catalog ids, or in an offer the platform's own ids.
	Suggested []string `json:"suggested,omitempty"`
	// Automatic are the steps that happen to requests still naming the model; Step picks the one for a request.
	Automatic []MigrationStep `json:"automatic,omitempty"`
	At        string          `json:"at,omitempty"`
	// ResolvesToLatest: an automatic target resolves to its latest version at the switch.
	ResolvesToLatest *bool    `json:"resolves_to_latest,omitempty"`
	CarriedSettings  []string `json:"carried_settings,omitempty"`
	// Uncatalogued are target ids the source names that no catalog file holds.
	Uncatalogued []string `json:"uncatalogued,omitempty"`
	Note         string   `json:"note,omitempty"`
	Sources      []Source `json:"sources,omitempty"`
}

// MigrationStep is what happens to requests where When holds: routed To a model, or an Outcome (shut_down,
// not_forced, undecided).
type MigrationStep struct {
	When    []Condition `json:"when,omitempty"`
	To      string      `json:"to,omitempty"`
	Outcome string      `json:"outcome,omitempty"`
	Note    string      `json:"note,omitempty"`
}

// Step returns the automatic step for a request: of the steps whose conditions all hold, the one with the most.
func (g *Migration) Step(a Attrs) (MigrationStep, bool) {
	if g == nil {
		return MigrationStep{}, false
	}
	return mostSpecific(g.Automatic, a, func(s MigrationStep) []Condition { return s.When })
}

// mostSpecific returns, of the entries whose conditions all hold, the one with the most conditions.
func mostSpecific[T any](l []T, a Attrs, when func(T) []Condition) (T, bool) {
	best, n := -1, -1
	for i, x := range l {
		if c := when(x); AllHold(c, a) && len(c) > n {
			best, n = i, len(c)
		}
	}
	if best < 0 {
		var zero T
		return zero, false
	}
	return l[best], true
}

// Version is one version a moving id has served.
type Version struct {
	Label      string  `json:"label"`
	ReleasedAt string  `json:"released_at,omitempty"`
	Current    bool    `json:"current,omitempty"`
	Note       string  `json:"note,omitempty"`
	Source     *Source `json:"source,omitempty"`
}

// VariantOf names the model a variant is, and what differs.
type VariantOf struct {
	ID        string   `json:"id"`
	DiffersIn []string `json:"differs_in,omitempty"`
	Note      string   `json:"note,omitempty"`
}

// AccessCondition is a condition an account must meet (kind top_up_at_least, balance_at_least,
// savings_plan_at_least, pack_at_least, registered_before, paying_customer_since, real_name_verified,
// allow_listed, plan_required, approval_required), or a group of alternatives (AnyOf: any one will do).
type AccessCondition struct {
	Kind     string `json:"kind,omitempty"`
	Amount   string `json:"amount,omitempty"`
	Currency string `json:"currency,omitempty"`
	At       string `json:"at,omitempty"`
	Locked   bool   `json:"locked,omitempty"`
	// Boundary "unstated": the sources disagree on whether exactly Amount qualifies.
	Boundary string `json:"boundary,omitempty"`
	// Packs are the provider's packs (by key) a pack or savings-plan condition counts; empty: any.
	Packs []string `json:"packs,omitempty"`
	// When limits the condition to accounts where these hold (account has pay_by_credits); empty: always.
	When   []Condition       `json:"when,omitempty"`
	AnyOf  []AccessCondition `json:"any_of,omitempty"`
	Note   string            `json:"note,omitempty"`
	Source *Source           `json:"source,omitempty"`
}

// Mode is a service mode (batch, flex, priority, fast, ...).
type Mode struct {
	Name              string          `json:"name"`
	Lifecycle         string          `json:"lifecycle,omitempty"`
	Dates             *LifecycleDates `json:"dates,omitempty"`
	ProcessingRegions []string        `json:"processing_regions,omitempty"`
	Note              string          `json:"note,omitempty"`
	Sources           []Source        `json:"sources,omitempty"`
	// Select lists the ways a request chooses the mode; any one of them does.
	Select []ModeSelect `json:"select,omitempty"`
	// Available false: the source says the model does not offer this mode.
	Available *bool `json:"available,omitempty"`
	// OverLimit is what a request beyond the mode's limits gets: downgraded, rejected.
	OverLimit string `json:"over_limit,omitempty"`
	// BilledBy names the response field whose tier is the one billed.
	BilledBy *struct {
		ResponseField string `json:"response_field"`
	} `json:"billed_by,omitempty"`
	// FallbackTo is the mode (or standard) a request runs in where this one cannot serve it.
	FallbackTo string `json:"fallback_to,omitempty"`
	// FallbackWhen is what makes the provider fall back: rate_limit, traffic_surge, capacity.
	FallbackWhen []string `json:"fallback_when,omitempty"`
	// ChangeableAfterSubmit false: a task's mode cannot be changed once submitted.
	ChangeableAfterSubmit *bool `json:"changeable_after_submit,omitempty"`
	// MaxWait is how long a request may wait; OnTimeout what it then gets (error, standard).
	MaxWait *struct {
		Header    string `json:"header"`
		Max       string `json:"max,omitempty"`
		OnTimeout string `json:"on_timeout,omitempty"`
		Note      string `json:"note,omitempty"`
	} `json:"max_wait,omitempty"`
	// Requires lists account features the mode needs.
	Requires []string `json:"requires,omitempty"`
	// Window is a batch's completion window: the field and its shortest and longest value.
	Window *struct {
		Field string `json:"field,omitempty"`
		Min   string `json:"min,omitempty"`
		Max   string `json:"max,omitempty"`
		Note  string `json:"note,omitempty"`
	} `json:"window,omitempty"`
	ResultRetention string `json:"result_retention,omitempty"`
	CancelAfter     string `json:"cancel_after,omitempty"`
	// Limits are limits of a job in this mode (a batch file).
	Limits *struct {
		MaxRequests        *int     `json:"max_requests,omitempty"`
		MaxFileSize        string   `json:"max_file_size,omitempty"`
		MaxLineSize        string   `json:"max_line_size,omitempty"`
		SingleModel        *bool    `json:"single_model,omitempty"`
		RequiredFields     []string `json:"required_fields,omitempty"`
		ExpectedCompletion string   `json:"expected_completion,omitempty"`
		Note               string   `json:"note,omitempty"`
	} `json:"limits,omitempty"`
}

// ModeSelect is one way a request chooses a mode: fields to set, an endpoint to call, a header to send, or a
// setting outside the request.
type ModeSelect struct {
	Fields   map[string]any `json:"fields,omitempty"` // dotted path -> string, bool or nil
	Endpoint string         `json:"endpoint,omitempty"`
	Header   *Header        `json:"header,omitempty"`
	Setting  string         `json:"setting,omitempty"` // account, project, deployment: chosen outside the request
	// Lifecycle is this way's own (deprecated: slated to go).
	Lifecycle string `json:"lifecycle,omitempty"`
}

// PerRequest reports whether a single request can select the mode this way.
func (s ModeSelect) PerRequest() bool { return s.Endpoint == "" && s.Setting == "" }

// Header is a request header (for anthropic-beta, one member of its comma-separated list).
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Mode returns a service mode by name.
func (m *Model) Mode(name string) (Mode, bool) {
	for _, x := range m.Modes {
		if x.Name == name {
			return x, true
		}
	}
	return Mode{}, false
}

// HasMode reports whether the model offers a service mode.
func (m *Model) HasMode(name string) bool {
	for _, x := range m.Modes {
		if x.Name == name {
			return x.Available == nil || *x.Available
		}
	}
	return false
}

// Text holds token limits as the source states them.
type Text struct {
	ContextWindow       *int  `json:"context_window,omitempty"`
	MaxInputTokens      *int  `json:"max_input_tokens,omitempty"`
	MaxOutputTokens     *int  `json:"max_output_tokens,omitempty"`
	OutputUnlimited     bool  `json:"output_unlimited,omitempty"`
	DefaultOutputTokens *int  `json:"default_output_tokens,omitempty"`
	Reasoning           *bool `json:"reasoning,omitempty"`
	MaxReasoningTokens  *int  `json:"max_reasoning_tokens,omitempty"`
	// ReasoningCountsTowardOutput: reasoning counts against MaxOutputTokens.
	ReasoningCountsTowardOutput *bool    `json:"reasoning_counts_toward_output,omitempty"`
	SharedContextBudget         *bool    `json:"shared_context_budget,omitempty"`
	Tokenizer                   string   `json:"tokenizer,omitempty"`
	ReasoningPreserved          *bool    `json:"reasoning_preserved,omitempty"`
	ResumableOutput             *bool    `json:"resumable_output,omitempty"`
	Sources                     []Source `json:"sources,omitempty"`
	// OutputOverContext is what a request gets whose input plus output exceeds the context: lowered, rejected.
	OutputOverContext string `json:"output_over_context,omitempty"`
	// AsPublished holds limits the source prints only abbreviated ("256K"), by field.
	AsPublished *AsPublished `json:"as_published,omitempty"`
	// When are limits that hold where their conditions hold (Limits).
	When []TextWhen `json:"when,omitempty"`
	// OutputFields are the request fields that cap the output, per dialect, and what each counts.
	OutputFields []OutputField `json:"output_fields,omitempty"`
}

// AsPublished are limits a source prints only abbreviated ("256K"), whose count is then unknown.
type AsPublished struct {
	ContextWindow       string `json:"context_window,omitempty"`
	MaxInputTokens      string `json:"max_input_tokens,omitempty"`
	MaxOutputTokens     string `json:"max_output_tokens,omitempty"`
	DefaultOutputTokens string `json:"default_output_tokens,omitempty"`
	MaxReasoningTokens  string `json:"max_reasoning_tokens,omitempty"`
}

// OutputField is a request field that caps a response's output on a dialect: Counts answer (the answer
// only) or answer_and_reasoning, with its default and largest value.
type OutputField struct {
	Dialect string `json:"dialect"`
	Field   string `json:"field"`
	Counts  string `json:"counts"`
	Default *int   `json:"default,omitempty"`
	Max     *int   `json:"max,omitempty"`
	// OverLimit is what output beyond the cap gets: truncated (no error), rejected.
	OverLimit string `json:"over_limit,omitempty"`
	Note      string `json:"note,omitempty"`
}

// RequestFieldDefault is the default the API applies to a dialect request field a request leaves out, where
// its conditions hold.
type RequestFieldDefault struct {
	Field string      `json:"field"`
	Value any         `json:"value"` // string or bool
	When  []Condition `json:"when,omitempty"`
	Note  string      `json:"note,omitempty"`
}

// FieldDefault returns the default of a dialect request field for a request: of the entries for the field
// whose conditions hold, the one with the most conditions.
func (m *Model) FieldDefault(field string, a Attrs) (any, bool) {
	var l []RequestFieldDefault
	for _, d := range m.RequestFieldDefaults {
		if d.Field == field {
			l = append(l, d)
		}
	}
	d, ok := mostSpecific(l, a, func(d RequestFieldDefault) []Condition { return d.When })
	return d.Value, ok
}

// OutputField returns the output field a dialect caps output with, by name.
func (t *Text) OutputField(dialect, field string) (OutputField, bool) {
	if t != nil {
		for _, f := range t.OutputFields {
			if f.Dialect == dialect && f.Field == field {
				return f, true
			}
		}
	}
	return OutputField{}, false
}

// TextWhen sets limits where its conditions hold.
type TextWhen struct {
	When                []Condition  `json:"when"`
	Note                string       `json:"note,omitempty"`
	ContextWindow       *int         `json:"context_window,omitempty"`
	MaxInputTokens      *int         `json:"max_input_tokens,omitempty"`
	MaxOutputTokens     *int         `json:"max_output_tokens,omitempty"`
	DefaultOutputTokens *int         `json:"default_output_tokens,omitempty"`
	MaxReasoningTokens  *int         `json:"max_reasoning_tokens,omitempty"`
	AsPublished         *AsPublished `json:"as_published,omitempty"`
}

// TextMode holds limits that hold only in a named mode (long_context).
type TextMode struct {
	Mode   string `json:"mode"`
	Limits Text   `json:"limits"`
	Note   string `json:"note,omitempty"`
}

// Limits returns the text limits for a request: of the When entries whose conditions all hold, the one
// with the most conditions sets the fields it states over the block's own; a limit it states only as
// published replaces the block's count.
func (t *Text) Limits(a Attrs) Text {
	if t == nil {
		return Text{}
	}
	out := *t
	out.When = nil
	best, ok := mostSpecific(t.When, a, func(w TextWhen) []Condition { return w.When })
	if !ok {
		return out
	}
	ap := AsPublished{}
	if t.AsPublished != nil {
		ap = *t.AsPublished
	}
	for _, p := range []struct {
		dst   **int
		src   *int
		dstAP *string
		srcAP string
	}{{&out.ContextWindow, best.ContextWindow, &ap.ContextWindow, pub(best.AsPublished).ContextWindow},
		{&out.MaxInputTokens, best.MaxInputTokens, &ap.MaxInputTokens, pub(best.AsPublished).MaxInputTokens},
		{&out.MaxOutputTokens, best.MaxOutputTokens, &ap.MaxOutputTokens, pub(best.AsPublished).MaxOutputTokens},
		{&out.DefaultOutputTokens, best.DefaultOutputTokens, &ap.DefaultOutputTokens, pub(best.AsPublished).DefaultOutputTokens},
		{&out.MaxReasoningTokens, best.MaxReasoningTokens, &ap.MaxReasoningTokens, pub(best.AsPublished).MaxReasoningTokens}} {
		if p.src != nil {
			*p.dst, *p.dstAP = p.src, ""
		}
		if p.srcAP != "" {
			*p.dst, *p.dstAP = nil, p.srcAP
		}
	}
	if ap != (AsPublished{}) {
		out.AsPublished = &ap
	} else {
		out.AsPublished = nil
	}
	return out
}

func pub(a *AsPublished) AsPublished {
	if a == nil {
		return AsPublished{}
	}
	return *a
}

type Thinking struct {
	// Control names the code that renders a mode and level into a request.
	Control string            `json:"control,omitempty"`
	Modes   []ThinkingMode    `json:"modes,omitempty"`
	Levels  []ThinkingLevel   `json:"levels,omitempty"`
	Display []ThinkingDisplay `json:"display,omitempty"`
	// Replay says how the API takes earlier reasoning back in later turns.
	Replay *Replay `json:"replay,omitempty"`
	// Carrier is where a response carries reasoning: field, or inline_tags (between InlineTags).
	Carrier    string `json:"carrier,omitempty"`
	InlineTags *struct {
		Open  string `json:"open"`
		Close string `json:"close"`
	} `json:"inline_tags,omitempty"`
	// CanTurnOff: false, the source says thinking cannot be turned off; nil, unknown.
	CanTurnOff *bool `json:"can_turn_off,omitempty"`
	// Unsupported are words the source says the model does not support; Unlisted says what any word not
	// named gets (nil: unknown).
	Unsupported []UnsupportedWord `json:"unsupported,omitempty"`
	Unlisted    *Unlisted         `json:"unlisted,omitempty"`
	// Interleaved: the model can think between tool calls within one turn.
	Interleaved *bool `json:"interleaved,omitempty"`
	// ReadsBlocksFrom are the other models whose thinking blocks this one reads; empty and non-nil: none.
	ReadsBlocksFrom      []BlockSource `json:"reads_blocks_from,omitempty"`
	BlocksBoundToAccount *bool         `json:"blocks_bound_to_account,omitempty"`
	// EncryptedReturned is when reasoning comes back encrypted: always, on_request, when_not_stored.
	EncryptedReturned string `json:"encrypted_returned,omitempty"`
	// PrefixCheck is what stale thinking blocks sent back get: error, error_or_pass, not_checked, dropped.
	PrefixCheck   string  `json:"prefix_check,omitempty"`
	BudgetToLevel *bool   `json:"budget_to_level,omitempty"`
	Note          string  `json:"note,omitempty"`
	Source        *Source `json:"source,omitempty"`
}

// BlockSource names models, or families of them, whose thinking blocks a model reads.
type BlockSource struct {
	Models   []string `json:"models,omitempty"`
	Families []string `json:"families,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// UnsupportedWord is a thinking level or mode word the model does not support, on the dialects and
// endpoints named (empty: all); Response is error (the request fails) or unstated.
type UnsupportedWord struct {
	Word      string   `json:"word"`
	Of        string   `json:"of"` // level, mode
	Response  string   `json:"response"`
	Dialects  []string `json:"dialects,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	Note      string   `json:"note,omitempty"`
	Sources   []Source `json:"sources,omitempty"`
}

// Accepts reports whether the model supports a thinking word of kind ("level" or "mode") at an endpoint (key,
// empty: unknown): known is false when the catalog does not say.
func (t *Thinking) Accepts(of, word, dialect, endpoint string) (takes, known bool) {
	if t == nil {
		return false, false
	}
	if of == "level" {
		if _, ok := t.LevelFor(word, dialect, endpoint); ok {
			return true, true
		}
	} else if _, ok := t.Mode(word); ok {
		return true, true
	}
	for _, r := range t.Unsupported {
		if r.Of == of && r.Word == word && (len(r.Dialects) == 0 || contains(r.Dialects, dialect)) &&
			(len(r.Endpoints) == 0 || contains(r.Endpoints, endpoint)) {
			return false, true
		}
	}
	if t.Unlisted == nil || (t.Unlisted.Of != "" && t.Unlisted.Of != of) {
		return false, false
	}
	switch t.Unlisted.Gets {
	case "rejected":
		return false, true
	case "passed_through", "accepted":
		return true, true
	}
	return false, false
}

// Unlisted is what a thinking word the model's lists do not name gets: rejected (the source says other
// values return an error), passed_through (sent on as they are), accepted (taken, with what they do not
// stated) or unknown; and the page that says so. Of limits it to level or mode words (empty: both).
type Unlisted struct {
	Gets   string  `json:"gets"`
	Of     string  `json:"of,omitempty"`
	Source *Source `json:"source"`
}

// Replay is how an API takes the model's earlier reasoning back: in Field (reasoning_content), or in the
// dialect's own reasoning blocks when Field is empty, under the rule that applies to the request.
type Replay struct {
	Field string       `json:"field,omitempty"`
	Rules []ReplayRule `json:"rules"`
	// OnInvalid is what sent-back reasoning failing the API's check gets: error, ignored.
	OnInvalid string `json:"on_invalid,omitempty"`
	// Precedence: where several fields carry reasoning back in one turn, the first sent in this order is used.
	Precedence []string `json:"precedence,omitempty"`
	// Requirements are what reasoning sent back by hand must keep: item_ids, encrypted_content,
	// items_since_last_user_message.
	Requirements []string `json:"requirements,omitempty"`
	// ServerRetention is what reasoning the server keeps itself: none, tool_loop, all.
	ServerRetention string `json:"server_retention,omitempty"`
	// BilledAs is the meter sent-back reasoning is billed as.
	BilledAs string `json:"billed_as,omitempty"`
	// SelectedBy is the request field that turns use of sent-back reasoning on or off, and its default.
	SelectedBy *struct {
		Field   string `json:"field"`
		Default any    `json:"default,omitempty"`
		Note    string `json:"note,omitempty"`
	} `json:"selected_by,omitempty"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// ReplayRule says whether earlier reasoning must be sent back (required), is used when sent (used) or is
// taken without effect (ignored), where its conditions hold.
type ReplayRule struct {
	Send      string      `json:"send"`
	OnMissing string      `json:"on_missing,omitempty"`
	When      []Condition `json:"when,omitempty"`
	Note      string      `json:"note,omitempty"`
}

// Rule returns the rule for a request: of those whose conditions all hold, the one with the most.
func (r *Replay) Rule(a Attrs) (ReplayRule, bool) {
	var best *ReplayRule
	if r != nil {
		for i := range r.Rules {
			x := &r.Rules[i]
			if AllHold(x.When, a) && (best == nil || len(x.When) > len(best.When)) {
				best = x
			}
		}
	}
	if best == nil {
		return ReplayRule{}, false
	}
	return *best, true
}

type ThinkingMode struct {
	Name    string `json:"name"`
	Thinks  string `json:"thinks,omitempty"` // yes, no, dynamic, between_tools; empty: not stated
	Default bool   `json:"default,omitempty"`
	// Levels the mode works with; empty: every level.
	Levels      []string `json:"levels,omitempty"`
	BudgetRange *Bounds  `json:"budget_range,omitempty"`
	Lifecycle   string   `json:"lifecycle,omitempty"`
	Note        string   `json:"note,omitempty"`
}

type ThinkingLevel struct {
	Name    string `json:"name"`
	Value   string `json:"value,omitempty"` // the word sent upstream, when it differs
	Anchor  string `json:"anchor,omitempty"`
	Default bool   `json:"default,omitempty"`
	Thinks  string `json:"thinks,omitempty"` // no: the model does not think at this level
	// TreatedAs names the level the model actually thinks at when it is sent this one.
	TreatedAs string `json:"treated_as,omitempty"`
	// Agents is how many agents the model runs at this level.
	Agents *int `json:"agents,omitempty"`
	// Aliases are other words a dialect or endpoint takes for this level.
	Aliases []LevelAlias `json:"aliases,omitempty"`
	Note    string       `json:"note,omitempty"`
}

// LevelAlias is another word for a thinking level, on some dialects or endpoints (empty: every one).
type LevelAlias struct {
	Word      string   `json:"word"`
	Dialects  []string `json:"dialects,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	Note      string   `json:"note,omitempty"`
}

// LegacyID is a retired model's id the API takes and answers with this model.
type LegacyID struct {
	ID        string `json:"id"`
	RetiredAt string `json:"retired_at,omitempty"`
	// ThinkingLevel is the fixed level such a request is answered at.
	ThinkingLevel string `json:"thinking_level,omitempty"`
	// When limits the id to requests where these hold (a key kind); elsewhere it is not this model's.
	When []Condition `json:"when,omitempty"`
	// Parameters are request fields fixed for such a request, and their values.
	Parameters map[string]string `json:"parameters,omitempty"`
	Note       string            `json:"note,omitempty"`
	Source     *Source           `json:"source,omitempty"`
}

// Wire is the word a request sends for the level.
func (l ThinkingLevel) Wire() string {
	if l.Value != "" {
		return l.Value
	}
	return l.Name
}

type ThinkingDisplay struct {
	Name  string `json:"name"`
	Shows string `json:"shows"` // full, summary, progress, nothing
	// WireValue false: the request carries no display value for this setting; a header the constraints on
	// thinking.display.<name> name turns it on alone (Sent).
	WireValue *bool `json:"wire_value,omitempty"`
	Default   bool  `json:"default,omitempty"`
	// TokensOf is what usage's reasoning tokens count (and billing and effort act on): full, where the
	// display shows less.
	TokensOf  string `json:"tokens_of,omitempty"`
	Lifecycle string `json:"lifecycle,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Sent reports whether a request selects the display by sending its name in the control's display field.
func (d ThinkingDisplay) Sent() bool { return d.WireValue == nil || *d.WireValue }

// Level returns a thinking level by name.
func (t *Thinking) Level(name string) (ThinkingLevel, bool) {
	if t != nil {
		for _, l := range t.Levels {
			if l.Name == name {
				return l, true
			}
		}
	}
	return ThinkingLevel{}, false
}

// LevelFor returns the level a word names on a dialect and endpoint (empty: any): a level's name, else a
// level alias that applies there.
func (t *Thinking) LevelFor(word, dialect, endpoint string) (ThinkingLevel, bool) {
	if l, ok := t.Level(word); ok {
		return l, true
	}
	if t != nil {
		for _, l := range t.Levels {
			for _, a := range l.Aliases {
				if a.Word == word && (len(a.Dialects) == 0 || contains(a.Dialects, dialect)) &&
					(len(a.Endpoints) == 0 || contains(a.Endpoints, endpoint)) {
					return l, true
				}
			}
		}
	}
	return ThinkingLevel{}, false
}

// Mode returns a thinking mode by name.
func (t *Thinking) Mode(name string) (ThinkingMode, bool) {
	if t != nil {
		for _, x := range t.Modes {
			if x.Name == name {
				return x, true
			}
		}
	}
	return ThinkingMode{}, false
}

type Modalities struct {
	Input   []string `json:"input,omitempty"`
	Output  []string `json:"output,omitempty"`
	Sources []Source `json:"sources,omitempty"`
}

// Choices is a closed set of values a request can choose.
type Choices struct {
	Values  []string `json:"values"`
	Default string   `json:"default,omitempty"`
	Note    string   `json:"note,omitempty"`
	Source  *Source  `json:"source,omitempty"`
}

// Reads reports whether the model takes a modality (or pdf) as input; known is false when the catalog does
// not say.
func (m *Model) Reads(modality string) (reads, known bool) {
	if modality == "pdf" {
		if m.PDF == nil {
			return false, false
		}
		return m.PDF.Available == nil || *m.PDF.Available, true
	}
	if m.Modalities == nil || m.Modalities.Input == nil {
		return false, false
	}
	for _, x := range m.Modalities.Input {
		if x == modality {
			return true, true
		}
	}
	return false, true
}

// Builtin finds a built-in tool by neutral name, server-run first; server reports which list it is in.
func (t *Tools) Builtin(name string) (tool BuiltinTool, server, ok bool) {
	if t == nil {
		return BuiltinTool{}, false, false
	}
	for _, x := range t.Server {
		if x.Name == name {
			return x, true, true
		}
	}
	for _, x := range t.Client {
		if x.Name == name {
			return x, false, true
		}
	}
	return BuiltinTool{}, false, false
}

// BuiltinFor finds a built-in tool by neutral name on one side: client-run when client, else server-run
// first, then client-run.
func (t *Tools) BuiltinFor(name string, client bool) (BuiltinTool, bool) {
	if t == nil {
		return BuiltinTool{}, false
	}
	if client {
		for _, x := range t.Client {
			if x.Name == name {
				return x, true
			}
		}
		return BuiltinTool{}, false
	}
	bt, _, ok := t.Builtin(name)
	return bt, ok
}

// Constraint is where a capability does not hold.
type Constraint struct {
	Target  string          `json:"target"`
	Effect  string          `json:"effect"` // unavailable, default_only, range, not_with, not_value, ignored, clamped, needs_header, restricted, max_items, unchanged, ...
	Min     *json.Number    `json:"min,omitempty"`
	Max     *json.Number    `json:"max,omitempty"`
	With    string          `json:"with,omitempty"`
	Default *json.Number    `json:"default,omitempty"`
	Value   json.RawMessage `json:"value,omitempty"`
	Number  *json.Number    `json:"number,omitempty"`
	Header  *Header         `json:"header,omitempty"`
	Headers []Header        `json:"headers,omitempty"` // alternatives: any one will do
	When    []Condition     `json:"when,omitempty"`
	Note    string          `json:"note,omitempty"`
	Sources []Source        `json:"sources,omitempty"`
	// Lifecycle deprecated: the behaviour the constraint is about is slated to change.
	Lifecycle string `json:"lifecycle,omitempty"`
	// MaxExclusive: with range, Max itself is outside the range.
	MaxExclusive bool `json:"max_exclusive,omitempty"`
}

// Condition is one condition on the request.
type Condition struct {
	Attr   string       `json:"attr"`
	Op     string       `json:"op"`
	Number *json.Number `json:"number,omitempty"`
	// Boundary "unstated": the sources do not say whether the condition holds at exactly Number; Op is > or
	// <, and at exactly Number the condition is undecided (it does not hold, and an evaluation that can
	// report it, as Price does, says so instead of picking a side).
	Boundary string `json:"boundary,omitempty"`
	// NumberMax, with Boundary unstated, is the highest value the boundary may have (a threshold printed
	// as 512k); the condition is undecided from Number to NumberMax.
	NumberMax *json.Number `json:"number_max,omitempty"`
	// AttrValue names another number attribute the attribute is compared with (input_video_seconds <=
	// output_video_seconds), in place of Number.
	AttrValue string   `json:"attr_value,omitempty"`
	String    string   `json:"string,omitempty"`
	Strings   []string `json:"strings,omitempty"`
	// Time is an inline time window; Window names a provider time window instead.
	Time   *TimeWindows `json:"time,omitempty"`
	Window string       `json:"window,omitempty"`
}

// TimeWindows are times of the week in a time zone: ISO weekdays (1 Monday to 7 Sunday) and
// HH:MM-HH:MM hours, end exclusive; days of ExceptCalendars are outside them; JudgedAt says which moment of a
// request is tested (request_start, request_completion, billing_time, unstated; empty: not stated).
type TimeWindows struct {
	TimeZone string `json:"time_zone"`
	Windows  []struct {
		Weekdays []int    `json:"weekdays"`
		Hours    []string `json:"hours"`
	} `json:"windows"`
	ExceptCalendars []string `json:"except_calendars,omitempty"`
	JudgedAt        string   `json:"judged_at,omitempty"`
}

// Holds reports whether t falls in one of the weekly windows (calendars aside); false when the time zone is
// unknown here.
func (w *TimeWindows) Holds(t time.Time) bool {
	loc, err := time.LoadLocation(w.TimeZone)
	if err != nil {
		return false
	}
	t = t.In(loc)
	day := (int(t.Weekday())+6)%7 + 1
	minute := t.Hour()*60 + t.Minute()
	for _, x := range w.Windows {
		in := false
		for _, d := range x.Weekdays {
			in = in || d == day
		}
		if !in {
			continue
		}
		for _, h := range x.Hours {
			var h1, m1, h2, m2 int
			if n, _ := fmt.Sscanf(h, "%d:%d-%d:%d", &h1, &m1, &h2, &m2); n == 4 && minute >= h1*60+m1 && minute < h2*60+m2 {
				return true
			}
		}
	}
	return false
}

// within reports whether a request is in the windows: at Attrs.Completed where they are judged at
// completion (zero: unknown, the condition does not hold), else at Attrs.Time; a day of a listed calendar is
// outside them. A calendar the source names without its days cannot be decided: the request is taken to be on
// none of them, and ev records the assumption.
func (w *TimeWindows) within(a Attrs, ev *env) bool {
	t := a.Time
	if w.JudgedAt == "request_completion" {
		t = a.Completed
	}
	if t.IsZero() || !w.Holds(t) {
		return false
	}
	loc, _ := time.LoadLocation(w.TimeZone)
	day := t.In(loc).Format("2006-01-02")
	for _, k := range w.ExceptCalendars {
		cal, ok := ev.calendar(k)
		switch {
		case !ok || cal.Dates == nil:
			ev.assume("not a " + k + " day")
		case contains(cal.Dates, day):
			return false
		}
	}
	return true
}

// Attrs are the attributes of a request conditions are checked against: strings (mode, region,
// thinking_level, dialect, billing_tier, ...), string sets (tool_types) and numbers (input_tokens).
type Attrs struct {
	Strings map[string]string
	Sets    map[string][]string
	// Numbers are exact: conditions compare them with their numbers exactly. The catalog never modifies a
	// value; a caller sharing one between Attrs must not either.
	Numbers map[string]*big.Rat
	// Time is when the request is made; zero: conditions on time never hold (Price takes the current time).
	Time time.Time
	// Completed is when the request completed; zero: unknown (windows judged at completion never hold).
	Completed time.Time
}

// env is what evaluating conditions needs beyond the request: the provider's named windows and calendars,
// and the assumptions made where the catalog cannot decide.
type env struct {
	prov    *Provider
	assumes []string
	// undecided are conditions met at a boundary the sources leave open (Condition.Boundary).
	undecided []string
}

func (e *env) calendar(key string) (Calendar, bool) {
	if e != nil && e.prov != nil {
		for _, c := range e.prov.Calendars {
			if c.Key == key {
				return c, true
			}
		}
	}
	return Calendar{}, false
}

func (e *env) undecide(s string) {
	if e != nil && !contains(e.undecided, s) {
		e.undecided = append(e.undecided, s)
	}
}

func (e *env) assume(s string) {
	if e != nil && !contains(e.assumes, s) {
		e.assumes = append(e.assumes, s)
	}
}

// Holds reports whether the condition holds. An attribute the request does not have never holds; a named
// time window never holds here, where the provider is unknown (Model.Applying and Price resolve it).
func (c Condition) Holds(a Attrs) bool { return c.holds(a, nil) }

func (c Condition) holds(a Attrs, ev *env) bool {
	if c.Op == "within" {
		w := c.Time
		if c.Window != "" {
			if ev == nil || ev.prov == nil {
				return false
			}
			nw, ok := ev.prov.TimeWindows[c.Window]
			if !ok {
				return false
			}
			w = &nw
		}
		return w != nil && w.within(a, ev)
	}
	if s, ok := a.Strings[c.Attr]; ok {
		switch c.Op {
		case "is":
			return s == c.String
		case "is_not":
			return s != c.String
		case "in":
			return contains(c.Strings, s)
		case "not_in":
			return !contains(c.Strings, s)
		}
		return false
	}
	if set, ok := a.Sets[c.Attr]; ok {
		switch c.Op {
		case "has":
			return contains(set, c.String)
		case "lacks":
			return !contains(set, c.String)
		}
		return false
	}
	if n, ok := a.Numbers[c.Attr]; ok && n != nil && (c.Number != nil || c.AttrValue != "") {
		var cmp int
		if c.AttrValue != "" {
			v := a.Numbers[c.AttrValue]
			if v == nil {
				return false
			}
			cmp = n.Cmp(v)
		} else if cmp, ok = cmpNumber(n, string(*c.Number)); !ok {
			return false
		}
		if c.Boundary == "unstated" && c.Number != nil {
			hiCmp := cmp
			if c.NumberMax != nil {
				if hiCmp, ok = cmpNumber(n, string(*c.NumberMax)); !ok {
					return false
				}
			}
			if cmp >= 0 && hiCmp <= 0 {
				ev.undecide(c.Attr + " " + string(*c.Number) + ": the sources do not say which side of the boundary it is on")
				return false
			}
			if c.NumberMax != nil && c.Op == ">" {
				cmp = hiCmp // above the whole open range
			}
		}
		switch c.Op {
		case ">":
			return cmp > 0
		case ">=":
			return cmp >= 0
		case "<":
			return cmp < 0
		case "<=":
			return cmp <= 0
		case "==":
			return cmp == 0
		}
	}
	return false
}

// cmpNumber compares n with the number s exactly: -1, 0 or +1 as n is less than, equal to or greater than
// s; false where s is not a number. A decimal of at most 18 digits against a fraction of int64 terms (token
// counts, seconds, the catalog's thresholds) is compared without allocating.
func cmpNumber(n *big.Rat, s string) (int, bool) {
	p, q, ok := smallDecimal(s)
	if !ok || !n.Num().IsInt64() || !n.IsInt() && !n.Denom().IsInt64() {
		v, ok := parseRat(s)
		if !ok {
			return 0, false
		}
		return n.Cmp(v), true
	}
	a, b := n.Num().Int64(), int64(1)
	if !n.IsInt() {
		b = n.Denom().Int64()
	}
	// a/b against p/q, b and q positive: a*q against p*b, in 128 bits
	sa, sp := sign(a), sign(p)
	if sa != sp || sa == 0 {
		return sign(int64(sa - sp)), true
	}
	hi1, lo1 := bits.Mul64(abs(a), uint64(q))
	hi2, lo2 := bits.Mul64(abs(p), uint64(b))
	c := 0
	switch {
	case hi1 != hi2:
		c = cmpUint(hi1, hi2)
	default:
		c = cmpUint(lo1, lo2)
	}
	return c * sa, true
}

// smallDecimal reads s, an optionally negative decimal of at most 18 digits and no exponent, as p/q.
func smallDecimal(s string) (p, q int64, ok bool) {
	q = 1
	i, digits, point := 0, 0, false
	if len(s) > 0 && s[0] == '-' {
		i = 1
	}
	for j := i; j < len(s); j++ {
		switch c := s[j]; {
		case c >= '0' && c <= '9' && digits < 18:
			digits++
			p = p*10 + int64(c-'0')
			if point {
				q *= 10
			}
		case c == '.' && !point && digits > 0 && j+1 < len(s):
			point = true
		default:
			return 0, 0, false
		}
	}
	if digits == 0 {
		return 0, 0, false
	}
	if i == 1 {
		p = -p
	}
	return p, q, true
}

func sign(x int64) int {
	switch {
	case x < 0:
		return -1
	case x > 0:
		return 1
	}
	return 0
}

func abs(x int64) uint64 {
	if x < 0 {
		return -uint64(x)
	}
	return uint64(x)
}

func cmpUint(x, y uint64) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// AllHold reports whether every condition holds (named time windows do not; see Condition.Holds).
func AllHold(cs []Condition, a Attrs) bool { return allHold(cs, a, nil) }

func allHold(cs []Condition, a Attrs, ev *env) bool {
	for _, c := range cs {
		if !c.holds(a, ev) {
			return false
		}
	}
	return true
}

// Applying returns the constraints whose conditions hold for a request.
func (m *Model) Applying(a Attrs) []Constraint {
	var out []Constraint
	a = m.WithParameterDefaults(a)
	ev := &env{prov: m.Provider}
	for _, c := range m.Constraints {
		if allHold(c.When, a, ev) {
			out = append(out, c)
		}
	}
	return out
}

// Decide evaluates conditions for a request in three states: hold, every condition holds; open, every
// one holds or is met at a boundary the sources leave open, at least one of them so (whether they hold
// is not known); neither, they do not hold.
func (m *Model) Decide(cs []Condition, a Attrs) (hold, open bool) {
	a = m.WithParameterDefaults(a)
	ev := &env{prov: m.Provider}
	for _, w := range cs {
		n := len(ev.undecided)
		if w.holds(a, ev) {
			continue
		}
		if len(ev.undecided) > n {
			open = true
			continue
		}
		return false, false
	}
	return !open, open
}

// ConstraintsFor sorts the constraints by whether they apply to a request: applying, those whose
// conditions all hold; undecided, those whose conditions all hold or are met at a boundary the sources
// leave open (Condition.Boundary unstated), at least one of them so: whether they apply is not known.
func (m *Model) ConstraintsFor(a Attrs) (applying, undecided []Constraint) {
	a = m.WithParameterDefaults(a)
	ev := &env{prov: m.Provider}
	for _, c := range m.Constraints {
		ev.undecided = ev.undecided[:0]
		open := false
		ok := true
		for _, w := range c.When {
			n := len(ev.undecided)
			if w.holds(a, ev) {
				continue
			}
			if len(ev.undecided) > n {
				open = true
				continue
			}
			ok = false
			break
		}
		switch {
		case ok && open:
			undecided = append(undecided, c)
		case ok:
			applying = append(applying, c)
		}
	}
	return applying, undecided
}

// Field reports how the model takes a request field: known false when the catalog does not say.
func (m *Model) Field(name string) (takes, known bool) {
	v, ok := m.RequestFields[name]
	return v, ok
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// TargetsField reports whether a constraint target is the request field name.
func TargetsField(target, field string) bool {
	return strings.TrimPrefix(target, "request_fields.") == field && strings.HasPrefix(target, "request_fields.")
}
