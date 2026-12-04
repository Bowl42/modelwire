// Package wire is the contract between package dialect and the codecs of this module: the types a
// codec renders and reads (Outbound, Inbound, Response, EncodeOptions, ResponseOptions), the interfaces it
// implements (Endpoint and those a codec adds where its API has them: Streams, Jobs, Patcher, ...), and
// the helpers codecs share (checking a request against a catalog model, thinking controls, kept error
// members, issues). Users never see it: package dialect wraps every codec in an API.
package wire

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Endpoint converts one dialect's requests and responses of one kind to and from the neutral form, in
// both directions, so it serves clients (encode requests, decode responses) and servers (decode
// requests, encode responses) alike. Streaming, job polling and content download are interfaces a
// codec adds where its API has them (Streams, Jobs, Contents).
type Endpoint[Req, Resp any] interface {
	// Name is the catalog dialect name (anthropic.messages, openai.images_generations, ...).
	Name() string

	// CheckRequest diagnoses a request for this dialect without encoding it, and changes nothing. It
	// reports to d, as issues of the dialect's scope, what the dialect's format has no place for
	// (Unrepresentable), requires and the request lacks (Required), or cannot read as one request
	// (Invalid), and the notes on how the request is translated; with d.Check, also what the catalog
	// model's facts (opt.Model) say against the request (CheckChat, CheckImage, ...). Package dialect
	// renders no request with an issue of the dialect's scope, so this is the one statement of the
	// dialect's rules: EncodeRequest relies on it. It allocates nothing for a request it finds nothing in,
	// beyond what translation notes need.
	CheckRequest(req *Req, opt EncodeOptions, d *Diagnosis)
	// EncodeRequest renders a request for the wire as it is: it never removes, clamps or fills anything,
	// and never changes req. A request CheckRequest reports a dialect issue of is not rendered (what the
	// encoding would make of it is unspecified). A model (the catalog entry, viewed for this dialect)
	// steers translation only: how the model expresses thinking, the headers a feature needs, a service
	// mode's fields. An error is a request the codec cannot render.
	EncodeRequest(req *Req, opt EncodeOptions) (*Outbound, error)
	// DecodeRequest reads a caller's request; what it decodes may alias w.Body (Inbound's ownership).
	DecodeRequest(w *Inbound) (*Req, error)
	// Peek reads what a proxy needs to route a request (model, stream) without decoding the rest; a
	// body that names model or stream twice is an error (Inbound reads requests with it).
	Peek(w *Inbound) (Peek, error)

	EncodeResponse(resp *Resp, opt ResponseOptions) (*Response, error)
	DecodeResponse(w *Response) (*Resp, error)

	ErrorCodec

	// RequestIDHeader is the response header the dialect's API names a request's id in (request-id,
	// x-request-id, x-amzn-RequestId); empty where its documentation names none.
	RequestIDHeader() string
}

// Codec is the endpoint of a model's chat or text generation API, with its stream (server-sent events,
// or AWS event-stream frames for Bedrock).
type Codec interface {
	Endpoint[neutral.Request, neutral.Response]
	Streams[neutral.Event]
}

// Streams is implemented by codecs whose API streams a kind of response as events.
type Streams[E any] interface {
	// NewEventDecoder reads a stream in the context of its request and response (StreamContext): a
	// codec whose framing or format depends on them reads them there, others ignore it.
	NewEventDecoder(r io.Reader, ctx StreamContext) EventDecoder[E]
	// NewEventEncoder writes a stream as d resolves it (its framing and format): the descriptor the
	// headers were written from.
	NewEventEncoder(w io.Writer, opt ResponseOptions, d StreamDescriptor) EventEncoder[E]
	// StreamContentType is the Content-Type of the stream the encoder writes for d (text/event-stream,
	// application/vnd.amazon.eventstream, application/json for events as one JSON array, the media type
	// of raw audio).
	StreamContentType(d StreamDescriptor) string
}

// Content types of streams.
const (
	ContentTypeSSE         = "text/event-stream"
	ContentTypeEventStream = "application/vnd.amazon.eventstream"
)

