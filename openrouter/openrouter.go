// Package openrouter reads OpenRouter's models API (GET /api/v1/models) and maps each model it lists
// into a catalog offer of the provider "openrouter" (catalog/embedded/openrouter/provider.json).
//
// An offer holds what the API states about the model, mapped only where the meaning is the same as the
// catalog's:
//
//   - ids: the OpenRouter model id; display_name: its name.
//   - dialects: from the model's endpoints (the request paths OpenRouter says serve it), each path mapped
//     to the registry dialect served there (/api/v1/embeddings to openai.embeddings, /api/v1/audio/speech
//     to openai.audio_speech, /api/v1/audio/transcriptions to openai.audio_transcriptions); without
//     endpoints, from its output modalities (embeddings, speech and transcription among them). A model
//     served on no dialect the registry names (only the Batch, rerank or alpha APIs) gets no offer.
//   - text.context_window from context_length; text.max_output_tokens from
//     top_provider.max_completion_tokens when it is not null.
//   - modalities: the input and output modalities whose names are catalog modality words (text, image,
//     audio, video); file, embeddings, speech, transcription, rerank and decisions are left out.
//   - request_fields: true for each of supported_parameters; never false.
//   - dates.retires_at from expiration_date.
//   - one USD price book, described below.
//
// # Prices
//
// Every pricing key of the models API's OpenAPI schema (PublicPricing) is mapped by the definition
// OpenRouter gives it there, each price copied as OpenRouter writes it, per 1 unit:
//
//	key                   documented definition ("Price in USD ...")             meter
//	prompt                "per token for prompt (input) processing"              text_in
//	completion            "per token for completion (output) generation"         text_out
//	internal_reasoning    "per internal reasoning token"                         reasoning_out
//	input_cache_read      "per cached input token (read)"                        cache_read
//	input_cache_write     "per cache-write token"; for providers with several    cache_write_5m where
//	                      TTLs "the default (5-minute) cache-write rate"         input_cache_write_1h is
//	                                                                             given, else cache_write
//	input_cache_write_1h  "per 1-hour cache-write token"                         cache_write_1h
//	input_audio_cache     "per cached audio input token"                         cache_audio
//	audio                 "per audio input token"                                audio_in
//	audio_output          "per audio output token"                               audio_out
//	image                 "per input image"                                      images_in
//	image_output          "per output image"                                     images_out
//	image_token           "per image token"                                      image_tokens
//	request               "per request"                                          requests
//	web_search            "per web search"                                       web_search
//
// image and image_output are mapped as documented, per image, though the values OpenRouter publishes
// contradict that for many models: image_output of openai/gpt-image-1 is "0.00004" and of
// google/gemini-3-pro-image "0.00012", OpenAI's and Google's prices per image output token, and many
// models give image_output equal to image_token; image of google/gemini-3-pro-image is "0.000002", its
// prompt price per token, while image of x-ai/grok-imagine-image-2.0 ("0.01") reads as
// per image. No OpenRouter page says which unit a value is
// in, so a price under images_in or images_out is OpenRouter's documented claim, not a checked one.
// image_token and input_audio_cache are documented without saying input or output, or read or write,
// and their meters say no more.
//
// Overrides become conditional rules: min_prompt_tokens as input_tokens > n, utc_start, utc_end and
// utc_days as a time window in UTC; a meter whose overrides cannot be stated exactly is left out
// entirely. A price of -1 (a router's dynamic price) or one that is not a plain decimal is left out.
//
// discount ("the price is multiplied by (1 - discount)") becomes the book's discount, which the
// catalog's evaluation applies to every price of the book.
//
// # Catalog models
//
// An offer names a catalog model only where OpenRouter itself gives the publisher's id: the OpenRouter id
// is <author>/<slug>, and the offer serves a catalog model when <author> is the key of a catalog provider
// with families and <slug>, or else the part of canonical_slug after "<author>/", is exactly an id or alias
// of a model that provider publishes. No other matching is done (no case folding, no swapping of dots and
// dashes, no variant suffixes stripped), so anthropic/claude-sonnet-4.5 serves no catalog model while
// google/gemini-2.5-pro serves gemini-2.5-pro. An offer that names no model has a nil Of, and its view
// holds its own facts only.
package openrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// ModelsURL is the models API: text-output models. ModelsAllURL lists every model, whatever it outputs;
// AudioModelsURL the speech and transcription models; EmbeddingsModelsURL is the embeddings models API
// (GET /api/v1/embeddings/models), whose entries have the same shape. Each reads with Fetch.
const (
	ModelsURL           = "https://openrouter.ai/api/v1/models"
	ModelsAllURL        = ModelsURL + "?output_modalities=all"
	AudioModelsURL      = ModelsURL + "?output_modalities=speech,transcription"
	EmbeddingsModelsURL = "https://openrouter.ai/api/v1/embeddings/models"
)

