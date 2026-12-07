// Package catalog parses a model catalog (Load, LoadDir) and answers questions about it. It holds no model
// data: the catalog this repository publishes is package catalog/embedded, which programs import only where
// they want it compiled in. The package does compile in the registry (Vocabulary), the names catalog files
// and codecs share.
package catalog

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
)

//go:embed registry.json
var registryJSON []byte

// Vocabulary returns the registry compiled into this package (catalog/registry.json): the vocabulary every
// catalog file is checked against and codecs decode with.
func Vocabulary() *Registry { return vocabulary() }

var vocabulary = sync.OnceValue(func() *Registry {
	r := &Registry{}
	if err := json.Unmarshal(registryJSON, r); err != nil {
		panic("catalog: registry.json: " + err.Error())
	}
	return r
})

// Catalog is a set of providers, the models they publish and the offers they serve.
type Catalog struct {
	Providers map[string]*Provider
	models    map[string]*Model   // by id
	names     map[string]string   // id or alias -> id
	legacy    map[string]string   // legacy id -> id
	offers    map[string][]*Offer // by model id
	// overlay is what WithOverlay layered over the catalog; nil for the catalog's facts alone
	overlay *overlayIndex
}

// Registry is catalog/registry.json: every name a file may use, with what it means.
type Registry struct {
	// Sources are the pages registry entries cite, by key.
	Sources map[string]Page `json:"sources,omitempty"`
	// Attrs are the condition attributes; Source is the page that makes one needed, where it is not the
	// catalog's own definition.
	Attrs map[string]struct {
		Type        string  `json:"type"`
		Values      string  `json:"values,omitempty"`
		Description string  `json:"description"`
		Source      *Source `json:"source,omitempty"`
	} `json:"attrs"`
	AccountFeatures map[string]string `json:"account_features"`
	// EndpointPurposes are the kinds of purpose an endpoint's pages state for it (Endpoint.Purpose).
	EndpointPurposes map[string]string `json:"endpoint_purposes,omitempty"`
	// Outcomes are the values of the outcome attribute: how a request ended, where that changes its bill.
	Outcomes map[string]string `json:"outcomes"`
	// Meters are the price meters, each with the unit per counts; Source is the page that makes one needed,
	// where it is not the catalog's own definition.
	Meters map[string]struct {
		Unit        string  `json:"unit"`
		Description string  `json:"description"`
		Source      *Source `json:"source,omitempty"`
		// Billing is how a time-based meter is counted, where the registry fixes it for every publisher.
		Billing *struct {
			Period  string `json:"period"`
			Partial string `json:"partial,omitempty"`
			Basis   string `json:"basis,omitempty"`
		} `json:"billing,omitempty"`
	} `json:"meters"`
	Tools map[string]string `json:"tools"`
	// ToolTypes are the built-in tool types of each dialect (dialect -> API type -> tool).
	ToolTypes map[string]map[string]ToolType `json:"tool_types"`
	// Dialects are the API dialects by name, each with its kind and what its own definition states.
	Dialects map[string]DialectEntry `json:"dialects"`
	Controls map[string]Control      `json:"controls"`
	// OwnControls are, by dialect, the thinking control the dialect's publisher documents for it: the one
	// a request without a model's control goes through.
	OwnControls     map[string]OwnControl `json:"own_controls"`
	RequestFeatures map[string]string     `json:"request_features"`
	// MediaRoles are the parts a media input plays in a request (the neutral MediaRole words); constraint
	// targets request_content.<role> name them.
	MediaRoles map[string]string `json:"media_roles"`
	// AudioContainers and AudioCodecs define the words of neutral.AudioFormat's Container and Codec (and of
	// AudioFormatDef and AudioFormatEntry).
	AudioContainers map[string]string `json:"audio_containers"`
	AudioCodecs     map[string]string `json:"audio_codecs"`
	// AudioFormats are the format words model files name (pcm, pcm_s16le, ogg_opus, mp3, ...), each with
	// what it fixes of the audio.
	AudioFormats map[string]AudioFormatDef `json:"audio_formats"`
	// EmbeddingPurposes are the purposes an embedding is made for (neutral.EmbeddingRequest.Purpose words).
	EmbeddingPurposes map[string]string `json:"embedding_purposes"`
	// KeywordClasses are classes of JSON Schema keywords a structured-output rule may name as a whole.
	KeywordClasses map[string]struct {
		Description string   `json:"description"`
		Members     []string `json:"members"`
	} `json:"keyword_classes"`
	// Operations are named operations of a dialect where one dialect has several with different facts
	// (invoke, the synchronous call; async_invoke, the asynchronous job): the words of OfferID.Operations
	// and of the operation attribute beside API paths.
	Operations map[string]struct {
		Description string  `json:"description"`
		Source      *Source `json:"source,omitempty"`
	} `json:"operations"`
	// VoiceKinds are the kinds of custom voice a request creates where a publisher prices kinds apart: the
	// values of the voice_kind attribute.
	VoiceKinds map[string]struct {
		Description string `json:"description"`
		Source      Source `json:"source"`
	} `json:"voice_kinds,omitempty"`
}

// The kinds of dialect (DialectEntry.Kind): the kind of request a dialect carries.
const (
	KindChat           = "chat"
	KindImages         = "images"
	KindImagePrompts   = "image_prompts"
	KindVideos         = "videos"
	KindSpeech         = "speech"
	KindTranscriptions = "transcriptions"
	KindEmbeddings     = "embeddings"
	KindFiles          = "files"
	KindBatches        = "batches"
	KindModels         = "models"
	KindTokenCounts    = "token_counts"
)

// DialectEntry is a registry dialect. Kind is the kind of request it carries (KindChat, ...), one per
// dialect; SiblingsOf names the dialect whose wire it shares, read as another view of the same requests
// (google.speech of google.generate_content), empty for a dialect of its own. FieldDefaults are what its
// own definition says an omitted request field means; EmbeddingPurposeValues, on an embeddings dialect,
// the wire value of each registry purpose the dialect itself defines (Embedding.PurposeValue). NoCodec,
// where set, says the dialect is catalogued while the module has no codec for it, and why.
type DialectEntry struct {
	Description            string             `json:"description"`
	Kind                   string             `json:"kind"`
	SiblingsOf             string             `json:"siblings_of,omitempty"`
	FieldDefaults          []FieldDefault     `json:"field_defaults,omitempty"`
	EmbeddingPurposeValues []EmbeddingPurpose `json:"embedding_purpose_values,omitempty"`
	NoCodec                *NoCodec           `json:"no_codec,omitempty"`
	// Publisher is the provider whose pages define the dialect (a provider key); empty for a dialect no
	// catalogued provider defines (new-api's own video API).
	Publisher string `json:"publisher,omitempty"`
	// BasePath is the path a server's root carries before the dialect's paths (/v1), as the dialect's
	// definition (or a relay's documentation) states it, where no publisher endpoint shows it.
	BasePath *BasePath `json:"base_path,omitempty"`
}