// EventDecoder yields a stream's events until io.EOF. io.EOF means the stream reached its dialect's
// terminal event (or an error event); input that ends before it makes Next return an error wrapping
// ErrTruncated and io.ErrUnexpectedEOF instead, after the events already decoded.
type EventDecoder[E any] interface {
	Next() (E, error)
	// Raw is the wire event that produced the event Next returned last; zero for events the decoder
	// made up (parts closed at the end of input).
	Raw() RawEvent
}

// EventEncoder writes a stream's events; Close ends the stream as the dialect requires.
type EventEncoder[E any] interface {
	Write(e E) error
	Close() error
}

// Jobs is implemented by codecs whose requests run as jobs the client polls (video, deferred images).
// A poll's response decodes with the codec's DecodeResponse.
type Jobs interface {
	// EncodePoll is the request that reads a job's state.
	EncodePoll(id string) *Outbound
	// DecodePoll reads the job id from a poll request; ok is false when w is not one.
	DecodePoll(w *Inbound) (id string, ok bool)
}

// Results is implemented by codecs whose poll answers only a job's state: once the poll says the job is
// done, its outputs (or the error it ended with) are read by one more request, whose answer decodes with
// the codec's DecodeResponse, an error status as its DecodeError (fal's queue: GET .../requests/{id}
// after GET .../requests/{id}/status says COMPLETED).
type Results interface {
	EncodeResult(id string) *Outbound
	// DecodeResult reads the job id from a result request; ok is false when w is not one.
	DecodeResult(w *Inbound) (id string, ok bool)
}

// Cancels is implemented by codecs whose API cancels a job that has not finished, or deletes a finished
// one, by its id. The answer says only what was done; Poll reads the job's state.
type Cancels interface {
	EncodeCancel(id string) *Outbound
	// DecodeCancel reads the job id from a cancel request; ok is false when w is not one.
	DecodeCancel(w *Inbound) (id string, ok bool)
	// DecodeCancelled reads the answer to a cancel that succeeded; ID stays empty where the answer names
	// no job.
	DecodeCancelled(w *Response) (*neutral.Cancellation, error)
	// EncodeCancelled renders the answer to a cancel that succeeded.
	EncodeCancelled(c *neutral.Cancellation) (*Response, error)
}

// Lists is implemented by codecs whose API lists the account's jobs of the codec's kind, a page at a
// time.
type Lists interface {
	EncodeList(q *neutral.JobQuery) *Outbound
	// DecodeList reads a list request; ok is false when w is not one.
	DecodeList(w *Inbound) (q *neutral.JobQuery, ok bool)
	DecodeJobs(w *Response) (*neutral.JobPage, error)
	EncodeJobs(p *neutral.JobPage) (*Response, error)
}

// Contents is implemented by codecs whose API serves a job's output itself (rather than by URLs in the
// job): the response body is the file.
type Contents interface {
	// EncodeContent is the request for output index of a job.
	EncodeContent(id string, index int) *Outbound
	// DecodeContent reads a content request; ok is false when w is not one.
	DecodeContent(w *Inbound) (id string, index int, ok bool)
}

// ErrorCodec reads and writes a dialect's error responses.
type ErrorCodec interface {
	// DecodeError reads an error response (status, headers and body) into a neutral error.
	DecodeError(w *Response) *neutral.Error
	EncodeError(e *neutral.Error) *Response
}

// ErrorDecoderTo is implemented by codecs that decode an error into one the caller gives
// (dialect.API.DecodeErrorTo): what DecodeError would return, all e held before given up.
type ErrorDecoderTo interface {
	DecodeErrorTo(e *neutral.Error, w *Response)
}

// Response is a response as it goes over HTTP: the status, the headers (some APIs tell an error's
// type or token counts there) and the body.
type Response struct {
	Status int
	// Headers holds Content-Type at least; keys are in canonical form (http.CanonicalHeaderKey).
	Headers http.Header
	Body    []byte
}

