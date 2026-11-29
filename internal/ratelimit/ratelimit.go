// Package ratelimit reads the rate-limit headers publishers document into neutral.RateLimit values.
// Only headers an official page documents are read; their names, formats and meanings are cited next to
// each table. Reading allocates nothing when none of a table's headers is present, and one slice
// otherwise.
package ratelimit

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/neutral"
)

// dimension is one documented limit: its name and its limit, remaining and reset headers (canonical
// form).
type dimension struct {
	name, limit, remaining, reset string
}

// OpenAI's headers, from "Rate limits in headers" of
// https://developers.openai.com/api/docs/guides/rate-limits (checked 2026-11-19): limit and remaining are
// integers; reset is a duration ("1s", "6m0s"). The project-tokens headers are present only where a
// project-scoped token limit applies.
var openAI = []dimension{
	{"requests", "X-Ratelimit-Limit-Requests", "X-Ratelimit-Remaining-Requests", "X-Ratelimit-Reset-Requests"},
	{"tokens", "X-Ratelimit-Limit-Tokens", "X-Ratelimit-Remaining-Tokens", "X-Ratelimit-Reset-Tokens"},
	{"project-tokens", "X-Ratelimit-Limit-Project-Tokens", "X-Ratelimit-Remaining-Project-Tokens", "X-Ratelimit-Reset-Project-Tokens"},
}

// Anthropic's headers, from "Response headers" of https://platform.claude.com/docs/en/api/rate-limits
// (checked 2026-11-19): limit and remaining are integers (remaining tokens are rounded to the nearest
// thousand, as the page says); reset is an RFC 3339 time. The priority headers are sent on the Priority
// Tier only.
var anthropic = []dimension{
	{"requests", "Anthropic-Ratelimit-Requests-Limit", "Anthropic-Ratelimit-Requests-Remaining", "Anthropic-Ratelimit-Requests-Reset"},
	{"tokens", "Anthropic-Ratelimit-Tokens-Limit", "Anthropic-Ratelimit-Tokens-Remaining", "Anthropic-Ratelimit-Tokens-Reset"},
	{"input-tokens", "Anthropic-Ratelimit-Input-Tokens-Limit", "Anthropic-Ratelimit-Input-Tokens-Remaining", "Anthropic-Ratelimit-Input-Tokens-Reset"},
	{"output-tokens", "Anthropic-Ratelimit-Output-Tokens-Limit", "Anthropic-Ratelimit-Output-Tokens-Remaining", "Anthropic-Ratelimit-Output-Tokens-Reset"},
	{"priority-input-tokens", "Anthropic-Priority-Input-Tokens-Limit", "Anthropic-Priority-Input-Tokens-Remaining", "Anthropic-Priority-Input-Tokens-Reset"},
	{"priority-output-tokens", "Anthropic-Priority-Output-Tokens-Limit", "Anthropic-Priority-Output-Tokens-Remaining", "Anthropic-Priority-Output-Tokens-Reset"},
}

// OpenRouter's headers, from https://openrouter.ai/docs/api_reference/limits (checked 2026-11-19): sent
// only on OpenRouter's own 429 for a free-model or key-management limit, describing the limit that was
// hit (the page names no dimension, so Name is empty); X-RateLimit-Reset is "the reset time in
// milliseconds since the Unix epoch"; the format of the others is not stated, read as integers.
var openRouter = []dimension{
	{"", "X-Ratelimit-Limit", "X-Ratelimit-Remaining", "X-Ratelimit-Reset"},
}

// OpenAI reads OpenAI's rate-limit headers.
func OpenAI(h http.Header) []neutral.RateLimit {
	return read(h, openAI, func(v string, _ http.Header) time.Duration {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return 0
		}
		return d
	})
}

// Anthropic reads Anthropic's rate-limit headers; a reset time is measured from the response's Date
// (else now).
func Anthropic(h http.Header) []neutral.RateLimit {
	return read(h, anthropic, func(v string, h http.Header) time.Duration {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return 0
		}
		return until(h, t)
	})
}

// OpenRouter reads OpenRouter's rate-limit headers.
func OpenRouter(h http.Header) []neutral.RateLimit {
	return read(h, openRouter, func(v string, h http.Header) time.Duration {
		ms, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0
		}
		return until(h, time.UnixMilli(ms))
	})
}

func read(h http.Header, dims []dimension, reset func(string, http.Header) time.Duration) []neutral.RateLimit {
	var out []neutral.RateLimit
	for _, d := range dims {
		l, r, s := get(h, d.limit), get(h, d.remaining), get(h, d.reset)
		if l == "" && r == "" && s == "" {
			continue
		}
		if out == nil {
			out = make([]neutral.RateLimit, 0, len(dims))
		}
		x := neutral.RateLimit{Name: d.name, Limit: number(l), Remaining: number(r)}
		if s != "" {
			x.Reset = reset(s, h)
		}
		out = append(out, x)
	}
	return out
}

// get is the header's first value, trimmed, without allocating: names are canonical.
func get(h http.Header, name string) string {
	v := h[name]
	if len(v) == 0 {
		return ""
	}
	return strings.TrimSpace(v[0])
}

func number(v string) int64 {
	if v == "" {
		return -1
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// until is the time from the response's making (its Date header, else now) to t; zero when past.
func until(h http.Header, t time.Time) time.Duration {
	now := time.Now()
	if d := get(h, "Date"); d != "" {
		if x, err := http.ParseTime(d); err == nil {
			now = x
		}
	}
	if d := t.Sub(now); d > 0 {
		return d
	}
	return 0
}

// FalNeedsRetry reads fal's X-Fal-Needs-Retry: "1 when a retry can succeed. 0 when a retry cannot
// succeed." (https://fal.ai/docs/api-reference/inference-api/index, "Response headers", checked
// 2026-11-19).
func FalNeedsRetry(h http.Header) neutral.Retryable {
	switch get(h, "X-Fal-Needs-Retry") {
	case "1":
		return neutral.RetryCan
	case "0":
		return neutral.RetryCannot
	}
	return neutral.RetryUnknown
}
