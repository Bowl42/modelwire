package dialect

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"sync"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// API is a dialect's endpoint as its users see it: it renders requests for an upstream and reads the
// answers (NewRequest, ReadResponse, ReadStream, ReadRaw, Meta), and it reads a caller's requests and
// writes the answers back (Inbound, EncodeResponse, NewStreamWriter, EncodeError, WriteMeta). It
// translates bytes and headers and never moves them: the caller owns the http.Client, the
// ResponseWriter, routing, retries and flushing.
//
// Every dialect package exports its API values (anthropic.Messages, chat.Completions, ...); there is no
// other way to make one. Req and Resp are the neutral request and response types of the endpoint's kind; E
// is the type of its stream events (NoEvent where the kind never streams). A method the dialect cannot
// serve returns an error wrapping errors.ErrUnsupported.
type API[Req, Resp, E any] struct {
	codec    wire.Endpoint[Req, Resp]
	streams  wire.Streams[E]
	jobs     wire.Jobs
	results  wire.Results
	cancels  wire.Cancels
	lists    wire.Lists
	contents wire.Contents
	bodies   wire.BodyPatcher
	patcher  wire.Patcher
	reframer wire.Reframer
	meta     wire.MetaReader
	images   wire.ImageBodies
	vectors  wire.EmbeddingBodies
	audio    wire.AudioBodies
	files    wire.ResultFiles[Resp]
	usage    wire.UsageDecoder
	info     *info

	routesOnce sync.Once
	routes     []*route
	headers    http.Header // RequestHeaders, made with routes
}

// info is what an API knows of its dialect that does not depend on its types.
type info struct {
	name       string
	requestID  string // canonical form; "" when the dialect documents none
	betaHeader string // canonical form
	sessions   wire.SessionPlaces
}

// NoEvent is the event type of the kinds of endpoints that never stream.
type NoEvent struct{}

// The kinds of endpoints, by their neutral types.
type (
	Chat         = API[neutral.Request, neutral.Response, neutral.Event]
	Images       = API[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent]
	ImagePrompts = API[neutral.ImageRequest, neutral.PromptRevision, NoEvent]
	Videos       = API[neutral.VideoRequest, neutral.VideoJob, NoEvent]
	TokenCounts  = API[neutral.CountTokensRequest, neutral.CountTokensResponse, NoEvent]
	Files        = API[neutral.FileRequest, neutral.FileResponse, NoEvent]
	Batches      = API[neutral.BatchRequest, neutral.BatchResponse, NoEvent]
	Models       = API[neutral.ModelsRequest, neutral.ModelList, NoEvent]
	// Speech synthesizes speech; Transcriptions transcribe (and translate) audio; Embeddings embed
	// inputs as vector records.
	Speech         = API[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent]
	Transcriptions = API[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent]
	Embeddings     = API[neutral.EmbeddingRequest, neutral.EmbeddingResponse, NoEvent]
)

func init() {
	wire.SetupAPI = func(a, c any, register bool) { a.(setup).setup(c, register) }
	wire.FullScan = fullScan{}
	wire.MemosHeld = memosHeld.Load
	wire.SetReapPause = func(f func()) { reapPause = f }
	wire.SetReapManual = reaper.setManual
	wire.Reap = reaper.reapNow
}

// setup is implemented by every API: it builds an API from its codec (wire.SetupAPI, for package
// internal/apis, which the dialect packages make their API values with).
type setup interface{ setup(c any, register bool) }

func (a *API[Req, Resp, E]) setup(x any, reg bool) {
	c := x.(wire.Endpoint[Req, Resp])
	a.codec, a.info = c, &info{name: c.Name()}
	if h := c.RequestIDHeader(); h != "" {
		a.info.requestID = http.CanonicalHeaderKey(h)
	}
	a.streams, _ = x.(wire.Streams[E])
	a.jobs, _ = x.(wire.Jobs)
	a.results, _ = x.(wire.Results)
	a.cancels, _ = x.(wire.Cancels)
	a.lists, _ = x.(wire.Lists)
	a.contents, _ = x.(wire.Contents)
	a.bodies, _ = x.(wire.BodyPatcher)
	a.patcher, _ = x.(wire.Patcher)
	a.reframer = reframerOf(a.patcher)
	a.meta, _ = x.(wire.MetaReader)
	a.images, _ = x.(wire.ImageBodies)
	a.vectors, _ = x.(wire.EmbeddingBodies)
	a.audio, _ = x.(wire.AudioBodies)
	a.files, _ = x.(wire.ResultFiles[Resp])
	a.usage, _ = x.(wire.UsageDecoder)
	if b, ok := x.(wire.BetaHeaders); ok {
		a.info.betaHeader = http.CanonicalHeaderKey(b.BetaHeader())
	}
	if s, ok := x.(wire.Sessions); ok {
		a.info.sessions = s.SessionPlaces()
	}
	if reg {
		register(a)
		wire.Register(a.info.name, x)
	}
}