// BasePath is a dialect's documented base path, with the page that states it.
type BasePath struct {
	Path   string  `json:"path"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// NoCodec is why a catalogued dialect has no codec: Reason NoCodecWireUndocumented (the official pages
// leave its request or answer shape unstated, so a codec would be a guess), NoCodecDocsUnreachable (the
// pages could not be read), NoCodecTransportUnsupported (the dialect runs over a transport the codecs do
// not carry: WebSocket, WebRTC) or NoCodecNotWritten (the pages document the wire, but no codec is
// written yet), with a note and the pages.
type NoCodec struct {
	Reason  string   `json:"reason"`
	Note    string   `json:"note"`
	Sources []Source `json:"sources"`
}

// The reasons a dialect has no codec.
const (
	NoCodecWireUndocumented     = "wire_undocumented"
	NoCodecDocsUnreachable      = "docs_unreachable"
	NoCodecTransportUnsupported = "transport_unsupported"
	NoCodecNotWritten           = "not_written"
)

// FieldDefault is what a request field a request leaves out means, as a dialect's definition (registry) or
// an endpoint (Endpoint.DialectBehavior) states it: Field as the dialect writes it, and Value, a string, a
// float64 or a bool as the JSON has it.
type FieldDefault struct {
	Field  string  `json:"field"`
	Value  any     `json:"value"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// Kind returns a dialect's kind; empty for a dialect the registry lacks.
func (r *Registry) Kind(dialect string) string { return r.Dialects[dialect].Kind }

// ToolType is a built-in tool type of a dialect: the neutral tool it is, and where it always runs on one
// side, Runs (server or client); empty when the request decides.
type ToolType struct {
	Tool string `json:"tool"`
	Runs string `json:"runs,omitempty"`
}

// ToolType returns what an API tool type is on a dialect.
func (r *Registry) ToolType(dialect, typ string) (ToolType, bool) {
	t, ok := r.ToolTypes[dialect][typ]
	return t, ok
}

// TypeOf returns the API tool type of a neutral tool on a dialect, where the dialect has exactly one; with
// several (versions), which one a request names is a model's fact (Tools.Builtin).
func (r *Registry) TypeOf(dialect, tool string) (string, bool) {
	found, n := "", 0
	for typ, t := range r.ToolTypes[dialect] {
		if t.Tool == tool {
			found, n = typ, n+1
		}
	}
	return found, n == 1
}

// Control is a thinking control: the request fields that carry a model's thinking settings, per dialect.
type Control struct {
	Description string         `json:"description"`
	Fields      []ControlField `json:"fields"`
}

// ControlField is one request field of a control on one dialect. Role is switch (thinking on or off, or the
// mode), depth (level or effort), budget (a token budget), retention (keeps or clears earlier reasoning),
// display (what the response shows of it) or split (reasoning in its own field or inline); Values are the
// words it takes where the control fixes them for every model. Without Flag or Selects the field takes the
// catalog word as is (mode name, level value or name, display name), or a number for a budget.
type ControlField struct {
	Dialect string   `json:"dialect"`
	Path    string   `json:"path"`
	Role    string   `json:"role"`
	Values  []string `json:"values,omitempty"`
	// Flag is set for a field that carries a yes/no setting rather than a catalog word; the role says which
	// (switch: thinking on; retention: earlier reasoning kept; display: reasoning shown; split: reasoning in
	// a field of its own).
	Flag *Flag `json:"flag,omitempty"`
	// Selects are values of the field that select a thinking mode, by mode word, fixed for every model
	// (thinkingBudget -1 selects dynamic).
	Selects map[string]json.RawMessage `json:"selects,omitempty"`
	// Source is the page that documents the field, where it is not the control's own dialect's.
	Source *Source `json:"source,omitempty"`
}

// OwnControl names a dialect's own thinking control, and the page of the dialect's publisher that
// documents its fields.
type OwnControl struct {
	Control string  `json:"control"`
	Source  *Source `json:"source"`
}

// Flag is the JSON a field takes for yes (On) and for no (Off); a nil Off means the field is left out for no.
type Flag struct {
	On  json.RawMessage `json:"on"`
	Off json.RawMessage `json:"off,omitempty"`
}

// Field returns the control's field with a role on a dialect.
func (c Control) Field(dialect, role string) (ControlField, bool) {
	for _, f := range c.Fields {
		if f.Dialect == dialect && f.Role == role {
			return f, true
		}
	}
	return ControlField{}, false
}

// Provider is a catalog/embedded/<key>/provider.json: a publisher of models (Families), a platform that serves
// models (Sites and offers), or both.
type Provider struct {
	// Sources are the pages the provider's files cite, by key (<key>/sources.json).
	Sources     map[string]Page `json:"-"`
	Key         string          `json:"key"`
	DisplayName string          `json:"display_name"`
	URL         string          `json:"url"`
	Families    []Family        `json:"families,omitempty"`
	// Sites are where the provider serves its API; none when it serves no API of its own.
	Sites []Site `json:"sites,omitempty"`
	// LifecyclePolicy says what the provider's lifecycle stages mean there.
	LifecyclePolicy *struct {
		Note   string `json:"note"`
		Source Source `json:"source"`
	} `json:"lifecycle_policy,omitempty"`
	// TimeWindows are named times of the week conditions refer to; Calendars the days they may exclude.
	TimeWindows     map[string]TimeWindows `json:"time_windows,omitempty"`
	Calendars       []Calendar             `json:"calendars,omitempty"`
	APIVersions     []APIVersion           `json:"api_versions,omitempty"`
	BillingTiers    []BillingTier          `json:"billing_tiers,omitempty"`
	ContainerMemory *Choices               `json:"container_memory,omitempty"`
	// Parameters are request fields every model on the provider takes beyond the dialect's vocabulary.
	Parameters []Parameter `json:"parameters,omitempty"`
	Fees       []Fee       `json:"fees,omitempty"`
	// Packs are prepaid packs and savings plans (a site's DeductionOrder says what use is paid from first).
	Packs  []Pack      `json:"packs,omitempty"`
	Prices []PriceBook `json:"prices,omitempty"`
	// Services are billed APIs that take no model id (document file parsing, token counting).
	Services []*Service `json:"services,omitempty"`
	// Operators are parties that run deployments on the platform and have no provider file.
	Operators []struct {
		Key    string  `json:"key"`
		Name   string  `json:"name"`
		URL    string  `json:"url,omitempty"`
		Note   string  `json:"note,omitempty"`
		Source *Source `json:"source,omitempty"`
	} `json:"operators,omitempty"`
	Note      string     `json:"note,omitempty"`
	Conflicts []Conflict `json:"conflicts,omitempty"`
	offers    []*Offer
	offerIDs  map[string]*Offer
}

// Calendar is a set of days time windows may exclude (public holidays). Dates nil: the source names the
// calendar without listing its days.
type Calendar struct {
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	Dates     []string `json:"dates,omitempty"`
	Reference string   `json:"reference,omitempty"`
	Note      string   `json:"note,omitempty"`
	Source    *Source  `json:"source,omitempty"`
}

// Pack is a prepaid purchase bought on Site (empty: every site): Kind pack (a resource pack, Quantity of its
// Meters) or savings_plan (Price in Currency pays for use billed at list prices).
type Pack struct {
	Key         string   `json:"key"`
	Kind        string   `json:"kind"`
	Site        string   `json:"site,omitempty"`
	Meters      []string `json:"meters,omitempty"`
	Quantity    Amount   `json:"quantity,omitempty"`
	Price       string   `json:"price"`
	Currency    string   `json:"currency"`
	Validity    string   `json:"validity,omitempty"`
	MinPurchase int      `json:"min_purchase,omitempty"`
	// MaxPurchase is the most packs one purchase may buy: with MinPurchase, a whole-order quantity tier.
	MaxPurchase int `json:"max_purchase,omitempty"`
	// ListPrice is the list price the publisher prints beside the charged Price; never charged.
	ListPrice string   `json:"list_price,omitempty"`
	Models    []string `json:"models,omitempty"`
	// Draw is how use draws on the pack: Ratio as published, use to pack units drawn ("1:1.6667"), where When
	// holds (DrawRatio picks one).
	Draw []struct {
		When  []Condition `json:"when,omitempty"`
		Ratio string      `json:"ratio"`
		Note  string      `json:"note,omitempty"`
	} `json:"draw,omitempty"`
	// Refund says whether and when a purchase can be refunded (Available false: never).
	Refund *struct {
		Available  bool   `json:"available"`
		Within     string `json:"within,omitempty"`
		UnusedOnly *bool  `json:"unused_only,omitempty"`
		Note       string `json:"note,omitempty"`
	} `json:"refund,omitempty"`
	// UseCap is the most of Quantity one Period may draw.
	UseCap *struct {
		Quantity Amount `json:"quantity"`
		Period   string `json:"period"`
		Note     string `json:"note,omitempty"`
	} `json:"use_cap,omitempty"`
	// Stackable false: an account holds at most one such pack at a time.
	Stackable *bool `json:"stackable,omitempty"`
	// KeyKind is the site key kind whose keys draw on the pack.
	KeyKind string  `json:"key_kind,omitempty"`
	Note    string  `json:"note,omitempty"`
	Source  *Source `json:"source,omitempty"`
}

// DrawRatio returns the ratio (use to pack units drawn, as published) for a request: of the draw entries
// whose conditions hold, the one with the most conditions.
func (p Pack) DrawRatio(a Attrs) (string, bool) {
	best, n := "", -1
	for _, d := range p.Draw {
		if AllHold(d.When, a) && len(d.When) > n {
			best, n = d.Ratio, len(d.When)
		}
	}
	return best, n >= 0
}

// Service is a billed API of a provider that takes no model id: kind file_parsing, token_count,
// speech_synthesis, transcription, embedding, voice_creation or other. A speech, transcription or embedding
// service carries the capability blocks a model would; Target views it as a model.
type Service struct {
	Key         string `json:"key"`
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name,omitempty"`
	// Dialect is the dialect requests to the service are in; empty for a voice_creation service no codec
	// serves.
	Dialect   string   `json:"dialect,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	// Sites are the provider's sites that serve it (nil: every site serving its dialect).
	Sites     []SiteListing   `json:"sites"`
	Lifecycle string          `json:"lifecycle,omitempty"`
	Dates     *LifecycleDates `json:"dates,omitempty"`
	// MaxRequestSize is the largest request body the service's API takes (a size as written: 64 KiB).
	MaxRequestSize   string            `json:"max_request_size,omitempty"`
	Limits           string            `json:"limits,omitempty"`
	Prices           []PriceBook       `json:"prices,omitempty"`
	Access           string            `json:"access,omitempty"`
	AccessConditions []AccessCondition `json:"access_conditions,omitempty"`
	// Models are the models the service accepts, where the source lists them.
	Models []string `json:"models,omitempty"`
	// Parameters are the request fields its prices or constraints name.
	Parameters []Parameter `json:"parameters,omitempty"`
	// Modalities, Audio, Speech, Transcription, Embedding and Constraints are what the service takes and
	// gives, as a model's blocks say it (a voice_creation service's Audio.CustomVoices are its limits).
	Modalities    *Modalities    `json:"modalities,omitempty"`
	Audio         *Audio         `json:"audio,omitempty"`
	Speech        *Speech        `json:"speech,omitempty"`
	Transcription *Transcription `json:"transcription,omitempty"`
	Embedding     *Embedding     `json:"embedding,omitempty"`
	Constraints   []Constraint   `json:"constraints,omitempty"`
	Note          string         `json:"note,omitempty"`
	Source        *Source        `json:"source,omitempty"`
	Sources       []Source       `json:"sources,omitempty"`
	Conflicts     []Conflict     `json:"conflicts,omitempty"`
	// Provider is the provider whose service it is.
	Provider *Provider `json:"-"`
	raw      json.RawMessage
}

func (s *Service) UnmarshalJSON(b []byte) error {
	type plain Service
	if err := json.Unmarshal(b, (*plain)(s)); err != nil {
		return err
	}
	s.raw = append(json.RawMessage(nil), b...)
	return nil
}

// serviceFields are the service facts a model file states the same way, which Target carries over.
var serviceFields = []string{"display_name", "sites", "lifecycle", "dates", "prices", "access", "access_conditions",
	"parameters", "modalities", "audio", "speech", "transcription", "embedding", "constraints", "conflicts", "note",
	"source", "sources"}

// serviceTasks are the model tasks a service kind performs.
var serviceTasks = map[string]string{"speech_synthesis": "text_to_speech", "transcription": "speech_to_text",
	"embedding": "embedding"}

// Target returns the service as a model, so that what takes a model (Model.For, Model.At, Model.Price,
// dialect.WithModel, the checks) takes the service: its ID is the service key, its Dialects the service's
// dialect (none for a service without one, which For then refuses), its Tasks the task of a speech,
// transcription or embedding service, and its facts the service's own (sites, prices, parameters,
// capability blocks, constraints, lifecycle and access). Endpoints and Models, which a model file has no
// place for, stay on the service. Each call makes a new view.
func (s *Service) Target() (*Model, error) {
	raw := s.raw
	if raw == nil {
		b, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	m := map[string]any{"id": s.Key, "display_name": s.Key}
	for _, k := range serviceFields {
		if v, ok := doc[k]; ok {
			m[k] = v
		}
	}
	if s.Dialect != "" {
		m["dialects"] = []string{s.Dialect}
	}
	if t, ok := serviceTasks[s.Kind]; ok {
		m["tasks"] = []string{t}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	v, err := parseModel(b)
	if err != nil {
		return nil, fmt.Errorf("service %s: %w", s.Key, err)
	}
	v.Publisher, v.Provider = s.Provider, s.Provider
	return v, nil
}

// Price is the reference price evaluation (Model.Price) for a service's meter: its own books, then the
// provider file's books for the currencies those do not price.
func (s *Service) Price(meter string, a Attrs) ([]Quote, error) {
	return price(s.Prices, s.Provider, meter, withDefaults(append(append([]Parameter(nil), s.Parameters...), s.Provider.Parameters...), a))
}

// Service returns a provider service by key.
func (p *Provider) Service(key string) (*Service, bool) {
	for _, s := range p.Services {
		if s.Key == key {
			return s, true
		}
	}
	return nil, false
}

// Site is one place a provider serves its API: hosts, accounts and price books of their own.
type Site struct {
	Key         string   `json:"key"`
	DisplayName string   `json:"display_name,omitempty"`
	Docs        string   `json:"docs,omitempty"`
	Regions     []string `json:"regions,omitempty"`
	// Scopes are deployment scopes inside regions (where inference may run, chosen per workspace).
	Scopes []Scope `json:"scopes,omitempty"`
	// KeyKinds are kinds of API key that change what a request gets.
	KeyKinds []KeyKind `json:"key_kinds,omitempty"`
	// DeploymentIDs are the patterns of the account's own deployment ids the model field also takes, with the
	// mode requests naming them run in where they are for one mode only (batch).
	DeploymentIDs []struct {
		Pattern string  `json:"pattern"`
		Mode    string  `json:"mode,omitempty"`
		Note    string  `json:"note,omitempty"`
		Source  *Source `json:"source,omitempty"`
	} `json:"deployment_ids,omitempty"`
	Plans []Plan `json:"plans,omitempty"`
	// DeductionOrder is what use on the site is paid from first, in order (packs, savings_plans, balance).
	DeductionOrder   []string          `json:"deduction_order,omitempty"`
	AccessConditions []AccessCondition `json:"access_conditions,omitempty"`
	Endpoints        []Endpoint        `json:"endpoints"`
	// Auth lists the ways requests authenticate (any one will do); an endpoint's own Auth replaces it there
	// (AuthFor).
	Auth []Auth `json:"auth"`
	// RequestSignature is how responses prove which model served a request.
	RequestSignature *struct {
		RequestHeader   string   `json:"request_header"`
		ResponseHeaders []string `json:"response_headers"`
		VerifyPath      string   `json:"verify_path"`
		Note            string   `json:"note,omitempty"`
		Source          *Source  `json:"source,omitempty"`
	} `json:"request_signature,omitempty"`
	// RegionFeatures say which regions have which platform features (batch_inference, playground, ...).
	RegionFeatures []struct {
		Feature   string   `json:"feature"`
		Regions   []string `json:"regions"`
		Available bool     `json:"available"`
		Note      string   `json:"note,omitempty"`
		Source    *Source  `json:"source,omitempty"`
	} `json:"region_features,omitempty"`
	Note      string     `json:"note,omitempty"`
	Source    *Source    `json:"source,omitempty"`
	Sources   []Source   `json:"sources,omitempty"`
	Conflicts []Conflict `json:"conflicts,omitempty"`
}

// Scope is a deployment scope inside some of a site's regions, and how a workspace selects it.
type Scope struct {
	Key     string       `json:"key"`
	Regions []string     `json:"regions"`
	Select  []ModeSelect `json:"select,omitempty"`
	// DefaultFor makes the scope the default for models released in a span (nil: not a default).
	DefaultFor *struct {
		ReleasedFrom   string `json:"released_from,omitempty"`
		ReleasedBefore string `json:"released_before,omitempty"`
	} `json:"default_for,omitempty"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// KeyKind is a kind of API key that changes what a request gets.
type KeyKind struct {
	Key string `json:"key"`
	// AllowedUse limits what the keys may be used for (interactive_tools).
	AllowedUse string `json:"allowed_use,omitempty"`
	// Billing says, by endpoint, whether requests are billed from a plan's quota or from the balance.
	Billing []struct {
		Endpoints []string    `json:"endpoints,omitempty"`
		Bills     string      `json:"bills"` // plan, balance
		When      []Condition `json:"when,omitempty"`
		Note      string      `json:"note,omitempty"`
	} `json:"billing,omitempty"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// Plan is a subscription plan of a site.
type Plan struct {
	Key string `json:"key"`
	// Prices are what the plan costs, one per billing period and currency the source prints.
	Prices    []PlanPrice `json:"prices,omitempty"`
	Models    []string    `json:"models,omitempty"`
	Endpoints []string    `json:"endpoints,omitempty"`
	// Quotas are the credits the plan grants per period; CreditRule how use draws them; Overage how use
	// beyond them is billed.
	Quotas []struct {
		Period  string `json:"period"`
		Credits int    `json:"credits"`
		Note    string `json:"note,omitempty"`
	} `json:"quotas,omitempty"`
	CreditRule *struct {
		Divisor     int `json:"divisor"`
		Multipliers []struct {
			Meter  string   `json:"meter"`
			Factor string   `json:"factor"`
			Models []string `json:"models,omitempty"`
			Note   string   `json:"note,omitempty"`
		} `json:"multipliers,omitempty"`
		Rates []struct {
			When   []Condition `json:"when"`
			Factor string      `json:"factor"`
			Note   string      `json:"note,omitempty"`
		} `json:"rates,omitempty"`
		Note string `json:"note,omitempty"`
	} `json:"credit_rule,omitempty"`
	Overage *struct {
		Factor         string `json:"factor"`
		Promotional    bool   `json:"promotional,omitempty"`
		EffectiveUntil string `json:"effective_until,omitempty"`
		Note           string `json:"note,omitempty"`
	} `json:"overage,omitempty"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// PlanPrice is what a plan costs for one billing period in one currency.
type PlanPrice struct {
	Price    string `json:"price"`
	Currency string `json:"currency"`
	// Period is the span the printed price is for (P1M: per month); BilledEvery how long one payment lasts
	// where that differs (a yearly plan priced per month: P1Y).
	Period      string `json:"period"`
	BilledEvery string `json:"billed_every,omitempty"`
	// PerSeat: the price is per seat (a team plan).
	PerSeat bool `json:"per_seat,omitempty"`
	// ListPrice is the list price printed beside Price; never charged.
	ListPrice   string `json:"list_price,omitempty"`
	Promotional bool   `json:"promotional,omitempty"`
	// FirstPeriodOnly: the price is for a new subscription's first period only.
	FirstPeriodOnly bool   `json:"first_period_only,omitempty"`
	EffectiveFrom   string `json:"effective_from,omitempty"`
	EffectiveUntil  string `json:"effective_until,omitempty"`
	Note            string `json:"note,omitempty"`
	// Source is the page that prints the price, where not the plan's.
	Source *Source `json:"source,omitempty"`
}

// Endpoint is a base URL and the dialects served under it.
type Endpoint struct {
	// Key names the endpoint, unique within its site (every endpoint has one): what ids, plans, model lists
	// and callers name it by. Two endpoints may share a base URL.
	Key      string   `json:"key"`
	BaseURL  string   `json:"base_url"`
	Dialects []string `json:"dialects"`
	Regions  []string `json:"regions,omitempty"`
	// Auth, where set, replaces the site's auth for this endpoint (a control plane signed with an access key).
	Auth      []Auth `json:"auth,omitempty"`
	Lifecycle string `json:"lifecycle,omitempty"`
	// IDMapping maps model field values (globs) to catalog models, first match first.
	IDMapping []IDMapping `json:"id_mapping,omitempty"`
	// Alternates are other base URLs serving the same dialects.
	Alternates []struct {
		BaseURL  string `json:"base_url"`
		Location string `json:"location,omitempty"`
		Note     string `json:"note,omitempty"`
	} `json:"alternates,omitempty"`
	// Bills is "plan" where every request on the endpoint draws on the quota of the site's plans that list
	// it, whatever the key (Ark's coding bases); empty: the key kind decides, else the price books.
	Bills       string `json:"bills,omitempty"`
	Timeout     string `json:"timeout,omitempty"`
	FrozenSince string `json:"frozen_since,omitempty"`
	// SLA is the availability committed ("99.9%"), or false: none; nil: unknown.
	SLA        any      `json:"sla,omitempty"`
	Transports []string `json:"transports,omitempty"`
	KeyScope   string   `json:"key_scope,omitempty"` // workspace, account
	// Production false: not for production use (a trial endpoint).
	Production *bool `json:"production,omitempty"`
	// DialectBehavior is where the endpoint serves a dialect differently from its definition.
	DialectBehavior []DialectBehavior `json:"dialect_behavior,omitempty"`
	// Variables are placeholders of BaseURL besides {region} that the caller's account fills in.
	Variables []struct {
		Name   string  `json:"name"`
		Note   string  `json:"note,omitempty"`
		Source *Source `json:"source,omitempty"`
	} `json:"variables,omitempty"`
	// Purpose, where set, is what the endpoint's pages say it is for (a plan's base, beta features, a
	// trial, a regional latency path, batch inference, capabilities only it has), beside the provider's
	// general endpoints.
	Purpose *EndpointPurpose `json:"purpose,omitempty"`
	// ModelList is how the models of the endpoint are listed where it serves no dialect of kind models
	// itself; nil: as far as the catalog knows, only by a models dialect the endpoint serves, else unknown.
	ModelList *ModelList `json:"model_list,omitempty"`
	// RequiredHeaders are headers the provider requires on requests of some dialects at the endpoint,
	// beyond what the dialect's own definition writes (DeepSeek's anthropic-beta on its Anthropic Files
	// API).
	RequiredHeaders []RequiredHeader `json:"required_headers,omitempty"`
	Note            string           `json:"note,omitempty"`
	Sources         []Source         `json:"sources,omitempty"`
}

// DialectBehavior is where an endpoint serves a dialect differently from the dialect's own definition.
type DialectBehavior struct {
	Dialect           string `json:"dialect"`
	StoreDefault      *bool  `json:"store_default,omitempty"`
	StreamDoneMarker  *bool  `json:"stream_done_marker,omitempty"`
	Cancel            *bool  `json:"cancel,omitempty"`
	ResponseRetention string `json:"response_retention,omitempty"`
	// UndocumentedOperations are operations of the dialect the provider does not document for the
	// endpoint (whether it serves them is unknown).
	UndocumentedOperations []string `json:"undocumented_operations,omitempty"`
	// FieldDefaults are the defaults the endpoint applies to omitted request fields, where they differ
	// from or add to the dialect's own (Registry.Dialects FieldDefaults).
	FieldDefaults []FieldDefault `json:"field_defaults,omitempty"`
	// VerifiesCredentials is, for a dialect of kind models, whether the provider's pages say listing
	// requires a valid credential (true; a successful list proves the credential works) or is public
	// (false); nil: unknown. Site.Listing and Listing.VerifiesCredentials resolve it for any endpoint.
	VerifiesCredentials *bool   `json:"verifies_credentials,omitempty"`
	Note                string  `json:"note,omitempty"`
	Source              *Source `json:"source,omitempty"`
}

// EndpointPurpose is what an endpoint is for, as its page says: Kind, a registry endpoint_purposes word
// (beta, plan, trial, regional, batch, edition, specialised), and the page's own words in Note.
type EndpointPurpose struct {
	Kind   string  `json:"kind"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source"`
}

// ModelList is how an endpoint's models are listed, as the provider's pages state it: by Dialect (a
// registry dialect of kind models) at another endpoint of the site (Endpoint, its key; empty: the site's
// endpoint serving Dialect for the region), at URL (an API on another host or control plane no dialect
// of the module speaks, with its own Auth; {region} and the endpoint's variables filled in as in a base
// URL), or not at all (Available false).
type ModelList struct {
	Dialect   string `json:"dialect,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	URL       string `json:"url,omitempty"`
	Auth      []Auth `json:"auth,omitempty"`
	Available *bool  `json:"available,omitempty"`
	// VerifiesCredentials is, with URL, whether the pages say the list requires a valid credential (true)
	// or is public (false); nil: unknown.
	VerifiesCredentials *bool   `json:"verifies_credentials,omitempty"`
	Note                string  `json:"note,omitempty"`
	Source              *Source `json:"source,omitempty"`
}

// RequiredHeader is a header (Name: Value) the provider requires on the requests of Dialects at an
// endpoint.
type RequiredHeader struct {
	Name     string   `json:"name"`
	Value    string   `json:"value"`
	Dialects []string `json:"dialects"`
	Note     string   `json:"note,omitempty"`
	Source   *Source  `json:"source,omitempty"`
}

// PlaceholderError is a base URL (or a listing URL) whose placeholders have no value: Missing names
// them, "region" for {region}, in the order the URL has them.
type PlaceholderError struct {
	URL     string
	Missing []string
}

func (e *PlaceholderError) Error() string {
	return e.URL + " needs " + strings.Join(e.Missing, ", ")
}

// AuthFor returns how requests of a dialect to an endpoint of the site authenticate: the endpoint's own
// auth, else the site's, without the ways the pages limit to other dialects (Auth.Dialects). A new slice
// where any is left out.
func (s *Site) AuthFor(e Endpoint, dialect string) []Auth {
	all := s.Auth
	if len(e.Auth) > 0 {
		all = e.Auth
	}
	for i, a := range all {
		if len(a.Dialects) > 0 && !contains(a.Dialects, dialect) {
			var out []Auth
			out = append(out, all[:i]...)
			for _, b := range all[i+1:] {
				if len(b.Dialects) == 0 || contains(b.Dialects, dialect) {
					out = append(out, b)
				}
			}
			return out
		}
	}
	return all
}

// IDMapping maps model field values matching Pattern (a glob) to a catalog model, billed as BilledAs (empty:
// Model).
type IDMapping struct {
	Pattern  string `json:"pattern"`
	Model    string `json:"model"`
	BilledAs string `json:"billed_as,omitempty"`
	// When limits the mapping to requests where these hold (a key kind).
	When []Condition `json:"when,omitempty"`
	Note string      `json:"note,omitempty"`
	// Origin is OriginOverlay for a mapping an overlay added (Catalog.WithOverlay).
	Origin Origin `json:"-"`
}

// MapID returns the mapping a model field value takes on the endpoint, the first that matches.
func (e Endpoint) MapID(model string) (IDMapping, bool) {
	for _, m := range e.IDMapping {
		if ok, _ := path.Match(m.Pattern, model); ok {
			return m, true
		}
	}
	return IDMapping{}, false
}

// URL is the endpoint's base URL with {region} and the endpoint's variables filled in; it fails with a
// *PlaceholderError naming every placeholder that has no value.
func (e Endpoint) URL(region string, vars map[string]string) (string, error) {
	return e.Fill(e.BaseURL, region, vars)
}

// Fill fills {region} and the endpoint's variables into a URL of the endpoint (its base URL, its model
// list's URL); it fails with a *PlaceholderError naming every placeholder that has no value.
func (e Endpoint) Fill(u, region string, vars map[string]string) (string, error) {
	orig := u
	var missing []string
	if strings.Contains(u, "{region}") {
		if region == "" {
			missing = append(missing, "region")
		}
		u = strings.ReplaceAll(u, "{region}", region)
	}
	for _, v := range e.Variables {
		ph := "{" + v.Name + "}"
		if !strings.Contains(u, ph) {
			continue
		}
		x := vars[v.Name]
		if x == "" {
			missing = append(missing, v.Name)
		}
		u = strings.ReplaceAll(u, ph, x)
	}
	if len(missing) > 0 {
		return "", &PlaceholderError{URL: orig, Missing: missing}
	}
	return u, nil
}

// Auth is one way a request authenticates: bearer, header (Name), query (Name), aws_sigv4 (Service),
// volc_signature (Service, Region: Volcano Engine and BytePlus OpenAPI signing), jwt_hs256 (a JWT signed
// per request with an access key and secret key, sent as a bearer token: Kling), header_pair, or none
// (AuthNone: no credentials, as Source says); with DeploymentIDsOnly, only for deployment ids.
type Auth struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	// Scheme is, for header, the word before the key in the header value (fal's Authorization: Key <key>).
	Scheme string `json:"scheme,omitempty"`
	// Separator is, for header with Scheme, the text between the scheme and the key (";" in Bearer;<token>);
	// empty: a single space.
	Separator string `json:"separator,omitempty"`
	Service   string `json:"service,omitempty"`
	// Region is, for volc_signature, the region the signature's credential scope names.
	Region string `json:"region,omitempty"`
	// SecondName is, for header_pair, the header of the second credential (Name holds the first: an app
	// id, then an access key; auth.HeaderPair signs so).
	SecondName string `json:"second_name,omitempty"`
	// Dialects, where set, are the only dialects whose requests the pages document this way for
	// (Gemini's ?key= on generateContent and the models methods); empty: every dialect of the endpoint.
	Dialects []string `json:"dialects,omitempty"`
	// DeploymentIDsOnly: with this auth the model field takes only the account's deployment ids.
	DeploymentIDsOnly bool   `json:"deployment_ids_only,omitempty"`
	Lifecycle         string `json:"lifecycle,omitempty"`
	Note              string `json:"note,omitempty"`
	// Source is the page that states this way; for AuthNone, the page that says no credentials are needed.
	Source *Source `json:"source,omitempty"`
}

// AuthNone is the auth kind of requests that take no credentials, where a page says so (Auth.Source). It is
// its list's only entry; an empty list is never it: how such requests authenticate is unknown.
const AuthNone = "none"

// Fee is a percentage a provider charges on top of list prices (on credit purchases, on BYOK usage).
type Fee struct {
	Name     string `json:"name"`
	On       string `json:"on"`
	Percent  string `json:"percent"`
	Minimum  string `json:"minimum,omitempty"`
	Currency string `json:"currency,omitempty"`
	// PaymentMethods: only purchases paid these ways; ExceptPaymentMethods: every purchase but those (the
	// fee naming them applies there instead). Both empty: every way.
	PaymentMethods       []string `json:"payment_methods,omitempty"`
	ExceptPaymentMethods []string `json:"except_payment_methods,omitempty"`
	FreeAllowance        *struct {
		Amount string `json:"amount"`
		Period string `json:"period"`
	} `json:"free_allowance,omitempty"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// APIVersion is a version a request can name (Anthropic's anthropic-version).
type APIVersion struct {
	Name       string  `json:"name"`
	Default    bool    `json:"default,omitempty"`
	ReleasedAt string  `json:"released_at,omitempty"`
	Lifecycle  string  `json:"lifecycle,omitempty"`
	Note       string  `json:"note,omitempty"`
	Source     *Source `json:"source,omitempty"`
}

type Family struct {
	Key         string `json:"key"`
	DisplayName string `json:"display_name"`
}

// BillingTier is an account billing tier conditions name.
type BillingTier struct {
	Name   string  `json:"name"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// Site returns a site by key; with an empty key, the provider's only site.
func (p *Provider) Site(key string) (*Site, bool) {
	if key == "" && len(p.Sites) == 1 {
		return &p.Sites[0], true
	}
	for i := range p.Sites {
		if p.Sites[i].Key == key {
			return &p.Sites[i], true
		}
	}
	return nil, false
}

// Endpoint returns the endpoint serving a dialect for a region (empty: a request that names none): one
// that lists the region, else one that lists no regions.
func (s *Site) Endpoint(dialect, region string) (Endpoint, bool) {
	var fallback *Endpoint
	for i := range s.Endpoints {
		e := &s.Endpoints[i]
		if !contains(e.Dialects, dialect) {
			continue
		}
		if region != "" && contains(e.Regions, region) {
			return *e, true
		}
		if len(e.Regions) == 0 && fallback == nil {
			fallback = e
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return Endpoint{}, false
}

// Listing is where an endpoint's models are listed for requests of one of its dialects (Site.Listing):
// by a models dialect (Dialect) at the endpoint serving it (At), or as the endpoint's model_list says
// (List: at a URL, or none). The zero Listing is unknown.
type Listing struct {
	// Dialect is the models dialect the models are listed by; empty for a list at a URL or none.
	Dialect string
	// At is the endpoint serving Dialect; nil where the model list names an endpoint the site lacks, or
	// no endpoint of the site serves Dialect for the region.
	At *Endpoint
	// List is the endpoint's model_list, where the listing is its: by another endpoint's dialect, at a
	// URL, or none (Available false).
	List *ModelList
}

// Listing returns where the models of an endpoint are listed for requests of dialect: by dialect itself
// where it is of kind models, else by a dialect of kind models the endpoint serves, else as the
// endpoint's model_list says (a models dialect at another endpoint of the site, ModelList.Endpoint or,
// absent, the endpoint Endpoint picks for region; a URL; none).
func (s *Site) Listing(e Endpoint, dialect, region string) Listing {
	reg := Vocabulary()
	if reg.Kind(dialect) == KindModels && contains(e.Dialects, dialect) {
		return Listing{Dialect: dialect, At: &e}
	}
	for _, d := range e.Dialects {
		if reg.Kind(d) == KindModels {
			return Listing{Dialect: d, At: &e}
		}
	}
	ml := e.ModelList
	switch {
	case ml == nil:
		return Listing{}
	case ml.Dialect != "":
		l := Listing{Dialect: ml.Dialect, List: ml}
		if ml.Endpoint != "" {
			for i := range s.Endpoints {
				if s.Endpoints[i].Key == ml.Endpoint {
					l.At = &s.Endpoints[i]
				}
			}
		} else if at, ok := s.Endpoint(ml.Dialect, region); ok {
			l.At = &at
		}
		return l
	}
	return Listing{List: ml}
}

// VerifiesCredentials says whether the listing proves a credential works, as the provider's pages state
// it: verifies is true where they say the list requires a valid credential, false where they say it is
// public; stated is false where they say neither, or there is no list.
func (l Listing) VerifiesCredentials() (verifies, stated bool) {
	switch {
	case l.Dialect != "" && l.At != nil:
		for _, b := range l.At.DialectBehavior {
			if b.Dialect == l.Dialect && b.VerifiesCredentials != nil {
				return *b.VerifiesCredentials, true
			}
		}
	case l.Dialect == "" && l.List != nil && l.List.URL != "" && l.List.VerifiesCredentials != nil:
		return *l.List.VerifiesCredentials, true
	}
	return false, false
}

// Offer returns the offer a platform model id names.
func (p *Provider) Offer(id string) (*Offer, bool) {
	o, ok := p.offerIDs[id]
	return o, ok
}

// Offers lists the provider's offers, by publisher directory then file.
func (p *Provider) Offers() []*Offer { return p.offers }

// LoadDir reads a catalog from a directory laid out as Load reads it (a checkout's catalog/embedded), with
// Load's options.
func LoadDir(dir string, opts ...LoadOption) (*Catalog, error) {
	return Load(os.DirFS(dir), opts...)
}

// Load reads a catalog laid out as <provider>/provider.json, <provider>/sources.json, <provider>/models/*.json
// and <provider>/offers/<publisher or _>/*.json (one file per deployment; _ holds offers naming no catalog
// model). Its names are those of Vocabulary.
//
// Load, like LoadBundle, refuses a catalog where a view Price serves (a model, an offer or a service, at no
// site or a site, as each dialect serves it) has more than one cache lifetime and its writes resolve, as
// Price resolves meters, to a plain cache_write, or where a request Price bills one lifetime's write for
// it bills no rule of another's (cachewrite.go): the registry's cache_write covers writes of every
// lifetime. A source that prices every lifetime alike is written as one rule whose meters are all of them;
// one silent on a lifetime, as a rule stating it unpriced. A tree made of another one and changes to it is
// checked as any tree is.
//
// WithValidation checks the tree first as the repository checks its own (schemas, rules, layout), for a
// catalog this module did not ship.
func Load(fsys fs.FS, opts ...LoadOption) (*Catalog, error) {
	t, err := readDocs(fsys)
	if err != nil {
		return nil, err
	}
	return t.load(fsys, opts)
}

// build parses a tree's documents into a catalog: every provider and its sources, then every model, then the
// offers of each provider in key order (an offer names a model of any provider).
func (t docTree) build() (*Catalog, error) {
	c := &Catalog{Providers: map[string]*Provider{}, models: map[string]*Model{}, names: map[string]string{},
		legacy: map[string]string{}, offers: map[string][]*Offer{}}
	for _, tp := range t {
		p := &Provider{offerIDs: map[string]*Offer{}}
		if err := json.Unmarshal(tp.provider.data, p); err != nil {
			return nil, fmt.Errorf("%s: %w", tp.provider.name, err)
		}
		if p.Key != tp.key {
			return nil, fmt.Errorf("%s: key %s is not the provider's directory, %s", tp.provider.name, p.Key, tp.key)
		}
		for i, s := range p.Services {
			if s == nil {
				return nil, fmt.Errorf("%s: services[%d] is null", tp.provider.name, i)
			}
			s.Provider = p
		}
		if tp.sources.data != nil {
			if err := json.Unmarshal(tp.sources.data, &p.Sources); err != nil {
				return nil, fmt.Errorf("%s: %w", tp.sources.name, err)
			}
		}
		c.Providers[p.Key] = p
		for _, mf := range tp.models {
			m, err := parseModel(mf.data)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", mf.name, err)
			}
			m.Publisher, m.Provider = p, p
			c.models[m.ID] = m
			names := append([]string{m.ID}, m.AliasIDs()...)
			for _, l := range m.Sites {
				for _, id := range l.IDs {
					if !contains(names, id.ID) {
						names = append(names, id.ID)
					}
				}
			}
			for _, n := range names {
				if other, ok := c.names[n]; ok {
					return nil, fmt.Errorf("%s: %s also names %s", mf.name, n, other)
				}
				c.names[n] = m.ID
			}
			for _, l := range m.LegacyIDs {
				c.legacy[l.ID] = m.ID
			}
		}
	}
	for _, tp := range t {
		p := c.Providers[tp.key]
		for _, of := range tp.offers {
			o, err := c.ParseOffer(p, of.data)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", of.name, err)
			}
			if o.ModelRef != nil && o.Of == nil {
				return nil, fmt.Errorf("%s: no model %s/%s in the catalog", of.name, o.ModelRef.Publisher, o.ModelRef.ID)
			}
			if err := p.add(o); err != nil {
				return nil, fmt.Errorf("%s: %w", of.name, err)
			}
			if o.Of != nil {
				c.offers[o.Of.ID] = append(c.offers[o.Of.ID], o)
			}
		}
	}
	if errs := c.cacheWriteViews(); len(errs) > 0 {
		return nil, fmt.Errorf("a model with several cache lifetimes prices each lifetime's writes "+
			"(cache_write_<L>; one rule naming them all where the source prices every lifetime alike), never cache_write alone: %w",
			errors.Join(errs...))
	}
	return c, nil
}

func (p *Provider) add(o *Offer) error {
	for _, x := range o.IDs {
		if other, ok := p.offerIDs[x.ID]; ok && other != o {
			return fmt.Errorf("%s also names the offer of %s", x.ID, other.IDs[0].ID)
		}
		p.offerIDs[x.ID] = o
	}
	p.offers = append(p.offers, o)
	return nil
}

// Provider returns a provider by key.
func (c *Catalog) Provider(key string) (*Provider, bool) {
	p, ok := c.Providers[key]
	return p, ok
}

// Model returns the model a name (id, alias or site id; with an overlay, an overlay alias or id mapping)
// refers to; Resolve also says where the name comes from.
func (c *Catalog) Model(name string) (*Model, bool) {
	r, ok := c.Resolve(name)
	return r.Model, ok
}

// Legacy returns the model that answers a retired model's id, and how (the fixed thinking level). A
// LegacyID with When answers only requests where its conditions hold (AllHold); elsewhere the id is its
// own model's, if the catalog has one (Model).
func (c *Catalog) Legacy(name string) (*Model, LegacyID, bool) {
	id, ok := c.legacy[name]
	if !ok {
		return nil, LegacyID{}, false
	}
	m := c.models[id]
	for _, l := range m.LegacyIDs {
		if l.ID == name {
			return m, l, true
		}
	}
	return nil, LegacyID{}, false
}

// Models lists every model, by publisher then id.
func (c *Catalog) Models() []*Model {
	out := make([]*Model, 0, len(c.models))
	for _, m := range c.models {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Publisher.Key != out[j].Publisher.Key {
			return out[i].Publisher.Key < out[j].Publisher.Key
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Offers lists the platforms' offers of a model, by platform.
func (c *Catalog) Offers(m *Model) []*Offer {
	if m.Offer != nil {
		m = m.Offer.Of
	}
	return c.offers[m.ID]
}

// For returns the model as one dialect serves it: the file's (or the offer view's) facts with that
// dialect's apis block merged in field by field (objects merge, arrays and scalars replace, constraints
// add), and the facts that dialect's documentation leaves unknown removed.
func (m *Model) For(dialect string) (*Model, error) {
	if !m.Serves(dialect) {
		return nil, fmt.Errorf("%s is not served on %s", m.ID, dialect)
	}
	var doc map[string]any
	if err := json.Unmarshal(m.raw, &doc); err != nil {
		return nil, err
	}
	apis, _ := doc["apis"].([]any)
	delete(doc, "apis")
	for _, a := range apis {
		if a := a.(map[string]any); a["dialect"] == dialect {
			mergeAPI(doc, a)
		}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	v, err := parseModel(b)
	if err != nil {
		return nil, err
	}
	v.Publisher, v.Provider, v.Offer, v.Dialect, v.Overlay = m.Publisher, m.Provider, m.Offer, dialect, m.Overlay
	if m.Location != (Location{}) {
		return v.At(m.Location)
	}
	return v, nil
}

// mergeAPI merges an apis block into a file's facts: objects merge, arrays and scalars replace, constraints
// add, and the paths it leaves unknown are removed.
func mergeAPI(doc, a map[string]any) {
	for k, v := range a {
		switch k {
		case "dialect", "unknown", "sources", "note":
		case "constraints":
			old, _ := doc["constraints"].([]any)
			doc["constraints"] = append(old, v.([]any)...)
		default:
			doc[k] = merge(doc[k], v)
		}
	}
	for _, p := range unknownList(a) {
		drop(doc, strings.Split(p.(string), "."))
	}
}

func unknownList(a map[string]any) []any {
	l, _ := a["unknown"].([]any)
	return l
}

func merge(base, over any) any {
	bo, ok1 := base.(map[string]any)
	oo, ok2 := over.(map[string]any)
	if !ok1 || !ok2 {
		return over
	}
	out := map[string]any{}
	for k, v := range bo {
		out[k] = v
	}
	for k, v := range oo {
		out[k] = merge(out[k], v)
	}
	return out
}

func drop(doc map[string]any, p []string) {
	if len(p) == 1 {
		delete(doc, p[0])
		return
	}
	if sub, ok := doc[p[0]].(map[string]any); ok {
		drop(sub, p[1:])
	}
}

// KeywordConstraints returns the constraints of a model view that apply to one JSON Schema keyword in a
// structured output for a request: those on structured_output.keywords.<keyword>, or, where there are none,
// those on a keyword class (structured_output.keyword_classes.<class>) the registry makes it a member of. A
// constraint on a keyword wins over one on its class.
func (r *Registry) KeywordConstraints(m *Model, keyword string, a Attrs) []Constraint {
	var own, class []Constraint
	for _, c := range m.Applying(a) {
		if c.Target == "structured_output.keywords."+keyword {
			own = append(own, c)
			continue
		}
		if k, ok := strings.CutPrefix(c.Target, "structured_output.keyword_classes."); ok && r != nil && contains(r.KeywordClasses[k].Members, keyword) {
			class = append(class, c)
		}
	}
	if len(own) > 0 {
		return own
	}
	return class
}
