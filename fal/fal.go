// Package fal reads fal's Platform APIs (GET https://api.fal.ai/v1/models, the model endpoints, and GET
// https://api.fal.ai/v1/models/pricing, their unit prices) and maps each image, video, text-to-speech or
// speech-to-text endpoint into a catalog offer of the provider "fal" (catalog/embedded/fal/provider.json).
// fal lists over a thousand endpoints and changes them daily, so they are read live, not copied into
// files.
//
// An offer holds what the APIs state about the endpoint, mapped only where the meaning is the catalog's:
//
//   - ids: the endpoint id; display_name: metadata.display_name.
//   - dialects: by metadata.category: text-to-image and image-to-image are fal.queue_images; text-to-video,
//     image-to-video and video-to-video fal.queue_videos; text-to-speech fal.queue_speech; speech-to-text
//     fal.queue_transcriptions. Other categories (text-to-audio, which holds music and sound effects and
//     also some speech endpoints such as fal-ai/elevenlabs/tts/eleven-v3; audio-to-audio; 3D; LLMs;
//     training) get no offer: the category is fal's statement of what an endpoint does, and no other
//     field says an endpoint speaks or transcribes. The category listing can leave out an endpoint whose
//     metadata names the category (fal-ai/whisper is speech-to-text, yet category=speech-to-text did not
//     list it on 2026-11-20); FetchModels returns what the query answers, and a query by endpoint_id finds
//     it.
//   - lifecycle: deprecated where metadata.status is deprecated (status active says no stage).
//   - dates.retires_at from retires_at; migration.suggested from replacement (an endpoint id fal serves).
//   - parameters: with the models API's expand=openapi-3.0, every property of the endpoint's input schema
//     (the body of POST /{endpoint id}): its name, enum values, minimum and maximum, default, integer, and
//     nullable where the schema allows null beside another type; a free string is input text, an object or
//     array input json. These are the fields the queue codecs pick an endpoint's spelling from (image_url or
//     first_frame_url, a duration of 5 or "8s", text or prompt, language or language_code), and the values
//     they check a request against (a voice an enum lists, a speed's range).
//   - one book in the price's currency: the pricing API's unit_price per billing unit, on the meter
//     billing_units, with the unit fal names (video, image, a GPU unit, ...) in the rule's note.
//
// # Prices
//
// fal documents unit_price as the "base price per billing unit" and the cost of a request as the unit
// price times its billing units, with "proportional adjustments for resolution/length" for output-based
// prices: how many units a request counts is the endpoint's own rule (its model page states it in prose,
// such as Veo 3.1's price per second doubling with audio) and the response reports it in the
// X-Fal-Billable-Units header, which the queue codecs read as usage on billing_units. So the book prices
// the units fal counts, never a video or an image as such. The pricing API needs an API key, and fal says
// "custom pricing or discounts may be applied based on account status": the prices are those of the
// account whose key reads them, not a list price. A price that is not a plain decimal is left out.
//
// # Catalog models
//
// An offer names a catalog model only where the endpoint id itself gives the publisher's id: it is
// exactly <owner>/<app>, <owner> the key of a catalog provider with families and <app> an id or alias of a
// model that provider publishes (xai/grok-imagine-image, openai/gpt-image-2). No other matching is done: an
// endpoint path after the app (xai/grok-imagine-video/v1.5/text-to-video), fal's own owner (fal-ai/veo3.1)
// or a display name ("Veo 3.1") names no model, since no fal page says which publisher snapshot an endpoint
// serves. An offer that names no model has a nil Of, and its view holds its own facts only.
package fal

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// The Platform APIs.
const (
	ModelsURL  = "https://api.fal.ai/v1/models"
	PricingURL = "https://api.fal.ai/v1/models/pricing"
)

// Model is one model endpoint of the models API.
type Model struct {
	EndpointID string   `json:"endpoint_id"`
	Metadata   Metadata `json:"metadata"`
	// RetiresAt is an ISO 8601 timestamp or nil; Replacement an endpoint id or nil.
	RetiresAt   *string `json:"retires_at"`
	Replacement *string `json:"replacement"`
	// OpenAPI is the endpoint's OpenAPI 3.0 document, with expand=openapi-3.0.
	OpenAPI json.RawMessage `json:"openapi,omitempty"`
}

// Metadata is a model endpoint's metadata.
type Metadata struct {
	DisplayName string `json:"display_name"`
	// Category: text-to-image, image-to-video, text-to-video, text-to-speech, speech-to-text, image-to-3d,
	// training, ...
	Category    string `json:"category"`
	Description string `json:"description"`
	// Status is active or deprecated.
	Status      string   `json:"status"`
	Tags        []string `json:"tags"`
	UpdatedAt   string   `json:"updated_at"`
	ModelURL    string   `json:"model_url"`
	LicenseType string   `json:"license_type"`
	Date        string   `json:"date"`
	Kind        string   `json:"kind"`
	Group       *struct {
		Key   string `json:"key"`
		Label string `json:"label"`
	} `json:"group,omitempty"`
}

// Price is one entry of the pricing API.
type Price struct {
	EndpointID string      `json:"endpoint_id"`
	UnitPrice  json.Number `json:"unit_price"`
	Unit       string      `json:"unit"`
	Currency   string      `json:"currency"`
}

// FetchModels reads the models API with the query given (category, q, status, endpoint_id, expand, limit),
// following next_cursor until has_more is false. key is optional (it raises the rate limit); hc nil:
// http.DefaultClient.
func FetchModels(ctx context.Context, hc *http.Client, key string, query url.Values) ([]Model, error) {
	var out []Model
	seen := map[string]bool{}
	q := url.Values{}
	for k, v := range query {
		q[k] = append([]string(nil), v...)
	}
	for {
		var page struct {
			Models     []Model `json:"models"`
			NextCursor *string `json:"next_cursor"`
			HasMore    bool    `json:"has_more"`
		}
		if err := get(ctx, hc, key, ModelsURL, q, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Models...)
		if !page.HasMore || page.NextCursor == nil || *page.NextCursor == "" {
			return out, nil
		}
		if seen[*page.NextCursor] {
			return nil, fmt.Errorf("fal: models pages loop at cursor %s", *page.NextCursor)
		}
		seen[*page.NextCursor] = true
		q.Set("cursor", *page.NextCursor)
	}
}

// FetchPrices reads the pricing API for the endpoint ids, 50 at a time (the most it takes). It needs an
// API key.
func FetchPrices(ctx context.Context, hc *http.Client, key string, ids []string) ([]Price, error) {
	if key == "" {
		return nil, fmt.Errorf("fal: the pricing API needs an API key")
	}
	var out []Price
	for i := 0; i < len(ids); i += 50 {
		q := url.Values{"endpoint_id": ids[i:min(i+50, len(ids))]}
		var page struct {
			Prices  []Price `json:"prices"`
			HasMore bool    `json:"has_more"`
		}
		if err := get(ctx, hc, key, PricingURL, q, &page); err != nil {
			return nil, err
		}
		if page.HasMore {
			return nil, fmt.Errorf("fal: the pricing API has more prices for %v than one page, and documents no way to read them", q["endpoint_id"])
		}
		out = append(out, page.Prices...)
	}
	return out, nil
}

func get(ctx context.Context, hc *http.Client, key, base string, q url.Values, v any) error {
	if hc == nil {
		hc = http.DefaultClient
	}
	u := base
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Key "+key)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("fal: GET %s: %s: %s", u, resp.Status, strings.TrimSpace(string(b)))
	}
	d := json.NewDecoder(resp.Body)
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("fal: GET %s: %w", u, err)
	}
	return nil
}