// ReportsModel reports whether the dialect's answers name the model they are made by, as a fact of the
// dialect, not of one answer: where it is true, a nil Facts.Model (RawResponse.Model) means this event
// (answer) names none; where it is false, the dialect has no place for it.
func (a *API[Req, Resp, E]) ReportsModel() bool { return a.bodies != nil && a.bodies.ReportsModel() }

// Name is the catalog dialect name.
func (a *API[Req, Resp, E]) Name() string { return a.info.name }

// Streams reports whether the endpoint answers in a stream when asked to.
func (a *API[Req, Resp, E]) Streams() bool { return a.streams != nil }

// RequestIDHeader is the response header the dialect's API names a request's id in, canonical; empty
// where its publisher documents none.
func (a *API[Req, Resp, E]) RequestIDHeader() string { return a.info.requestID }

func unsupported(name, what string) error {
	return fmt.Errorf("%s: %s: %w", name, what, errors.ErrUnsupported)
}

// Meta reads what a response's headers say about the call: the request id in the dialect's header, the
// retry delay (Retry-After), and the rate limits and other facts its publisher documents. It allocates
// nothing when no rate-limit header is present.
func (a *API[Req, Resp, E]) Meta(h http.Header) neutral.Meta {
	var m neutral.Meta
	if a.info.requestID != "" {
		if v := h[a.info.requestID]; len(v) > 0 {
			m.RequestID = v[0]
		}
	}
	if len(h[wire.HeaderRetryAfter]) > 0 {
		m.RetryAfter = wire.RetryAfter(h)
	}
	if a.meta != nil {
		m = a.meta.ReadMeta(h, m)
	}
	return m
}

// WriteMeta writes, in the dialect's spelling, the request id (where the dialect names one) and the
// retry delay (Retry-After, in whole seconds rounded up) of meta into h. Rate limits are not written.
func (a *API[Req, Resp, E]) WriteMeta(h http.Header, meta neutral.Meta) {
	if a.info.requestID != "" && meta.RequestID != "" {
		h[a.info.requestID] = []string{meta.RequestID}
	}
	if meta.RetryAfter > 0 {
		h[wire.HeaderRetryAfter] = []string{strconv.FormatInt(int64(math.Ceil(meta.RetryAfter.Seconds())), 10)}
	}
}

// ---------------------------------------------------------------- registry

// Dialect is what every API is, whatever its types: what a gateway needs of a dialect before it knows
// the kind of endpoint (writing an error, reading response headers).
type Dialect interface {
	Name() string
	Meta(h http.Header) neutral.Meta
	WriteMeta(h http.Header, meta neutral.Meta)
	ResponseHeader(h http.Header, d StreamDescriptor)
	EncodeError(h http.Header, e *neutral.Error) (status int, body []byte)
	ReadError(resp *http.Response, opts ...ReadOption) *neutral.Error
	DecodeError(status int, h http.Header, body []byte) *neutral.Error
	RequestIDHeader() string
	// DecodeUsage reads a usage object recorded apart from its answer: a usage needs no kind of endpoint.
	DecodeUsage(raw []byte) (UsageReport, error)
	// Paths and Routes say where the dialect's operations are served, relative to its base URL;
	// RequestHeaders the headers every request it renders carries.
	Paths() []string
	Routes() []string
	RequestHeaders() http.Header
}

var (
	mu   sync.RWMutex
	apis = map[string]Dialect{}
)

func register(a Dialect) {
	mu.Lock()
	defer mu.Unlock()
	if _, ok := apis[a.Name()]; ok {
		panic("dialect: " + a.Name() + " registered twice")
	}
	apis[a.Name()] = a
}

// Lookup returns the API of a dialect as T (*Chat, *Images, ..., or Dialect): it fails when no API is
// registered under the name or it is not a T.
func Lookup[T any](name string) (T, error) {
	var zero T
	mu.RLock()
	a, ok := apis[name]
	mu.RUnlock()
	if !ok {
		return zero, fmt.Errorf("dialect %q is not registered", name)
	}
	x, ok := a.(T)
	if !ok {
		return zero, fmt.Errorf("dialect %q is not a %T", name, (*T)(nil))
	}
	return x, nil
}

// Names lists the registered dialects.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(apis))
	for n := range apis {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Auths lists, for a dialect, every way an endpoint of the catalog serving it authenticates
// (catalog.Site.AuthFor), each kind and name once, providers in key order: the list to give
// WithAuth.
func Auths(cat *catalog.Catalog, dialectName string) []catalog.Auth {
	var out []catalog.Auth
	seen := map[string]bool{}
	keys := make([]string, 0, len(cat.Providers))
	for k := range cat.Providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, s := range cat.Providers[k].Sites {
			for _, e := range s.Endpoints {
				serves := false
				for _, d := range e.Dialects {
					serves = serves || d == dialectName
				}
				if !serves {
					continue
				}
				for _, au := range s.AuthFor(e, dialectName) {
					key := au.Kind + "\x00" + http.CanonicalHeaderKey(au.Name)
					if !seen[key] {
						seen[key] = true
						out = append(out, au)
					}
				}
			}
		}
	}
	return out
}
