package dialect

import (
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Options are of distinct kinds, one per kind of entry point, so that an option given where it means
// nothing does not compile. An option that means something in several places (WithModel) is one value
// of every kind it serves.

// RequestOption steers the requests an API renders for an upstream: NewRequest, NewPoll, NewResult,
// NewCancel, NewList, NewContent.
type RequestOption interface{ applyRequest(*requestConfig) }

// ResponseOption steers what an API writes back to a caller: EncodeResponse, NewStreamWriter,
// ResponseHeader.
type ResponseOption interface{ applyResponse(*wire.ResponseOptions) }

// ReadOption steers reading an upstream's answer: ReadResponse, ReadError, ReadStream, ReadRaw,
// ReadRawResponse, ScanResponse, NewRawStream, NewEventScanner, ReadCancelled, ReadJobs, ReadEmbeddings.
type ReadOption interface{ applyRead(readConfig) readConfig }

// InboundOption steers reading a caller's request: Inbound.
type InboundOption interface {
	applyInbound(inboundConfig) inboundConfig
}

// CheckOption steers Check.
type CheckOption interface{ applyCheck(*encodeConfig) }

type requestConfig struct {
	encodeConfig
	targetConfig
}

// targetConfig is where a rendered request goes: the base URL, and the caller's headers.
type targetConfig struct {
	base   string
	header http.Header
}

// encodeConfig is the target a request is checked and rendered for: Check's and NewRequest's alike.
type encodeConfig struct {
	enc  wire.EncodeOptions
	caps catalog.Capabilities
	// src is the context the request's omitted fields get their meaning in (WithSourceDefaults; Check only)
	src *DefaultContext
}

// readFlags are the read options that switch something on.
type readFlags uint8

const (
	readSkip         readFlags = 1 << iota // WithSkipBadEvents: drop an event that fails (else it ends the stream)
	readFullScan                           // every event scanned and patched in full (fullScan)
	readRawMalformed                       // WithForwardMalformed
	readKeys                               // WithKeyFacts
	readEOFTail                            // WithEOFTail
)

type readConfig struct {
	maxBody  int64
	patch    *patch.Patch
	maxEvent int
	pool     wire.BufferPool
	large    *wire.LargeEvents // WithLargeEvents
	// flags are the options that only switch something on, in one byte: the config is passed by value
	// from option to option, and each field more is copied each time (and on arm64 takes it out of the
	// argument registers)
	flags readFlags
	// WithSkipBadEvents (readSkip): the report of an event dropped
	skipReport func(*SkippedEvent)
	// the request a stream answers (ForRequest), the framing it asked for, and the model (WithModel)
	request any
	framing neutral.StreamFraming
	model   *catalog.Model
	// header is the response's headers (ReadRaw sets it)
	header http.Header
}

type inboundConfig struct {
	maxBody int64
	body    []byte
	hasBody bool
	// at, atSize: a body given by WithBodyAt (hasBody set too)
	at      io.ReaderAt
	atSize  int64
	auths   []catalog.Auth
	authSet bool
}

// WithBaseURL is the base URL requests go to: the one the publisher documents for the dialect (what its
// official SDK takes as base_url), path included: https://api.openai.com/v1, https://api.anthropic.com,
// https://bedrock-runtime.us-east-1.amazonaws.com. The dialect's paths are relative to it. Required.
// Package upstream resolves it for a catalog endpoint or a relay (upstream.Dialect.Options).
func WithBaseURL(u string) RequestOption { return baseURL(u) }

type baseURL string

func (o baseURL) applyRequest(c *requestConfig) { c.base = string(o) }

// WithHeader adds a header to the request, after the dialect's (a header the dialect set is replaced).
func WithHeader(name, value string) RequestOption { return header{name, value} }

type header struct{ name, value string }

func (o header) applyRequest(c *requestConfig) {
	if c.header == nil {
		c.header = http.Header{}
	}
	c.header.Add(o.name, o.value)
}

// EncodeOption is an option of both Check and NewRequest: the target a request is checked and rendered
// for.
type EncodeOption interface {
	RequestOption
	CheckOption
}

// ModelOption is an option of every kind a catalog model steers: Check, NewRequest, the reading of a
// stream (whose decoder may read the model's documented formats) and the writing of an answer.
type ModelOption interface {
	EncodeOption
	ResponseOption
	ReadOption
}

// WithModel is the catalog model a request is checked against and rendered for, or a response written as: a
// model (or a platform offer's view, catalog.Model.For / At). A view for another dialect is viewed for
// the API's own first. Without it requests are rendered as given and responses carry only what came from
// the dialect itself.
func WithModel(m *catalog.Model) ModelOption { return model{m} }

type model struct{ m *catalog.Model }

func (o model) applyRequest(c *requestConfig)         { c.enc.Model = o.m }
func (o model) applyResponse(c *wire.ResponseOptions) { c.Model = o.m }
func (o model) applyCheck(c *encodeConfig)            { c.enc.Model = o.m }
func (o model) applyRead(c readConfig) readConfig     { c.model = o.m; return c }

// encodeOption sets one field of the encoder's options.
type encodeOption func(*wire.EncodeOptions)

func (o encodeOption) applyRequest(c *requestConfig) { o(&c.enc) }
func (o encodeOption) applyCheck(c *encodeConfig)    { o(&c.enc) }

// WithAPIVersion is the API version to name where the dialect has versions (Anthropic's
// anthropic-version); catalog conditions on api_version see it.
func WithAPIVersion(v string) EncodeOption {
	return encodeOption(func(o *wire.EncodeOptions) { o.APIVersion = v })
}

// WithAccount lists the settings of the calling account (catalog account_features:
// zero_data_retention, customer_managed_keys, verified_organization); catalog conditions on account see
// them.
func WithAccount(features ...string) EncodeOption {
	return encodeOption(func(o *wire.EncodeOptions) { o.Account = append(o.Account, features...) })
}

// WithRegion is the data-residency region the request goes to (a catalog region name).
func WithRegion(r string) EncodeOption {
	return encodeOption(func(o *wire.EncodeOptions) { o.Region = r })
}

// WithSite names the provider site and the endpoint (catalog keys) the request goes to; catalog
// conditions on site and endpoint see them.
func WithSite(site, endpoint string) EncodeOption {
	return encodeOption(func(o *wire.EncodeOptions) { o.Site, o.Endpoint = site, endpoint })
}

// WithStreamUsage asks a streamed request to report usage where the dialect makes it optional (Chat
// Completions stream_options.include_usage). Without it: asked when the catalog model says the API
// takes the field, never without a model. A request that sets the field itself keeps its own value.
func WithStreamUsage(on bool) EncodeOption {
	return encodeOption(func(o *wire.EncodeOptions) { o.StreamUsage = &on })
}

// WithCapabilities layers caller-supplied capabilities over the catalog model's facts (see
// catalog.Capabilities), after those of the model's overlay (Model.Overlay); it takes effect with
// WithModel. Check reports what they say against a request as issues of Scope caller, Source.Ref
// RefCaller, apart from the catalog's facts.
func WithCapabilities(caps catalog.Capabilities) EncodeOption { return capabilities{caps} }

type capabilities struct{ caps catalog.Capabilities }

func (o capabilities) applyRequest(c *requestConfig) { c.caps = o.caps }
func (o capabilities) applyCheck(c *encodeConfig)    { c.caps = o.caps }

// WithReasoningField is where a Chat Completions response carries reasoning, whatever the model says:
// reasoning_content, reasoning, or reasoning_details. Without it: the field the reasoning came in, else
// the model's.
func WithReasoningField(f string) ResponseOption { return reasoningField(f) }

type reasoningField string

func (o reasoningField) applyResponse(c *wire.ResponseOptions) { c.ReasoningField = string(o) }

// WithCreated is when an answer was made, for a dialect whose answer says it (Chat Completions' and
// Completions' created) where the response does not carry the upstream's own time: a gateway passes its
// clock's time (time.Now()) here; encoders never read a clock, so the same response encodes to the same
// bytes. Without it the field is left out where the response has none.
func WithCreated(t time.Time) ResponseOption { return created(t.Unix()) }

type created int64

func (o created) applyResponse(c *wire.ResponseOptions) { c.Created = int64(o) }

// WithResponseLoss allows EncodeResponse and a StreamWriter to leave out content of the codes given that
// their dialect cannot carry (issues of Kind Unrepresentable: usage_field, usage_unread (a count another
// dialect's upstream stated that no reader could read), usage_unstated (a member the dialect's usage
// requires that the usage does not state: left out, never written as 0), response_field, foreign_field,
// signature, encrypted_reasoning, citations, stop_detail, part_<type>, text_joined, ...); given more than
// once, every code given is allowed. Without it they refuse any such content with an *IssueError and
// write nothing of what has it: the caller decides, before writing begins, what of an answer may be lost.
func WithResponseLoss(codes ...string) ResponseOption {
	s := slices.Clone(codes)
	slices.Sort(s)
	return responseLoss(slices.Compact(s))
}

// responseLoss is a sorted set of codes.
type responseLoss []string

func (o responseLoss) applyResponse(c *wire.ResponseOptions) {
	if c.AllowLoss == nil {
		c.AllowLoss = o // shared, never written: the writer only reads it
		return
	}
	all := append(slices.Clone(c.AllowLoss), o...)
	slices.Sort(all)
	c.AllowLoss = slices.Compact(all)
}

// WithPatch applies a patch to the answer as it is read (ReadRaw, ReadRawResponse).
func WithPatch(p *patch.Patch) ReadOption { return patchOption{p} }

type patchOption struct{ p *patch.Patch }

func (o patchOption) applyRead(c readConfig) readConfig { c.patch = o.p; return c }

// WithMaxEvent bounds the size of one stream event ReadRaw and ReadStream read, as the stream's framing
// holds it (a server-sent event, an AWS event-stream message, a JSON object of a line-delimited or
// array stream; DefaultMaxEvent when not given): a larger event ends the stream with an error wrapping
// ErrEventTooLarge, its bytes never all held. A raw audio stream has no events: it is read in pieces of
// at most this many bytes. The reader's buffer starts small and grows to the largest event read so far,
// up to this bound. ReadEmbeddings reads a body's vector records as a stream's events and bounds each
// record's wire bytes the same way; the result-file reader bounds each record likewise. n <= 0 is
// DefaultMaxEvent: there is no unbounded read.
func WithMaxEvent(n int) ReadOption { return maxEvent(max(n, 0)) }

type maxEvent int

func (o maxEvent) applyRead(c readConfig) readConfig { c.maxEvent = int(o); return c }

// BufferPool lends stream readers their read buffers (WithBufferPool): Get returns a buffer of length n
// (its contents any), Put takes back one Get returned that its reader no longer uses. Both are called from
// the goroutines reading streams, several at once. A sync.Pool of buffers by size class serves.
type BufferPool = wire.BufferPool

// WithBufferPool has ReadRaw and NewRawStream take the buffer they read events into from p, and give it
// back to p when they give it up: at the end of input, at an error, at the dialect's terminal event or at
// Close (a buffer outgrown by a larger event goes back as soon as its bytes are copied to the larger
// one). The buffers patched events are built in come from p too (NewEventScanner's as well), and go back
// whenever the stream waits for its upstream (Next with no event buffered), at its end and at Close (or
// EventScanner.Release). A buffer given back is never read by the stream again: the events read from or
// built in it are no longer valid by then (an event is valid until the next Next). Without it each stream
// allocates its read buffer, and its build buffers come from the library's own pool.
func WithBufferPool(p BufferPool) ReadOption { return bufferPool{p} }

type bufferPool struct{ p BufferPool }

func (o bufferPool) applyRead(c readConfig) readConfig { c.pool = o.p; return c }

// WithSkipBadEvents has ReadRaw and NewRawStream go on past an event they cannot take (a usage object of
// the wrong type, a patch that fails on it, data that is not the JSON its dialect writes) instead of
// ending the stream with the error. report, where set, is called with each such event (its reason and
// its bytes as they came, valid during the call) and decides what becomes of it (SkippedEvent.Forward):
// dropped, or forwarded with Facts.Malformed set (patched where the patch applies to it, else as it came:
// the report's choice). RawStream.Skipped counts the events dropped. An event dropped or
// forwarded so leaves the stream as it was before it: its usage is not merged, its facts are not taken
// (Ended, Complete, Failed, UsageStatus), what the dialect's scanner keeps across events (announced
// items, grounding queries) is as it was, and no later event is taken for its shape.
//
// Without it (the default) an event whose data is not its dialect's JSON is forwarded patched with
// Facts.Malformed set, or dropped (counted) where the patch cannot be applied to it (WithForwardMalformed),
// and any other such error ends the stream and Err returns it.
//
// What is not one event's stays terminal: a read error, input cut inside an event (ErrTruncated), a
// framing that lost its sync (a binary frame whose length or checksum is wrong: the next frame cannot be
// found), and an event over WithMaxEvent (its bytes are never all held, to forward or to drop: the bound
// is the caller's limit on memory, and the stream ends with ErrEventTooLarge, as a stream ReadStream
// decodes does).
func WithSkipBadEvents(report func(*SkippedEvent)) ReadOption {
	return skipOption{report: report}
}

// WithForwardMalformed has ReadRaw, NewRawStream and NewEventScanner forward an event whose data is not
// its dialect's JSON as it came, unpatched, with Facts.Malformed set. Without it such an event is
// forwarded patched (the patch applied to what of it is JSON, so that a member the patch deletes is
// deleted there too), as it came where the patch changes nothing, and dropped where the patch cannot be
// applied to it (counted by RawStream.Skipped, and reported where WithSkipBadEvents gives a report). An
// unpatched forward can carry what the patch exists to remove (an upstream's cost, its provider): ask
// for it only where the patch removes nothing.
func WithForwardMalformed() ReadOption { return forwardMalformed{} }

// WithEOFTail has ReadRaw and NewRawStream take a server-sent events stream's last line, where the
// body ends cleanly (io.EOF) inside it, for the end of the event it is in: the event (data: [DONE], a
// usage chunk an upstream sends with no line end after it) is read and scanned as any other, its data
// its dialect's to tell well formed or not. Without it such an event is not one: the stream ends before
// it (ErrTruncated where it had not ended). A body whose read fails, or that the caller stops reading,
// gives no such event either way: only a clean end does. Other framings are not read otherwise.
func WithEOFTail() ReadOption { return eofTail{} }

type eofTail struct{}

func (eofTail) applyRead(c readConfig) readConfig { c.flags |= readEOFTail; return c }

type forwardMalformed struct{}

func (forwardMalformed) applyRead(c readConfig) readConfig { c.flags |= readRawMalformed; return c }

// WithKeyFacts has a stream read, of each event, Facts.Escaped and Facts.UsageKey (Facts.KeysKnown
// where read): whether its data, as it came, has an escape, and where not, a member named usage at any
// depth. A caller that would search each event for them itself (to leave an event with neither as it is)
// asks for them here, where an event of a shape remembered is read in its holes only. Without it they are
// not read (KeysKnown false).
func WithKeyFacts() ReadOption { return keyFacts{} }

type keyFacts struct{}

func (keyFacts) applyRead(c readConfig) readConfig { c.flags |= readKeys; return c }

// SkippedEvent is an event a stream could not take (WithSkipBadEvents), and what becomes of it.
type SkippedEvent struct {
	// Index is the event's place among the stream's wire events, from 0 (dropped ones counted).
	Index int
	// Err is why: the error scanning or patching it, naming the dialect; one wrapping ErrMalformedEvent
	// for data that is not the JSON the dialect writes.
	Err error
	// Event is the event as it came; its bytes are valid only during the call.
	Event RawEvent
	// Forward is what the stream does with the event: forward it with Facts.Malformed set (true), patched
	// where the patch applies to it and else as it came, or drop it (false). It starts as the stream does
	// without the option (true for a malformed event the patch applies to or changes nothing in, and for
	// any malformed event with WithForwardMalformed; false for any other); the report sets it to decide.
	Forward bool
}

type skipOption struct{ report func(*SkippedEvent) }

func (o skipOption) applyRead(c readConfig) readConfig {
	c.flags, c.skipReport = c.flags|readSkip, o.report
	return c
}

// fullScan has ReadRaw scan and patch every event in full, never taking an event of the shape of the
// one before it for what that one was: for tests checking that the shortcut changes nothing
// (apis.FullScan).
type fullScan struct{}

func (fullScan) applyRead(c readConfig) readConfig { c.flags |= readFullScan; return c }

// readOptions applies read options over the defaults.
func readOptions(opts []ReadOption) readConfig {
	c := readConfig{maxBody: DefaultMaxBody}
	for _, o := range opts {
		c = o.applyRead(c)
	}
	return c
}

// DefaultMaxBody is the largest body read whole without WithMaxBody: a caller's request (Inbound) or an
// upstream's answer or error (ReadResponse, ReadError, ReadRawResponse, ...).
const DefaultMaxBody = 32 << 20

// BodyOption is an option of both Inbound and the reading of answers.
type BodyOption interface {
	InboundOption
	ReadOption
}

// WithMaxBody bounds a body read whole: a caller's request larger than n is refused with status 413
// (Inbound); an upstream's answer larger than n is an error wrapping ErrBodyTooLarge, never read in part.
// Content-Length is checked before anything is allocated.
func WithMaxBody(n int64) BodyOption { return maxBody(n) }

type maxBody int64

func (o maxBody) applyInbound(c inboundConfig) inboundConfig { c.maxBody = int64(o); return c }
func (o maxBody) applyRead(c readConfig) readConfig          { c.maxBody = int64(o); return c }

// WithBody gives Inbound the request's body, read already by the caller (a body it admitted or spilled
// and holds): r.Body is not read. The bytes are the caller's and must not change while the Inbound, the
// request it decodes (a multipart file's data is a subslice of them), or any request encoded from that
// one is in use; they are bound by WithMaxBody as a read body is.
func WithBody(b []byte) InboundOption { return bodyOption(b) }

type bodyOption []byte

func (o bodyOption) applyInbound(c inboundConfig) inboundConfig {
	c.body, c.hasBody, c.at, c.atSize = o, true, nil, 0
	return c
}

// WithBodyAt gives Inbound the request's body as the size bytes of src from offset 0, a body the caller
// keeps outside memory (one it spilled to a file): r.Body is not read, and the body is not read whole to
// route or forward it. Its top level is scanned once, a 64 KB window at a time, for the model and the
// stream flag (and the session members SessionCandidates reads), every other value skipped as it streams
// by; BodyAt then gives the source, which patch.Patch.RequestAt forwards with only the spans a patch
// changes rewritten. Decode, Interpretations and ListQuery, which need the whole request, read it whole
// (one allocation of size bytes) when called. Only dialects whose routing facts are top-level members of
// a JSON body take it (Anthropic Messages, Chat Completions, Responses, ...); for another, Inbound fails
// with an error wrapping errors.ErrUnsupported. src must stay readable and unchanged while the Inbound,
// or any body patched from it, is in use; its ReadAt may be called concurrently (io.ReaderAt allows it).
// The size is bound by WithMaxBody as a read body is. The last of WithBody and WithBodyAt given holds.
func WithBodyAt(src io.ReaderAt, size int64) InboundOption { return bodyAtOption{src, size} }

type bodyAtOption struct {
	src  io.ReaderAt
	size int64
}

func (o bodyAtOption) applyInbound(c inboundConfig) inboundConfig {
	c.body, c.hasBody, c.at, c.atSize = nil, true, o.src, o.size
	return c
}

// WithAuth lists the ways a caller may authenticate, in the order Inbound.Credential picks in (the
// catalog's auth of the endpoints the gateway serves the dialect as: catalog.Site.AuthFor, or the
// gateway's own preference). Header, header_pair and query ways it names are also discovered by
// Credentials and removed by StripCredentials and Path (header names in any case); jwt_hs256 has bearer tokens that are HS256 JSON Web Tokens read
// as such. Without it the default order is used: aws_sigv4, volc_signature, the Authorization header
// with the scheme Key, bearer, x-api-key, x-goog-api-key, and the query parameters key and access_token.
func WithAuth(auths ...catalog.Auth) InboundOption {
	out := make(authOption, len(auths))
	for i, a := range auths {
		if a.Kind == "header" || a.Kind == "header_pair" {
			a.Name = http.CanonicalHeaderKey(a.Name)
			a.SecondName = http.CanonicalHeaderKey(a.SecondName)
		}
		out[i] = a
	}
	return out
}

type authOption []catalog.Auth

func (o authOption) applyInbound(c inboundConfig) inboundConfig {
	c.auths, c.authSet = o, true
	return c
}
