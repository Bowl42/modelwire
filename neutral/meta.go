package neutral

import "time"

// Meta is what a response's headers say about the call beyond its content: the id the API gave the
// request, how long it asks the client to wait, and the rate limits it reports.
type Meta struct {
	// RequestID is the id the API names the request by, in the header its dialect documents for it
	// (request-id, x-request-id, x-amzn-RequestId); empty when absent.
	RequestID string
	// RetryAfter is how long the API asks the client to wait: Retry-After (seconds, or an HTTP date
	// measured from the response's Date) and any retry header of its own its publisher documents; zero
	// when it does not say.
	RetryAfter time.Duration
	// RateLimits are the limits the response reports, from the headers its publisher documents only; nil
	// when none is present.
	RateLimits []RateLimit
	// Retryable is the API's own word on whether retrying can succeed, where its publisher documents a
	// header for it (fal's X-Fal-Needs-Retry); RetryUnknown otherwise.
	Retryable Retryable
}

// Retryable is whether a response says retrying the request can succeed.
type Retryable int8

const (
	RetryUnknown Retryable = iota
	RetryCan
	RetryCannot
)

// RateLimit is one dimension of a rate limit as a response reports it.
type RateLimit struct {
	// Name is the dimension as the publisher names it: requests, tokens, input-tokens, output-tokens, ...
	Name string
	// Limit and Remaining are the limit and what is left of it; -1 when unknown.
	Limit     int64
	Remaining int64
	// Reset is how long until the limit is replenished, measured from when the response was made; zero
	// when unknown.
	Reset time.Duration
}

// Session is an id a request carries that ties it to others: a conversation id, or a cache-affinity key,
// as a client marks it (Inbound.SessionCandidates lists them, Inbound.Session picks one by a default
// profile).
type Session struct {
	// ID is the value as sent (a JSON string's text unescaped; a header's value), neither trimmed nor
	// bounded: the caller bounds it. For metadata.user_id it is the session id the user_id carries.
	ID string
	// In is where the id came: InBody or InHeader; Name is the body path (metadata.session_id,
	// metadata.user_id, session_id, prompt_cache_key) or the header's canonical name.
	In   string
	Name string
	Kind SessionKind
}

// Places a request carries a value in.
const (
	InBody   = "body"
	InHeader = "header"
	InQuery  = "query"
)

// SessionKind is what a session id identifies.
type SessionKind string

const (
	// SessionConversation: the id names a conversation (or a client session of one): requests with the
	// same id are turns of it.
	SessionConversation SessionKind = "conversation"
	// SessionCacheAffinity: the id is a key requests share to land on the same prompt cache; its
	// granularity is the client's (a conversation, a user, a prompt template).
	SessionCacheAffinity SessionKind = "cache_affinity"
)

// Credential is what a caller authenticated with, read as its dialect carries it. It is never checked
// here: the gateway looks the key up, or verifies a signature against the request with the secret it
// holds for the access key.
type Credential struct {
	// Kind is the catalog auth kind: bearer, header, header_pair, query, aws_sigv4, volc_signature, jwt_hs256.
	Kind string
	// In is where it came (InHeader, InQuery) and Name the header (canonical) or query parameter;
	// Scheme the Authorization scheme word it came with (Bearer, Key, AWS4-HMAC-SHA256, HMAC-SHA256),
	// empty for a header or parameter that is the key itself.
	In     string
	Name   string
	Scheme string
	// Value is the key or token; for a signature (aws_sigv4, volc_signature) the access key id its
	// credential scope names; for jwt_hs256 the access key the token's iss names (the token itself is
	// verified against the request with the secret key).
	Value string
	// Scope is, for a signature, the rest of its credential scope (date/region/service/terminator).
	Scope string
	// SecondName and SecondValue are, for header_pair, the second credential's header (canonical) and
	// value (Doubao Speech's X-Api-Access-Key beside the app id in Name and Value).
	SecondName, SecondValue string
}