// Header names in canonical form, so that http.Header.Get finds them without allocating.
const (
	HeaderContentType = "Content-Type"
	HeaderAccept      = "Accept"
	HeaderRetryAfter  = "Retry-After"
	HeaderDate        = "Date"
)

// jsonType is the value of a JSON Content-Type, shared by the headers JSONHeader makes: its length and
// capacity are 1, so appending to it copies rather than writes into it.
var jsonType = []string{"application/json"}

// JSONHeader is a new header set holding Content-Type: application/json. The value slice is shared:
// replace it (Set) rather than write into it.
func JSONHeader() http.Header { return http.Header{HeaderContentType: jsonType[:1:1]} }

// JSONResponse is a 200 response with a JSON body.
func JSONResponse(body []byte) *Response {
	return &Response{Status: 200, Headers: JSONHeader(), Body: body}
}

// JSONError is an error response with a JSON body.
func JSONError(status int, body []byte) *Response {
	return &Response{Status: status, Headers: JSONHeader(), Body: body}
}

// HeaderList returns the members of a list header (anthropic-beta): every line split at commas, each
// trimmed, empty members left out.
func HeaderList(h http.Header, name string) []string {
	var out []string
	for _, line := range h.Values(name) {
		for _, x := range strings.Split(line, ",") {
			if x = strings.TrimSpace(x); x != "" {
				out = append(out, x)
			}
		}
	}
	return out
}

// hasMember reports whether a list header names a member.
func hasMember(h http.Header, name, member string) bool {
	for _, line := range h.Values(name) {
		for _, x := range strings.Split(line, ",") {
			if strings.TrimSpace(x) == member {
				return true
			}
		}
	}
	return false
}

// WithHeaders adds headers to a request; a header already set takes the value as one more member of its
// comma-separated list (anthropic-beta), unless it is a member already.
func WithHeaders(w *Outbound, hs []catalog.Header) *Outbound {
	for _, h := range hs {
		if w.Headers == nil {
			w.Headers = http.Header{}
		}
		name := http.CanonicalHeaderKey(h.Name)
		old := w.Headers.Get(name)
		switch {
		case old == "":
			w.Headers.Set(name, h.Value)
		case !hasMember(w.Headers, name, h.Value):
			w.Headers.Set(name, old+","+h.Value)
		}
	}
	return w
}

// Rejects reports whether the catalog says the model's API rejects a header value (rejected_headers): a
// header whose value is a comma-separated list (anthropic-beta) is rejected for each member it names.
func Rejects(m *catalog.Model, name, value string) bool {
	if m == nil {
		return false
	}
	for _, r := range m.RejectedHeaders {
		if strings.EqualFold(r.Name, name) && strings.EqualFold(strings.TrimSpace(r.Value), strings.TrimSpace(value)) {
			return true
		}
	}
	return false
}

// PeekerAt is implemented by codecs whose Peek reads only the top level of a JSON body (model, stream):
// they read it from a body the caller keeps outside memory too, through an io.ReaderAt of size bytes, a
// window at a time (dialect.WithBodyAt), with the same rules.
type PeekerAt interface {
	PeekAt(src io.ReaderAt, size int64) (Peek, error)
}

// Peek is what a request names for routing. Model may share memory with the request body, which must
// not change while it is used.
type Peek struct {
	Model  string
	Stream bool
	// Framing is the framing a streamed request asks for where the dialect lets the request choose among
	// several (OpenAI speech stream_format: raw or events); empty: the dialect's one stream framing.
	Framing neutral.StreamFraming
}