// Model is one entry of the models API, as OpenRouter documents it (OpenAPI schema Model). Prices are
// strings, exact.
type Model struct {
	ID                  string                  `json:"id"`
	CanonicalSlug       string                  `json:"canonical_slug"`
	HuggingFaceID       *string                 `json:"hugging_face_id"`
	Name                string                  `json:"name"`
	Created             int64                   `json:"created"`
	Description         string                  `json:"description"`
	ContextLength       *int64                  `json:"context_length"`
	Architecture        Architecture            `json:"architecture"`
	Pricing             Pricing                 `json:"pricing"`
	TopProvider         TopProvider             `json:"top_provider"`
	PerRequestLimits    *PerRequestLimits       `json:"per_request_limits"`
	SupportedParameters []string                `json:"supported_parameters"`
	DefaultParameters   map[string]*json.Number `json:"default_parameters"`
	SupportedVoices     []string                `json:"supported_voices"`
	// KnowledgeCutoff and ExpirationDate are YYYY-MM-DD or nil.
	KnowledgeCutoff *string `json:"knowledge_cutoff"`
	ExpirationDate  *string `json:"expiration_date"`
	Links           struct {
		Details string `json:"details"`
	} `json:"links"`
	// Endpoints are the request paths that serve the model (/api/v1/chat/completions, ...).
	Endpoints   []string        `json:"endpoints"`
	Reasoning   *Reasoning      `json:"reasoning,omitempty"`
	Benchmarks  json.RawMessage `json:"benchmarks,omitempty"`
	AliasTarget *struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"alias_target,omitempty"`
}

// Architecture is the model's modalities, tokenizer and instruction format.
type Architecture struct {
	Modality         *string  `json:"modality"`
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
	Tokenizer        string   `json:"tokenizer"`
	InstructType     *string  `json:"instruct_type"`
}

// Pricing is the model's prices in USD: per token, per request, per image or per web search as each field
// says. Absent fields are "".
type Pricing struct {
	Prompt            string       `json:"prompt"`
	Completion        string       `json:"completion"`
	Request           string       `json:"request,omitempty"`
	Image             string       `json:"image,omitempty"`
	ImageOutput       string       `json:"image_output,omitempty"`
	ImageToken        string       `json:"image_token,omitempty"`
	Audio             string       `json:"audio,omitempty"`
	AudioOutput       string       `json:"audio_output,omitempty"`
	InputAudioCache   string       `json:"input_audio_cache,omitempty"`
	WebSearch         string       `json:"web_search,omitempty"`
	InternalReasoning string       `json:"internal_reasoning,omitempty"`
	InputCacheRead    string       `json:"input_cache_read,omitempty"`
	InputCacheWrite   string       `json:"input_cache_write,omitempty"`
	InputCacheWrite1h string       `json:"input_cache_write_1h,omitempty"`
	Discount          *json.Number `json:"discount,omitempty"`
	Overrides         []Override   `json:"overrides,omitempty"`
}

// Override is a conditional override of the base prices: it applies when all its conditions hold; among
// applying overrides later ones win per price; prices it does not give are the base prices.
type Override struct {
	Prompt            string `json:"prompt,omitempty"`
	Completion        string `json:"completion,omitempty"`
	Audio             string `json:"audio,omitempty"`
	InputAudioCache   string `json:"input_audio_cache,omitempty"`
	InputCacheRead    string `json:"input_cache_read,omitempty"`
	InputCacheWrite   string `json:"input_cache_write,omitempty"`
	InputCacheWrite1h string `json:"input_cache_write_1h,omitempty"`
	// MinPromptTokens: the override applies when the request's prompt tokens are strictly more.
	MinPromptTokens *json.Number `json:"min_prompt_tokens,omitempty"`
	// UTCStart and UTCEnd are HHMM clock numbers of a daily window [start, end) in UTC, which may wrap
	// past midnight; UTCDays (monday ... sunday) limits it to those UTC weekdays.
	UTCStart *json.Number `json:"utc_start,omitempty"`
	UTCEnd   *json.Number `json:"utc_end,omitempty"`
	UTCDays  []string     `json:"utc_days,omitempty"`
}

// TopProvider is the limits of the model's top provider.
type TopProvider struct {
	ContextLength       *int64 `json:"context_length"`
	MaxCompletionTokens *int64 `json:"max_completion_tokens"`
	IsModerated         bool   `json:"is_moderated"`
}

// PerRequestLimits are per-request token limits.
type PerRequestLimits struct {
	PromptTokens     *json.Number `json:"prompt_tokens"`
	CompletionTokens *json.Number `json:"completion_tokens"`
}

// Reasoning is the model's reasoning configuration.
type Reasoning struct {
	Mandatory         bool     `json:"mandatory"`
	SupportedEfforts  []string `json:"supported_efforts,omitempty"`
	DefaultEffort     *string  `json:"default_effort,omitempty"`
	DefaultEnabled    *bool    `json:"default_enabled,omitempty"`
	SupportsMaxTokens *bool    `json:"supports_max_tokens,omitempty"`
}

// Fetch reads the models API at url (ModelsURL, ModelsAllURL or a filtered query), following
// links.next until it is null. hc nil: http.DefaultClient.
func Fetch(ctx context.Context, hc *http.Client, rawURL string) ([]Model, error) {
	if hc == nil {
		hc = http.DefaultClient
	}
	var out []Model
	seen := map[string]bool{}
	for next := rawURL; next != ""; {
		if seen[next] {
			return nil, fmt.Errorf("openrouter: models pages loop at %s", next)
		}
		seen[next] = true
		page, err := fetchPage(ctx, hc, next)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Data...)
		if page.Links.Next == nil || *page.Links.Next == "" {
			break
		}
		base, err := url.Parse(next)
		if err != nil {
			return nil, err
		}
		ref, err := url.Parse(*page.Links.Next)
		if err != nil {
			return nil, fmt.Errorf("openrouter: links.next: %w", err)
		}
		next = base.ResolveReference(ref).String()
	}
	return out, nil
}

type modelsPage struct {
	Data       []Model `json:"data"`
	TotalCount *int64  `json:"total_count"`
	Links      struct {
		Next *string `json:"next"`
	} `json:"links"`
}

func fetchPage(ctx context.Context, hc *http.Client, u string) (*modelsPage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("openrouter: GET %s: %s: %s", u, resp.Status, b)
	}
	var p modelsPage
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		return nil, fmt.Errorf("openrouter: GET %s: %w", u, err)
	}
	return &p, nil
}
