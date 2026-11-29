package neutral

import "encoding/json"

// ---------------------------------------------------------------- model listings

// ModelsRequest asks an API which models it serves: one model by its id, or a page of the listing.
type ModelsRequest struct {
	// ID names the model to read; empty: a page of the listing.
	ID string `json:"id,omitempty"`
	// Task selects the listing of one task on APIs that keep one per task (OpenRouter's image and video
	// model listings): a catalog task word (image_generation, video_generation); empty: the main listing.
	Task string `json:"task,omitempty"`
	Page *Page  `json:"page,omitempty"`
	// Extra holds the dialect's query parameters this type does not model (filters such as lifecycle or
	// output_modalities), by dialect.
	Extra Extra `json:"extra,omitempty"`
}

// ModelList is an API's answer about its models: a page of the listing, or the one model a get named
// (One).
type ModelList struct {
	Models []ModelInfo `json:"models"`
	// One marks the answer to a get: the one model, not a listing.
	One bool `json:"one,omitempty"`
	// HasMore says more pages follow. First and Last are the cursors of this page's ends (Anthropic's
	// first_id and last_id); Next is the next page's token or URL (Gemini's nextPageToken, OpenRouter's
	// links.next).
	HasMore bool   `json:"has_more,omitempty"`
	First   string `json:"first,omitempty"`
	Last    string `json:"last,omitempty"`
	Next    string `json:"next,omitempty"`
	// Total is the number of models the query matches in all, when the API says.
	Total  *int   `json:"total,omitempty"`
	Origin string `json:"origin,omitempty"`
	Extra  Extra  `json:"extra,omitempty"`
}

// ModelInfo is one model as an API describes it. These are the API's own statements about the model, not
// catalog facts; fields it does not give stay empty.
type ModelInfo struct {
	// ID is the id a request names the model by (for Gemini, the resource name without "models/").
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
	// Created is a Unix time in seconds: when the model was created or released, as the API says.
	Created int64 `json:"created,omitempty"`
	// OwnedBy is the organization that owns the model (OpenAI owned_by).
	OwnedBy string `json:"owned_by,omitempty"`
	// Line is the model line or family the API places it in (Anthropic line); BaseModel the base model a
	// version belongs to and Version its version (Gemini baseModelId and version); Slug the API's
	// canonical slug for the id (OpenRouter canonical_slug).
	Line      string `json:"line,omitempty"`
	BaseModel string `json:"base_model,omitempty"`
	Version   string `json:"version,omitempty"`
	Slug      string `json:"slug,omitempty"`
	// Lifecycle is active, deprecated or retired where the API says; DeprecatedAt and RetiresAt are an ISO
	// 8601 date or date-time as the API writes it (OpenAI shutdown_date, OpenRouter expiration_date).
	Lifecycle    string `json:"lifecycle,omitempty"`
	DeprecatedAt string `json:"deprecated_at,omitempty"`
	RetiresAt    string `json:"retires_at,omitempty"`
	// KnowledgeCutoff is a date as the API writes it.
	KnowledgeCutoff string `json:"knowledge_cutoff,omitempty"`

	// ContextWindow is the whole context in tokens; InputTokenLimit the most input tokens and
	// OutputTokenLimit the most output tokens a request may ask for.
	ContextWindow    *int `json:"context_window,omitempty"`
	InputTokenLimit  *int `json:"input_token_limit,omitempty"`
	OutputTokenLimit *int `json:"output_token_limit,omitempty"`
	// InputModalities and OutputModalities are modality words as the API writes them (text, image, ...).
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
	// Methods are the API methods the model serves, in the API's words (Gemini
	// supportedGenerationMethods); Endpoints the request paths that serve it (OpenRouter endpoints).
	Methods   []string `json:"methods,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	// Thinking says whether the model thinks (Gemini thinking).
	Thinking *bool `json:"thinking,omitempty"`
	// Parameters are the request parameters the model takes, in the dialect's words (OpenRouter
	// supported_parameters).
	Parameters []string `json:"parameters,omitempty"`
	// Defaults are the values the API uses for request fields left out, by the field's name in the
	// dialect (temperature, top_p, top_k, ...); MaxTemperature the highest temperature it takes.
	Defaults       map[string]json.RawMessage `json:"defaults,omitempty"`
	MaxTemperature *float64                   `json:"max_temperature,omitempty"`
	// Prices are what the API says it charges, per one unit of each catalog meter (text_in, text_out,
	// cache_read, requests, web_search, ...), as decimal strings copied as written, in PriceCurrency.
	Prices        map[string]string `json:"prices,omitempty"`
	PriceCurrency string            `json:"price_currency,omitempty"`
	// Video is what a video generation model takes, where the listing says.
	Video *VideoOptions `json:"video,omitempty"`
	Extra Extra         `json:"extra,omitempty"`
}

// VideoOptions are the output settings a video model takes, as a listing gives them.
type VideoOptions struct {
	// Durations in seconds; -1 where the API says the model chooses the length itself.
	Durations    []int    `json:"durations,omitempty"`
	Resolutions  []string `json:"resolutions,omitempty"`
	AspectRatios []string `json:"aspect_ratios,omitempty"`
	// Sizes are WIDTHxHEIGHT.
	Sizes []string `json:"sizes,omitempty"`
	// FrameImages are the frame roles it takes images for (first_frame, last_frame).
	FrameImages []string `json:"frame_images,omitempty"`
	// Audio says it can generate audio with the video; Seed that it takes a seed.
	Audio *bool `json:"audio,omitempty"`
	Seed  *bool `json:"seed,omitempty"`
}