// EncodeOptions steer EncodeRequest.
type EncodeOptions struct {
	// Model is the catalog model as the target serves it (Model.For, Model.At), nil to encode without
	// catalog facts. It is usually the view for the codec's own dialect, but may be another dialect's view
	// of the same target where an endpoint takes this dialect's shape for it (a Bedrock offer viewed for
	// bedrock.anthropic_messages, encoded as anthropic.messages): facts about the model (what it reads,
	// its tools, thinking words, request fields, conditions, the field reasoning is replayed in) come from
	// the view; the wire shape, and the Extra fields the request carries, are the codec's (opt.For of its
	// name). API.NewRequest views a model given with WithModel for the codec's dialect, and layers the
	// model's overlay capabilities and WithCapabilities over the view.
	Model *catalog.Model
	// APIVersion is the API version to name where the dialect has versions (Anthropic's anthropic-version);
	// empty: the codec's default. Catalog conditions on api_version see it.
	APIVersion string
	// Account lists the settings of the calling account (catalog registry account_features:
	// zero_data_retention, customer_managed_keys, verified_organization); catalog conditions on account
	// see them.
	Account []string
	// Region is the data-residency region the request goes to (a catalog region name); empty: global.
	Region string
	// Site and Endpoint are the provider site and the endpoint (catalog keys) the request goes to;
	// catalog conditions on site and endpoint see them.
	Site, Endpoint string
	// StreamUsage asks a streamed request to report usage where the dialect makes it optional (Chat
	// Completions stream_options.include_usage). Nil: asked when the catalog model says the API takes the
	// field (request_fields), and never without a model. A request that sets the field itself (in Extra)
	// keeps its own value.
	StreamUsage *bool
	// Dialect is the dialect the request is encoded for when a codec renders its body through another
	// dialect's codec (minimax.chatcompletion_v2 through openai.chat_completions): thinking controls and
	// level aliases resolve under it. Empty: the encoding codec's own dialect.
	Dialect string
}

// For returns the dialect a codec named own encodes for: opt.Dialect, else own.
func (o EncodeOptions) For(own string) string {
	if o.Dialect != "" {
		return o.Dialect
	}
	return own
}

// As returns the options a codec named own hands to the codec it renders its body through: Dialect stays
// the outermost codec's.
func (o EncodeOptions) As(own string) EncodeOptions {
	if o.Dialect == "" {
		o.Dialect = own
	}
	return o
}

// NamespaceTools is implemented by chat codecs whose requests carry namespace tools (neutral.Tool.Tools)
// and whose tool calls and results name their namespace (OpenAI Responses). For any other chat codec,
// package dialect reports them: a request's namespaces as unrepresentable, flattened into tools of their
// own by the issue's action; a call's or result's namespace as lost.
type NamespaceTools interface{ NamespaceTools() }

// AutoSeconds is implemented by video codecs whose API lets the model choose the length
// (neutral.VideoRequest.AutoSeconds). For any other video codec, package dialect reports it as
// unrepresentable.
type AutoSeconds interface{ AutoSeconds() }

// ResponseOptions steer EncodeResponse and event encoders.
type ResponseOptions struct {
	// Model is the catalog model the response is served as, viewed for this dialect; with it the encoder
	// writes what the model's facts shape (the field an OpenAI-compatible API carries reasoning in). Nil:
	// only data that came from this dialect is written in its own form.
	Model *catalog.Model
	// ReasoningField is where a Chat Completions response carries reasoning, whatever the model says:
	// reasoning_content, reasoning, or reasoning_details (typed blocks, which keep signatures and
	// encrypted reasoning). Empty: the field the reasoning came in, else the model's (thinking.replay.field).
	ReasoningField string
	// Diag collects what the encoder could not write in its dialect (nil: nothing is kept): data only
	// another dialect takes (a signature, encrypted reasoning, another API's Extra), or a value the
	// dialect has no form for (a part type, a stop reason, a usage count), each an issue of Kind
	// Unrepresentable with a Code. Path names the response field (parts[2].signature, stop_reason,
	// usage.cache_write_tokens). Package dialect refuses what the caller did not allow (WithResponseLoss).
	Diag *Diagnosis
	// Created is when the answer was made, in Unix seconds, for a dialect whose answer says it (Chat
	// Completions' created) where the response does not carry its own: the caller's clock, never the
	// encoder's (encoding is deterministic). Zero: the field is left out.
	Created int64
	// AllowLoss are the codes of the losses the caller allows, sorted (package dialect keeps them so; the
	// others are refused).
	AllowLoss []string
	// ListLoss reports every loss and refuses none: for what lists what a dialect loses (the module's
	// cross-dialect tests), never set by package dialect.
	ListLoss bool
	// TranscriptRevisions is how a transcription stream encoder of an append-only dialect treats text the
	// upstream may revise (HoldUntilStable, the zero value, or Speculative).
	TranscriptRevisions TranscriptPolicy
	// MaxHeldBytes and MaxOpenSegments cap what such an encoder holds back (0: DefaultMaxHeldBytes,
	// DefaultMaxOpenSegments).
	MaxHeldBytes, MaxOpenSegments int
}

// Lost reports, to Diag, something the encoder could not write: an issue of Kind Unrepresentable named
// by code.
func (o ResponseOptions) Lost(code, path, format string, a ...any) {
	o.Diag.Add(Issue{Code: code, Kind: Unrepresentable, Scope: ScopeDialect, Path: path, Message: fmt.Sprintf(format, a...)})
}

// LostAll reports, to Diag, the issues a codec's check of content found (the rules a request's check
// applies to the same content, applied to a response): as losses, without the actions that would change
// a request.
func (o ResponseOptions) LostAll(d *Diagnosis) {
	if o.Diag == nil || d == nil {
		return
	}
	for _, i := range d.Issues {
		i.Actions = nil
		o.Diag.Add(i)
	}
}

// ErrTruncated is wrapped by the error a stream decoder returns when its input ends before the
// dialect's terminal marker (a connection cut mid-stream).
var ErrTruncated = errors.New("stream truncated")

// Truncated is the error a decoder of a dialect returns when its input ended before the terminal marker
// named by missing; it wraps ErrTruncated and io.ErrUnexpectedEOF.
func Truncated(dialect, missing string) error {
	return fmt.Errorf("%s: %w before %s: %w", dialect, ErrTruncated, missing, io.ErrUnexpectedEOF)
}

// ErrEventTooLarge is wrapped by the error a stream reader returns for an event larger than its maximum
// (WithMaxEvent; DefaultMaxEvent when not given).
var ErrEventTooLarge = errors.New("stream event too large")

// ErrMalformedEvent is wrapped by the error of a stream event that is not one its dialect sends: its
// data is not the JSON the dialect writes (a scanner reports it so, or its JSON reading fails).
var ErrMalformedEvent = errors.New("not an event of the dialect")

// ErrMalformedBody is wrapped by the error of a body read as it arrives (ImageBodyReader) that is not
// one its dialect sends: not JSON by its grammar (a control character or a bad escape in a string, a
// value cut by another), an image's base64 not base64, or the rest not what the dialect's decoder reads.
// A read error of the body's reader is not wrapped so; a body cut short is io.ErrUnexpectedEOF.
var ErrMalformedBody = errors.New("not a body of the dialect")

// DefaultMaxEvent is the largest stream event a reader accepts when not told otherwise: Amazon's
// event-stream messages carry at most 16 MB, and no server-sent event of the APIs read here is larger.
const DefaultMaxEvent = 16 << 20

// RawEvent is one stream event as it came on the wire: the server-sent event's name and data, or for
// an AWS event stream the event type and payload (an InvokeModelWithResponseStream chunk: the decoded
// bytes it carries). A reader's events are valid until its next call.
type RawEvent struct {
	Name string
	// Data is the event's data (an AWS event-stream chunk: the bytes it carries); a subslice of Frame where
	// the frame carries it as it is (a server-sent event with one data line, a ConverseStream event).
	Data []byte
	// Frame is the event's complete wire bytes as they are to be written (the server-sent event's lines
	// with the blank line that ends it, or the AWS event-stream message); a writer writes Frame as it is.
	// Nil: the writer frames Name, ID and Data.
	Frame []byte
	// ID is a server-sent event's id field, where it has one.
	ID []byte
	// Comment marks a server-sent-event comment line (a heartbeat); Data is its text.
	Comment bool
}

// Named is any codec: it has a dialect name.
type Named interface{ Name() string }
