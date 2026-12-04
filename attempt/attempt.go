// Package attempt sends one request to one target, reads its answer, and records what happened: the
// outcome, a classification of any failure with what it rests on, the times, the usage, the upstream's
// request id and model, and what the request patch changed (Record).
//
// It records facts and decides nothing: whether to send again, switch targets, mark a line unhealthy,
// bill or deliver is the caller's. It sends with the caller's http.Client (refusing redirects unless
// Target.Redirects says otherwise) and reads with the dialect's raw readers (dialect.RawStream,
// dialect.RawResponse), so that what is forwarded is the upstream's bytes, patched.
//
// A stream's usage as it goes is its reader's: after each Next, Stream().Usage() and UsageStatus() are
// the usage up to that event, and Stream().Facts() what the event itself carries (RawUsage, FinalUsage,
// UsageErr); Record.Usage is the last of them, set when the attempt ends.
//
//	a := attempt.Send(ctx, target, req, attempt.Limits{FirstContent: 2 * time.Minute, Idle: time.Minute})
//	defer a.Close()
//	rw := chat.Completions.NewRawWriter(w) // the dialect's writer of raw events
//	for a.Next() {
//		raw := a.Stream()
//		rw.Write(raw.Event()) // and flush where !raw.Ready()
//	}
//	rec := a.Close() // Outcome, Class, Usage, ...
package attempt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
	"github.com/Bowl42/modelwire/upstream"
)

// API is a dialect's API, whatever its types: every dialect API value (anthropic.Messages,
// chat.Completions, ...) is one. Send finds it by the target's dialect name; the dialect's package must
// be linked in (imported, or dialect/all).
type API interface {
	dialect.Dialect
	patch.Bodies
	CheckForward(stream bool, opts ...dialect.ReadOption) error
	IsStream(h http.Header) bool
	ReadRawTo(s *dialect.RawStream, resp *http.Response, opts ...dialect.ReadOption)
	ReadRawResponseTo(r *dialect.RawResponse, resp *http.Response, opts ...dialect.ReadOption) error
	ReadErrorTo(e *neutral.Error, buf []byte, resp *http.Response, max int64) []byte
}

// Target is where an attempt goes.
type Target struct {
	// Client sends the request; nil is http.DefaultClient. It is not changed: the attempt sends with a
	// shallow copy that refuses redirects (its Transport, and so its connections, shared), or with it as
	// it is where Redirects is ClientRedirects.
	Client *http.Client
	// Dialect is the upstream's dialect there: its name, base URL and headers (upstream.Resolve).
	Dialect *upstream.Dialect
	// Signer signs the request (upstream.Dialect.Signer); nil sends it unsigned.
	Signer auth.Signer
	// Header is the caller's headers for a request given as bytes (the client's own, forwarded); they
	// win over the dialect's headers of the same name (upstream.Dialect.Headers and CallerHeaders), which
	// fill in the rest. Not forwarded: the headers of the connection (hop-by-hop headers and those
	// Connection names, Host, Content-Length, Content-Encoding: the body sent is the one given, as it is;
	// Accept-Encoding, which the transport negotiates so that the answer is read decoded) and the
	// caller's credentials (Authorization, Cookie, X-Api-Key, Api-Key, X-Goog-Api-Key, and AWS
	// signature headers): the Signer signs for the upstream. A request given as an *http.Request
	// carries its own.
	Header http.Header
	// RequestIDHeaders are the response headers read, in order, for the request id where the dialect's
	// own header (dialect.API.Meta) has none: those of the router or relay in front of the upstream. Nil
	// is RouterRequestIDHeaders; an empty list reads none.
	RequestIDHeaders []string
	// OK says which statuses are an answer to read; the others are an HTTPError, their body read as an
	// error's. Nil is every 2xx.
	OK func(status int) bool
	// Redirects says what a redirect does: refused by default (RefuseRedirects), the redirect then
	// being the attempt's answer; or followed as Client's CheckRedirect says (ClientRedirects).
	Redirects RedirectPolicy
}

// RedirectPolicy says what an attempt does with a redirect (Target.Redirects).
type RedirectPolicy uint8

const (
	// RefuseRedirects: a 301, 302, 303, 307 or 308 is not followed, and ends the attempt as a
	// RequestError (Class redirect_refused): a request forwarded with credentials goes nowhere else.
	RefuseRedirects RedirectPolicy = iota
	// ClientRedirects: the Client follows redirects as its CheckRedirect says (http.Client's default:
	// up to ten); a redirect it does not follow is answered as Target.OK says of its status, and one its
	// CheckRedirect refuses with an error ends the attempt as a RequestError (Class redirect_refused,
	// Cause that error). Note that http.Client drops only Authorization, WWW-Authenticate and Cookie
	// headers on a redirect to another host: the dialect's other credential headers (X-Api-Key,
	// X-Goog-Api-Key, ...) go with the request wherever the redirect leads.
	ClientRedirects
)

// RouterRequestIDHeaders are the request-id headers of routers and relays that speak other publishers'
// dialects: OpenRouter's X-Generation-Id (https://openrouter.ai/docs/api_reference/streaming: "The
// generation ID is returned in the X-Generation-Id response header for all endpoints") and new-api's
// and one-api's X-Oneapi-Request-Id (github.com/QuantumNous/new-api common/constants.go and
// middleware/request-id.go; github.com/songquanpeng/one-api common/helper/key.go and
// middleware/request-id.go), checked 2026-11-27.
func RouterRequestIDHeaders() []string { return slices.Clone(routerRequestIDs) }

var routerRequestIDs = []string{"X-Generation-Id", "X-Oneapi-Request-Id"}

// Request is what an attempt sends: an *http.Request made by the dialect (dialect.API.NewRequest), one
// the caller builds within the attempt's limits (Build), or a body as bytes (a client's request forwarded
// in its own dialect), with the patch applied to it.
type Request struct {
	// HTTP is a request the dialect made; the attempt sends a copy of it with its own context, signed.
	// Patch must be nil with it.
	HTTP *http.Request
	// Build makes the request where the caller makes it itself (preparing the body, its own headers,
	// signing): Send calls it once, after the limits started, so that the time it takes counts against
	// them, and sends what it returns as it is, no header, body or signature of the attempt's added
	// (Target.Signer must be nil). It is given the attempt's context: the request is to be made with it
	// (http.NewRequestWithContext), for the limits to cancel it. Its error ends the attempt in
	// PhaseBuild, kept as the Cause: a RequestError of the caller's (Local), unless a limit ran out or
	// the caller's context ended meanwhile. HTTP, Body, BodyAt and Patch must be unset with it.
	Build func(ctx context.Context) (*http.Request, error)

	// Method (POST where empty) and Path, relative to the dialect's base URL (query included), of a
	// request given as bytes; ContentType is its body's (the caller's Content-Type header where empty,
	// else application/json).
	Method, Path, ContentType string
	// Body is the body; or BodyAt, its Size bytes from offset 0, a body the caller keeps elsewhere (read
	// while the request is sent, and again where the transport retries it).
	Body   []byte
	BodyAt io.ReaderAt
	Size   int64
	// Patch is applied to the body before it is sent (patch.Patch.Request); what it changed is
	// Record.Changes().
	Patch *patch.Patch

	// Stream reads the answer as a stream (the caller asked for one); else as a whole answer. ReadAs
	// may decide by the answer instead.
	Stream bool
	ReadAs ReadMode
	// StreamOpts and WholeOpts, where not nil, are the read options of an answer read as a stream and
	// of one read whole, in place of Send's: for a caller whose options differ by how the answer is read
	// (WithLargeEvents for a whole answer only), where ReadAs reads it otherwise than asked. Send's
	// options remain those of an error status's body.
	StreamOpts, WholeOpts []dialect.ReadOption
	// OnStart, where set, is called once, on Send's goroutine, as soon as the attempt's context is made and
	// its limits started, before the request is built (Build) or sent: with the cancel of the attempt's
	// context, for a caller whose own deadline runs from the start (its first content late). cancel may
	// be called from any goroutine, at any time, any number of times: the attempt ends at its next step
	// (the build, the send, a read), aborted, its Cause the cause given (context.Canceled where nil),
	// unless a limit ran out first or the caller's context ended; called once the attempt is over, even
	// released (Release) and used again, it cancels only the context of the attempt it was given for,
	// over: it does nothing. A caller's timer that calls it need not be stopped first. Where Build panics,
	// Send panics on: cancel still does nothing harmful.
	OnStart func(cancel context.CancelCauseFunc)
	// OnHeaders, where set, is called once the final response's headers came (after any redirect
	// followed), before any of its body is read, on Send's goroutine: an error status's and a refused
	// redirect's alike (not one the client could not take as a response: a 3xx whose Location does not
	// parse is a connect_error, with no response). It observes: the header is the response's own, not to be changed, and nothing it
	// does changes the attempt.
	OnHeaders func(ResponseInfo)
}

// readOpts are the read options of an answer read as a stream or whole (Request.StreamOpts, WholeOpts).
func (r *Request) readOpts(stream bool, opts []dialect.ReadOption) []dialect.ReadOption {
	switch {
	case stream && r.StreamOpts != nil:
		return r.StreamOpts
	case !stream && r.WholeOpts != nil:
		return r.WholeOpts
	}
	return opts
}

// ReadMode says how an attempt decides to read its answer as a stream or whole (Request.ReadAs).
type ReadMode uint8

const (
	// ReadAsAsked reads it as Request.Stream says.
	ReadAsAsked ReadMode = iota
	// ReadByContentType reads it as the answer's Content-Type says, whatever Request.Stream asked: a
	// stream where it is the framing of the dialect's streams (dialect.API.IsStream: text/event-stream,
	// or application/vnd.amazon.eventstream for Bedrock's), else whole (an upstream that ignored the
	// stream flag). A stream framed as one JSON array (Gemini's streamGenerateContent without alt=sse) is
	// application/json, and so read whole: ask for server-sent events. Record.Streamed tells which.
	ReadByContentType
	// ReadWholeByContentType reads a stream asked for as a stream, whatever the Content-Type (an answer
	// that is not one fails as a stream that is not), and a whole answer asked for as ReadByContentType
	// does: as a stream where the upstream streamed it anyway.
	ReadWholeByContentType
)

// Limits bound an attempt's waits; zero is no bound. Each runs apart from the others, and those from
// the start run from Send's call: building (Request.Build), patching and signing the request are within
// them. FirstContent,
// Think and Idle count only the attempt's own waits unless HeldCounts: they stand still while the
// caller holds an event (between Next returning it and the next call to Next), so a slow client is not
// counted against the upstream.
//
// A limit runs out by cancelling the attempt's requests; one that runs out at the very moment it is met
// still ends the attempt, and the times then show both.
type Limits struct {
	// FirstByte runs from the start to the response headers (connecting, TLS, sending the body, the
	// upstream's queue).
	FirstByte time.Duration
	// FirstEvent runs from the start to a stream's first event, a heartbeat included; an answer read
	// whole, or an error status, stops it at its headers (unless KeepFirst).
	FirstEvent time.Duration
	// Whole runs from the start to a whole answer read in full, never renewed (Idle renewing on the
	// body's bytes does not lengthen it): the total of an answer read whole. A stream's headers stop it,
	// as do an error status's (unless KeepFirst).
	Whole time.Duration
	// KeepFirst keeps FirstEvent and Whole past the headers, whatever the answer turns out to be: each
	// runs until a stream's first event, or until a body read whole (an answer's, an error status's) is
	// read in full. A caller that bounds the start of an attempt by what it asked for sets the one limit
	// of its request (FirstEvent for a stream, Whole for a whole answer), which then bounds whichever
	// answer comes, read as the response says (Request.ReadAs), from the same start.
	KeepFirst bool
	// FirstContent runs from the start to the first content: a stream's first content event (see
	// ContentArgs), a whole answer's body read in full. It may run out before the headers come;
	// heartbeats do not count. An error status's headers stop it.
	FirstContent time.Duration
	// Idle runs between a stream's events (IdleOn says which count), from the headers (from the first
	// event with IdleFromFirstEvent); for a whole answer or an error status's body, between the reads of
	// the body that bring bytes (none with StreamIdleOnly).
	Idle   time.Duration
	IdleOn IdleBasis
	// IdleFromFirstEvent starts a stream's Think (or Idle) at its first event, not at its headers: until
	// that event the limits from the start alone bound it (FirstEvent, FirstContent).
	IdleFromFirstEvent bool
	// StreamIdleOnly keeps Idle and Think to streams: a body read whole, an answer's or an error
	// status's, is bounded by the limits from the start alone (Whole, or FirstEvent with KeepFirst).
	// Without KeepFirst an error status's headers stop those, and its body is then bounded by the
	// caller's context only.
	StreamIdleOnly bool
	// Think is a stream's idle limit before its answer starts, Idle the one after (zero: Idle
	// throughout). The answer starts at the first event with Facts.Answer, or, with ManualAnswer, only
	// where the caller says (Attempt.Answered); either way once, never back.
	Think        time.Duration
	ManualAnswer bool
	// HeldCounts counts the time the caller holds an event against FirstContent, Think and Idle, as
	// against the others: the clocks never stand still.
	HeldCounts bool
	// Clock is the attempt's time: the record's times and the limits' timers. Nil is the time package's.
	Clock Clock
	// ContentArgs makes a tool call content only once its arguments begin (its name alone is not), for
	// FirstContent and IdleOn Content. Record.Visible counts the name all the same.
	ContentArgs bool
	// FinishBuffered has a stream whose caller's context ended (the caller's, not a limit's) go on
	// yielding the events already read whole into its buffer, their usage and terminal event counted as
	// ever, and end where the next would need the body read: the body is not read again once the context
	// ended, whether the next event is incomplete in the buffer or a bad one skipped leaves the buffer
	// short. The stream then ends aborted, the context's cause its Cause, with the usage, Terminal and
	// error event the buffer held; or completed, where the buffer held its end (its terminal event, or
	// a clean end of the body). Either way it is not drained. Without it the stream ends at the next Next.
	FinishBuffered bool
	// DrainBytes and DrainWait, both set, have a stream that completed read what is left of its body
	// after its terminal event, up to DrainBytes bytes (as the transport gives them: decoded where it
	// decompressed the body) and for DrainWait at most (on Clock), before the
	// attempt closes the body and ends its context: so that the connection can be reused, and what wraps
	// the transport sees the body whole. What is read so is discarded: no event, usage or record of it.
	// Its end (the body's end, a limit reached, a read failing, the caller's context ending) changes
	// nothing of the record, which is final, its End the terminal event's read. A stream that did not
	// complete (an error event, a failure, closed before its terminal event) is not drained.
	DrainBytes int64
	DrainWait  time.Duration
	// MaxErrorBody is how much of an error response's body is read (16 KiB where zero); a longer one is
	// kept as its head, Error.RawTruncated set.
	MaxErrorBody int64
}

// Clock is a source of time and timers (Limits.Clock), for a caller that keeps its own (a test's). Now is
// called from its timers' functions too, and must not run behind them: a timer set for d runs where Now
// has moved d on (the time package's monotonic reading does), else the limit it is for does not run out.
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a Clock's timer, as time.Timer's Stop and Reset.
type Timer interface {
	Stop() bool
	Reset(d time.Duration) bool
}

// realClock is the time package's.
type realClock struct{}

func (realClock) Now() time.Time                            { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }

// IdleBasis is what renews Limits.Idle.
type IdleBasis uint8

const (
	// AnyEvent: every event, heartbeats too.
	AnyEvent IdleBasis = iota
	// Content: only content events (dialect.Facts.Visible, narrowed by ContentArgs): an upstream that
	// only keeps the connection alive runs out.
	Content
)

const defaultMaxErrorBody = 16 << 10

// The causes of the attempt's own endings (Record.Cause).
var (
	ErrFirstByteTimeout    = errors.New("attempt: no response headers within the first-byte limit")
	ErrFirstEventTimeout   = errors.New("attempt: no event within the first-event limit")
	ErrWholeTimeout        = errors.New("attempt: the answer not read whole within its limit")
	ErrFirstContentTimeout = errors.New("attempt: no content within the first-content limit")
	ErrIdleTimeout         = errors.New("attempt: idle past the limit")
	// ErrClosed: the caller closed a stream before its end.
	ErrClosed = errors.New("attempt: closed before the answer's end")
	// errDrained cancels a completed stream's drain at Limits.DrainWait.
	errDrained = errors.New("attempt: drained long enough")
	// errDone cancels an attempt's context once it is over.
	errDone = errors.New("attempt: over")
)

// Attempt is one request sent and its answer being read.
type Attempt struct {
	state
	// rawS, wholeS and modelBuf are raw, whole and Record.Model's room, kept here: an attempt allocates
	// them with itself, and one released (Release) has them again, with the reader and buffers they hold
	rawS     dialect.RawStream
	wholeS   dialect.RawResponse
	modelBuf [64]byte
	// errBuf is the buffer an error status's body was read into (Record.Error.Raw), read into again;
	// errS, the error it was decoded into (Record.Error)
	errBuf []byte
	errS   neutral.Error
}

// state is what an attempt is of one request: all of it made anew for each (reset).
type state struct {
	rec    Record
	lim    Limits
	parent context.Context
	ctx    context.Context
	cancel context.CancelCauseFunc
	clk    Clock
	// the limits' clocks (in clocks), nil where the limit is zero or done with
	firstByte, firstContent, idle, firstEvent, wholeLimit *clock
	clocks                                                [nClocks]clock
	// timer is the one timer of all the clocks, made with the first; armed is what it is set for (the
	// earliest clock's due, in ns from base, and its index + 1, packed: armedAt), 0 for nothing, read
	// by the timer's goroutine
	timer Timer
	armed atomic.Uint64
	base  time.Time
	// resp and bodyW are Record.Response and body, kept here: an attempt allocates them with itself
	resp  ResponseInfo
	bodyW watched
	// fired: the timer ran out at least once (its function may still run); sourced: the request's body
	// was read from the caller's BodyAt, which the transport may read after the attempt (sourceAt): either
	// way the attempt is not released for another. released: Release was called
	fired, sourced, released bool
	answered                 bool // the answer has started (Think done)
	body                     *watched
	raw                      *dialect.RawStream
	whole                    *dialect.RawResponse
	failed                   *neutral.Error // a stream's error event
	terminal                 bool           // the stream's last event was its terminal one
	over                     bool
	phase                    Phase
	// sourceErr is the first error of the caller's body source (BodyAt, an *http.Request's body), read
	// by the transport's goroutines too
	sourceErr atomic.Pointer[error]
}

// Send sends the request to the target and reads the answer's start: a whole answer in full, a stream
// up to its headers (Next reads its events). It returns no error: whatever happened is the Record's.
// opts are the dialect's read options (WithPatch for the answer, WithMaxEvent, WithMaxBody,
// WithLargeEvents, ...). Close the attempt when done with it.
func Send(ctx context.Context, t Target, r Request, l Limits, opts ...dialect.ReadOption) *Attempt {
	a := attempts.Get().(*Attempt)
	a.reset(l, ctx)
	a.rec.Start = a.clk.Now()
	a.base = a.rec.Start
	a.ctx, a.cancel = context.WithCancelCause(ctx)
	a.firstByte = a.clock(l.FirstByte, clockFirstByte)
	a.firstContent = a.clock(l.FirstContent, clockFirstContent)
	a.firstEvent = a.clock(l.FirstEvent, clockFirstEvent)
	a.wholeLimit = a.clock(l.Whole, clockWhole)
	if r.OnStart != nil {
		r.OnStart(a.cancel)
	}
	api, req, err := a.request(t, r, opts)
	if err != nil {
		if le, ok := err.(*localError); ok {
			a.end(RequestError, local, le.err)
			a.rec.Local = true
			return a
		}
		a.endInterrupted(err, RequestError, notBuilt) // a limit may have run out while it was built
		return a
	}
	if a.ctx.Err() != nil {
		a.endInterrupted(context.Cause(a.ctx), RequestError, notBuilt)
		return a
	}
	a.phase = PhaseSend
	resp, err := client(t.Client, t.Redirects).Do(req)
	a.stopClock(&a.firstByte)
	if e := a.sourceErr.Load(); e != nil && err != nil && resp == nil && a.ctx.Err() == nil && errors.Is(err, *e) {
		// the send failed reading the caller's body source
		a.end(ConnectError, local, *e)
		a.rec.Local = true
		return a
	}
	if err != nil && resp != nil {
		// a redirect the client's CheckRedirect refused: the response came, its body closed
		a.rec.Headers = a.clk.Now()
		a.rec.Status = resp.StatusCode
		a.resp = ResponseInfo{Status: resp.StatusCode, Header: resp.Header, ContentLength: resp.ContentLength}
		a.rec.Response = &a.resp
		if r.OnHeaders != nil {
			r.OnHeaders(*a.rec.Response)
		}
		a.end(RequestError, redirected, err)
		return a
	}
	if err != nil {
		a.endInterrupted(err, ConnectError, network)
		return a
	}
	a.phase = PhaseRead
	a.rec.Headers = a.clk.Now()
	a.rec.Status = resp.StatusCode
	a.resp = ResponseInfo{Status: resp.StatusCode, Header: resp.Header, ContentLength: resp.ContentLength}
	a.rec.Response = &a.resp
	if r.OnHeaders != nil {
		r.OnHeaders(*a.rec.Response)
	}
	a.rec.Meta = api.Meta(resp.Header)
	if a.rec.Meta.RequestID == "" {
		hs := t.RequestIDHeaders
		if hs == nil {
			hs = routerRequestIDs
		}
		for _, h := range hs {
			if a.rec.Meta.RequestID = resp.Header.Get(h); a.rec.Meta.RequestID != "" {
				break
			}
		}
	}
	a.bodyW = watched{r: resp.Body}
	a.body = &a.bodyW
	resp.Body = a.body
	ok := t.OK
	if ok == nil {
		ok = is2xx
	}
	switch s := resp.StatusCode; {
	case t.Redirects == RefuseRedirects && (s == 301 || s == 302 || s == 303 || s == 307 || s == 308):
		resp.Body.Close()
		a.end(RequestError, redirected, nil)
	case !ok(s):
		a.stopClock(&a.firstContent)
		if !l.KeepFirst {
			a.stopClock(&a.firstEvent)
			a.stopClock(&a.wholeLimit)
		}
		a.watchBody()
		max := l.MaxErrorBody
		if max <= 0 {
			max = defaultMaxErrorBody
		}
		e := &a.errS
		a.errBuf = api.ReadErrorTo(e, a.errBuf, resp, max)
		if e.Meta.RequestID == "" {
			e.Meta.RequestID = a.rec.Meta.RequestID
		}
		a.rec.Error = e
		if a.body.err != nil {
			a.endInterrupted(a.body.err, HTTPError, Classify(e))
			return a
		}
		a.end(HTTPError, Classify(e), nil)
	default:
		stream := r.Stream
		if r.ReadAs == ReadByContentType || r.ReadAs == ReadWholeByContentType && !r.Stream {
			stream = api.IsStream(resp.Header)
			if stream != r.Stream {
				if err := api.CheckForward(stream, r.readOpts(stream, opts)...); err != nil {
					resp.Body.Close()
					a.end(BadResponse, badAnswer, err)
					return a
				}
			}
		}
		a.rec.Streamed = stream
		opts := r.readOpts(stream, opts)
		if stream {
			if !l.KeepFirst {
				a.stopClock(&a.wholeLimit)
			}
			if !l.IdleFromFirstEvent {
				a.startIdle()
			}
			a.raw = &a.rawS
			if !a.raw.Reusable() {
				a.raw = new(dialect.RawStream) // the one kept is not to be read into yet
			}
			api.ReadRawTo(a.raw, resp, opts...)
			a.hold() // until Next
		} else {
			if !l.KeepFirst {
				a.stopClock(&a.firstEvent)
			}
			a.watchBody()
			a.readWhole(api, resp, opts)
		}
	}
	return a
}

func is2xx(s int) bool { return s >= 200 && s <= 299 }

// startIdle starts a stream's idle limit: Think until the answer starts where there is one, else Idle.
func (a *Attempt) startIdle() {
	d := a.lim.Idle
	if a.lim.Think > 0 && !a.answered {
		d = a.lim.Think
	}
	a.idle = a.clock(d, clockIdle)
}

// watchBody runs the idle limit over the reads of a body read whole (none with StreamIdleOnly).
func (a *Attempt) watchBody() {
	if a.lim.StreamIdleOnly {
		return
	}
	if a.idle = a.clock(a.lim.Idle, clockIdle); a.idle != nil {
		a.body.idle = a.idle
	}
}

// request makes the request to send: the dialect's API, the body patched, the headers, the signature.
func (a *Attempt) request(t Target, r Request, opts []dialect.ReadOption) (API, *http.Request, error) {
	if t.Dialect == nil {
		return nil, nil, errors.New("attempt: the target has no dialect")
	}
	api, err := dialect.Lookup[API](t.Dialect.Name)
	if err != nil {
		return nil, nil, err
	}
	if err := api.CheckForward(r.Stream, r.readOpts(r.Stream, opts)...); err != nil {
		return nil, nil, err
	}
	var req *http.Request
	if r.Build != nil {
		req, err = a.build(t, r)
		return api, req, err
	}
	if r.HTTP != nil {
		if r.Patch != nil {
			return nil, nil, errors.New("attempt: a patch applies to a body given as bytes, not to an *http.Request")
		}
		req = r.HTTP.Clone(a.ctx)
	} else if req, err = a.fromBytes(api, t, r); err != nil {
		return nil, nil, err
	}
	if t.Signer != nil {
		a.phase = PhaseSign
		if err := t.Signer.Sign(req); err != nil {
			if a.ctx.Err() != nil {
				return nil, nil, err // the attempt's time ran out, or the caller's context ended
			}
			return nil, nil, &localError{err}
		}
	}
	return api, req, nil
}

// build makes the request with the caller's Build, as it is.
func (a *Attempt) build(t Target, r Request) (*http.Request, error) {
	if r.HTTP != nil || r.Body != nil || r.BodyAt != nil || r.Patch != nil || t.Signer != nil {
		return nil, errors.New("attempt: a request the caller builds is sent as built: no HTTP, Body, BodyAt, Patch or Signer with it")
	}
	req, err := r.Build(a.ctx)
	if err == nil && req == nil {
		err = errors.New("attempt: Build made no request")
	}
	if err != nil {
		if a.ctx.Err() != nil {
			return nil, err // the attempt's time ran out, or the caller's context ended
		}
		return nil, &localError{err}
	}
	return req, nil
}

// fromBytes makes the request of a body given as bytes, patched.
func (a *Attempt) fromBytes(api API, t Target, r Request) (*http.Request, error) {
	ct := r.ContentType
	if ct == "" {
		ct = t.Header.Get("Content-Type")
	}
	if ct == "" {
		ct = "application/json"
	}
	p := r.Patch
	if p == nil {
		p = noPatch
	}
	var body *patch.Spliced
	var err error
	if r.BodyAt != nil {
		a.sourced = true
		body, err = p.RequestAt(api, ct, sourceAt{r.BodyAt, r.Size, a}, r.Size)
		if e := a.sourceErr.Load(); e != nil {
			return nil, &localError{*e}
		}
	} else {
		body, err = p.Request(api, ct, r.Body)
	}
	if err != nil {
		return nil, err
	}
	a.rec.patched = body
	method := r.Method
	if method == "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(a.ctx, method, dialect.JoinURL(t.Dialect.BaseURL, r.Path), nil)
	if err != nil {
		return nil, err
	}
	body.SetBody(req)
	// the caller's first, then the dialect's where the caller's has none; copies, so that a signer
	// adding to a header writes into none of the caller's
	named := connectionNamed(t.Header)
	for k, v := range t.Header {
		if k = http.CanonicalHeaderKey(k); !notForwarded[k] && !named[k] {
			req.Header[k] = append(req.Header[k], v...)
		}
	}
	for _, h := range []http.Header{t.Dialect.Headers, t.Dialect.CallerHeaders} {
		for k, v := range h {
			if k = http.CanonicalHeaderKey(k); len(req.Header[k]) == 0 {
				req.Header[k] = append([]string(nil), v...)
			}
		}
	}
	req.Header.Set("Content-Type", ct)
	return req, nil
}

// notForwarded are the caller's headers a forwarded request does not carry: the hop-by-hop headers (RFC
// 9110 section 7.6.1); Host, Content-Length and Content-Encoding (the transport writes the first two, and
// the body sent is the one given); Accept-Encoding (the transport negotiates it, and decodes what it
// asked for); and the caller's credentials, which are not the upstream's (the Signer signs).
var notForwarded = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Connection": true, "Proxy-Authenticate": true,
	"Proxy-Authorization": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
	"Host": true, "Content-Length": true, "Content-Encoding": true, "Accept-Encoding": true,
	"Authorization": true, "Cookie": true, "X-Api-Key": true, "Api-Key": true, "X-Goog-Api-Key": true,
	"X-Amz-Date": true, "X-Amz-Security-Token": true, "X-Amz-Content-Sha256": true,
}

// connectionNamed are the headers a Connection header names, hop-by-hop too; nil where it names none.
func connectionNamed(h http.Header) map[string]bool {
	var named map[string]bool
	for k, vs := range h {
		if http.CanonicalHeaderKey(k) != "Connection" {
			continue
		}
		for _, v := range vs {
			for _, name := range strings.Split(v, ",") {
				if name = strings.TrimSpace(name); name != "" {
					if named == nil {
						named = map[string]bool{}
					}
					named[http.CanonicalHeaderKey(name)] = true
				}
			}
		}
	}
	return named
}

var noPatch = patch.New()

// client is c, or http.DefaultClient, refusing redirects (a 3xx is the attempt's answer) unless p
// follows them as c does.
func client(c *http.Client, p RedirectPolicy) *http.Client {
	if c == nil {
		c = http.DefaultClient
	}
	if p == ClientRedirects {
		return c
	}
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cc
}

// readWhole reads a whole answer.
func (a *Attempt) readWhole(api API, resp *http.Response, opts []dialect.ReadOption) {
	r := &a.wholeS
	err := api.ReadRawResponseTo(r, resp, opts...)
	if err == nil {
		a.rec.FirstContent = a.clk.Now()
		a.whole = r
		a.rec.Usage, a.rec.UsageStatus = r.Usage(), r.UsageStatus()
		a.rec.Stop, a.rec.Model = r.Stop(), r.Model()
		a.end(Completed, Verdict{}, nil)
		return
	}
	if a.body.err != nil {
		a.endInterrupted(a.body.err, Cut, network)
		return
	}
	var be *dialect.BodyError
	if errors.As(err, &be) {
		if e := errorObject(api, resp.Header, be); e != nil {
			a.rec.Error = e
			a.end(ResponseError, Classify(e), err)
			return
		}
	}
	a.end(BadResponse, badAnswer, err)
}

// errorObject is the dialect's error a 2xx body that is not its answer holds: nil where the dialect's
// error reading finds no error object in it (no type, code or message of its own).
func errorObject(api API, h http.Header, be *dialect.BodyError) *neutral.Error {
	e := api.DecodeError(be.Status, h, be.Body)
	if e.Type == "" && e.Code == "" && (e.Message == "" || e.Message == string(be.Body)) {
		return nil
	}
	return e
}

// Next reads the next event of a streamed answer (Stream's Event, Facts, Original, AddUsage), timing it;
// false at the end, the Record's Outcome then set. An error event is yielded, and nothing is read after
// it.
func (a *Attempt) Next() bool {
	if a.raw == nil || a.over {
		return false
	}
	if a.failed == nil {
		a.resume()
		if !a.terminal && a.ctx.Err() != nil && !a.buffersOnly() {
			a.heldOut()
			return false
		}
		if a.raw.Next() {
			a.saw()
			return true
		}
	}
	a.finish()
	return false
}

// buffersOnly says whether a stream whose context ended goes on with the events it holds whole
// (Limits.FinishBuffered: the caller's context ended), its body read no more. Apart from Next, whose
// frame is under a stream's.
//
//go:noinline
func (a *Attempt) buffersOnly() bool {
	if !a.lim.FinishBuffered || a.parent.Err() == nil {
		return false
	}
	a.body.shut = true
	return true
}

// heldOut ends a stream whose limit ran out, or whose caller's context ended, while the caller held an
// event (HeldCounts): events already buffered are not given after it. A stream whose terminal event was
// read is complete, however long it was held. Apart from Next, whose frame is under a stream's.
//
//go:noinline
func (a *Attempt) heldOut() {
	a.rec.Usage, a.rec.UsageStatus = a.raw.Usage(), a.raw.UsageStatus()
	a.endInterrupted(context.Cause(a.ctx), Aborted, aborted)
}

// saw records the event Next read, and holds the clocks while the caller has it.
//
//go:noinline
func (a *Attempt) saw() {
	f := a.raw.Facts()
	a.rec.Events++
	now := a.clk.Now()
	if a.rec.Events == 1 {
		a.rec.FirstEvent = now
		a.firstEvents()
	}
	content := f.Visible && !(a.lim.ContentArgs && f.NameOnly)
	if f.Visible {
		a.rec.Visible = true
	}
	if content && a.rec.FirstContent.IsZero() {
		a.rec.FirstContent = now
		a.stopClock(&a.firstContent)
	}
	if !a.lim.HeldCounts {
		a.firstContent.pause(now)
		a.idle.pause(now)
	}
	if a.lim.IdleOn == AnyEvent || content {
		a.idle.full()
		if a.lim.HeldCounts {
			a.idle.renew() // never held: renewed at once
		}
	}
	if f.Answer && !a.lim.ManualAnswer {
		a.answer() // after the renewal: Idle in full from the answer's first event
	}
	if f.Stop != "" {
		a.rec.Stop = f.Stop
	}
	if f.Model != nil {
		if a.rec.Model == nil {
			a.rec.Model = a.modelBuf[:0] // a model's name, as long as most are, kept with the attempt
		}
		a.rec.Model = append(a.rec.Model[:0], f.Model...)
	}
	a.terminal = f.Terminal
	if f.Error != nil {
		a.failed = f.Error
	}
}

// firstEvents ends the limits a stream's first event meets (FirstEvent, Whole with KeepFirst), and starts
// its idle limit with IdleFromFirstEvent. Apart from saw, whose frame is under a stream's.
//
//go:noinline
func (a *Attempt) firstEvents() {
	a.stopClock(&a.firstEvent)
	a.stopClock(&a.wholeLimit)
	if a.lim.IdleFromFirstEvent {
		a.startIdle()
	}
}

// hold stops the clocks while the caller has the attempt; resume starts them again. Neither does
// anything where the caller's time counts (HeldCounts).
func (a *Attempt) hold() {
	if (a.firstContent != nil || a.idle != nil) && !a.lim.HeldCounts {
		now := a.clk.Now()
		a.firstContent.pause(now)
		a.idle.pause(now)
	}
}

func (a *Attempt) resume() {
	if (a.firstContent != nil || a.idle != nil) && !a.lim.HeldCounts {
		now := a.clk.Now()
		a.firstContent.resume(now)
		a.idle.resume(now)
	}
}

// Answered says a stream's answer has started, where the caller decides it (Limits.ManualAnswer): from
// now on the idle limit is Idle, not Think. Once is enough; it is never undone, and it does nothing after
// the first time, where the answer started already, or for an answer read whole.
func (a *Attempt) Answered() {
	if a.raw != nil {
		a.answer()
	}
}

// answer ends the stream's Think: Idle bounds it from here, its whole limit left (none where Idle is
// zero).
func (a *Attempt) answer() {
	if a.answered {
		return
	}
	a.answered = true
	if a.lim.Think <= 0 || a.idle == nil {
		return
	}
	if a.lim.Idle <= 0 {
		a.stopClock(&a.idle)
		return
	}
	a.idle.d = a.lim.Idle
	a.idle.full()
	if a.idle.running {
		a.idle.renew()
	}
}

// stopClock stops a limit's clock and drops it.
func (a *Attempt) stopClock(c **clock) {
	(*c).stop()
	*c = nil
}

// finish ends a stream once Next has nothing more.
func (a *Attempt) finish() {
	if a.over {
		return
	}
	s := a.raw
	a.rec.Usage, a.rec.UsageStatus = s.Usage(), s.UsageStatus()
	err := s.Err()
	if a.body.shut && (err != nil || a.failed != nil) {
		// the caller's context ended, and the events buffered are given (FinishBuffered), short of the end
		a.rec.Error = a.failed
		a.endInterrupted(context.Cause(a.ctx), Aborted, aborted)
		return
	}
	switch {
	case a.failed != nil:
		a.rec.Error = a.failed
		a.end(StreamError, Classify(a.failed), nil)
	case err == nil:
		a.end(Completed, Verdict{}, nil)
	case a.body.err != nil:
		a.endInterrupted(a.body.err, Cut, network)
	case errors.Is(err, dialect.ErrTruncated) && a.rec.Events > 0:
		a.end(Cut, cutShort, err)
	default:
		a.end(BadResponse, badAnswer, err)
	}
}

// Stream is the streamed answer's reader, for the current event (Event, Facts, Original, AddUsage) and
// Ready; nil where the answer is not a stream read (Target.OK, Record.Streamed). Its Next is the attempt's to call (Attempt.Next),
// which times it.
func (a *Attempt) Stream() *dialect.RawStream { return a.raw }

// Response is the whole answer, read; nil where the answer is not a whole answer of the dialect read
// (Target.OK, Record.Streamed).
func (a *Attempt) Response() *dialect.RawResponse { return a.whole }

// Record is the attempt's record so far: final once Next returned false, or Close was called.
func (a *Attempt) Record() *Record { return &a.rec }

// Cancel cancels the attempt with cause, from any goroutine (a caller's own deadline running out: its
// first content late): it only ends the attempt's context, which stops the request and its read, and
// touches nothing else of it. The attempt ends at its next step (Next returns false, or Close), aborted,
// its Cause cause (ErrCanceled where nil); a limit that ran out first is the attempt's end instead, and
// the caller's context ended by then is, as ever. Nothing where the attempt is over. Not once the attempt
// is released (Release): a caller's timer that may still run uses Request.OnStart's cancel instead, which
// stays the cancel of this attempt's context.
func (a *Attempt) Cancel(cause error) {
	if cause == nil {
		cause = ErrCanceled
	}
	a.cancel(cause)
}

// ErrCanceled is the Cause of an attempt its caller cancelled with no cause (Cancel).
var ErrCanceled = errors.New("attempt: canceled by its caller")

// Abort ends the attempt where the caller gives it up (its delivery failed: a write to its client, a
// plugin), and gives its final record: a stream is aborted, its Cause err (ErrClosed where nil, kept as
// it is for errors.Is and errors.As), even where its terminal event was read (Record.Terminal tells),
// and never drained. An error event read is kept (Record.Error). The caller's giving up is what is
// recorded: a limit that ran out, or the caller's context that ended, while it held the event is not.
// Nothing where the attempt is over already: the record is final.
func (a *Attempt) Abort(err error) *Record {
	if a.over || a.raw == nil {
		return &a.rec
	}
	if err == nil {
		err = ErrClosed
	}
	a.rec.Error = a.failed
	a.rec.Usage, a.rec.UsageStatus = a.raw.Usage(), a.raw.UsageStatus()
	a.end(Aborted, aborted, err)
	return &a.rec
}

// attempts are the attempts released (Release), for Send to use again.
var attempts = sync.Pool{New: func() any { return new(Attempt) }}

// reset makes a an attempt to send with l under ctx: all it was is gone but what it holds to be used
// again (its stream reader and buffers, its timer where it is the time package's and never ran out).
func (a *Attempt) reset(l Limits, ctx context.Context) {
	timer := a.timer
	if a.fired || a.clk != nil && a.clk != Clock(realClock{}) || l.Clock != nil {
		timer = nil
	}
	a.state = state{lim: l, parent: ctx, phase: PhaseBuild, clk: l.Clock, timer: timer}
	if a.clk == nil {
		a.clk = realClock{}
	}
}

// Release gives the attempt, closed (Close) where it is not, back for a later Send to use again, with
// the buffers and the stream reader it holds: for a caller sending many, which then allocates less.
// Nothing of it may be used after, by the caller or anything it gave it to: its Record (Usage, Model,
// Response, Error), its Stream and Response and their bytes. Once only. An attempt not released is
// collected as any value.
func (a *Attempt) Release() {
	if a.released {
		return
	}
	a.Close()
	a.released = true
	if a.fired || a.sourced || a.timer != nil && a.clk != Clock(realClock{}) {
		return // something may still reach it (the timer's function, the transport): not used again
	}
	attempts.Put(a)
}

// Close ends the attempt and gives its final record: a stream not read to its end is aborted (Cause
// ErrClosed, or the caller's context's cause where it gave its buffered events: FinishBuffered), unless
// its terminal event was read.
func (a *Attempt) Close() *Record {
	if a.over {
		return &a.rec
	}
	if a.raw != nil {
		if a.terminal || a.failed != nil || a.body.shut {
			a.finish()
			return &a.rec
		}
		a.rec.Usage, a.rec.UsageStatus = a.raw.Usage(), a.raw.UsageStatus()
		cause := ErrClosed
		if c := a.callerCause(); c != nil {
			cause = c // cancelled by its caller before
		}
		a.end(Aborted, aborted, cause)
	}
	return &a.rec
}

// end sets the outcome and stops the clocks; a stream's body is then drained where it completed
// (Limits.DrainBytes) and closed, and the attempt's context ended last. A failure in the caller's store
// (dialect.ErrStore) is the caller's, whatever the read made of it.
func (a *Attempt) end(o Outcome, v Verdict, cause error) {
	a.over = true
	a.rec.End = a.clk.Now()
	if o != Completed && o != Aborted && cause != nil && errors.Is(cause, dialect.ErrStore) {
		v, a.rec.Local = local, true
	}
	a.rec.Outcome, a.rec.Verdict, a.rec.Cause, a.rec.Phase = o, v, cause, a.phase
	a.firstByte, a.firstContent, a.idle, a.firstEvent, a.wholeLimit = nil, nil, nil, nil, nil
	for i := range a.clocks {
		a.clocks[i].on = false
	}
	a.arm()
	a.rec.Terminal = a.terminal
	if a.body != nil {
		a.body.idle = nil
		a.rec.BodyRead = a.body.n
	}
	if a.raw != nil {
		if o == Completed && a.lim.DrainBytes > 0 && a.lim.DrainWait > 0 && !a.body.shut {
			a.drain()
		}
		a.raw.Close()
	}
	a.cancel(errDone)
}

// drain reads what is left of a completed stream's body, bounded (Limits.DrainBytes, DrainWait), and
// discards it; the limits' clocks are stopped already. Apart from end, whose frame is under a stream's.
//
//go:noinline
func (a *Attempt) drain() {
	c := a.clock(a.lim.DrainWait, clockDrain)
	buf := drainBufs.Get().(*[2048]byte)
	for left := a.lim.DrainBytes; left > 0; {
		n, err := a.body.r.Read(buf[:min(left, int64(len(buf)))])
		left -= int64(n)
		if err != nil {
			break
		}
	}
	drainBufs.Put(buf)
	a.stopClock(&c)
}

// drainBufs are the buffers drains read into.
var drainBufs = sync.Pool{New: func() any { return new([2048]byte) }}

// endInterrupted ends an attempt whose sending or reading failed with err: aborted where the caller's
// context ended, a timeout where a limit ran out, else o (with v).
func (a *Attempt) endInterrupted(err error, o Outcome, v Verdict) {
	if a.parent.Err() != nil {
		a.end(Aborted, aborted, context.Cause(a.parent))
		return
	}
	if a.ctx.Err() == nil {
		a.end(o, v, err)
		return
	}
	// done: its cause is set, read only now (a limit may have run out since the read failed)
	switch cause := context.Cause(a.ctx); {
	case errors.Is(cause, ErrFirstByteTimeout):
		a.end(FirstByteTimeout, timedOut, cause)
	case errors.Is(cause, ErrFirstContentTimeout):
		a.end(FirstContentTimeout, timedOut, cause)
	case errors.Is(cause, ErrFirstEventTimeout):
		a.end(FirstEventTimeout, timedOut, cause)
	case errors.Is(cause, ErrWholeTimeout):
		a.end(WholeTimeout, timedOut, cause)
	case errors.Is(cause, ErrIdleTimeout):
		a.end(IdleTimeout, timedOut, cause)
	default:
		a.end(Aborted, aborted, cause) // cancelled by its caller (Cancel, Request.OnStart)
	}
}

// callerCause is the cause the caller cancelled the attempt with (Cancel, Request.OnStart's cancel); nil
// where it did not: its context is not done, or done by its parent, a limit, or its own end.
func (a *Attempt) callerCause() error {
	if a.ctx.Err() == nil || a.parent.Err() != nil {
		return nil
	}
	c := context.Cause(a.ctx)
	if c == errDone || c == errDrained {
		return nil
	}
	for _, l := range clockCauses {
		if errors.Is(c, l) {
			return nil
		}
	}
	return c
}

// The clocks of an attempt, by index in Attempt.clocks, and the cause each cancels it with.
const (
	clockFirstByte = iota
	clockFirstContent
	clockIdle
	clockFirstEvent
	clockWhole
	clockDrain
	nClocks
)

var clockCauses = [nClocks]error{ErrFirstByteTimeout, ErrFirstContentTimeout, ErrIdleTimeout, ErrFirstEventTimeout, ErrWholeTimeout, errDrained}

// clock is a limit, which cancels the attempt when it runs out; it can be held (pause) and started
// again with what was left (resume). Its methods take a nil clock (no limit) as doing nothing. The
// clocks share their attempt's one timer, set for the earliest of them running (Attempt.arm): each
// method that moves a clock sets it again.
type clock struct {
	a       *Attempt
	d, left time.Duration
	due     time.Time
	running bool
	on      bool // not stopped
}

// clock starts the limit i of d; nil where d is zero.
func (a *Attempt) clock(d time.Duration, i int) *clock {
	if d <= 0 {
		return nil
	}
	c := &a.clocks[i]
	*c = clock{a: a, d: d, due: a.clk.Now().Add(d), running: true, on: true}
	a.arm()
	return c
}

func (c *clock) stop() {
	if c != nil && c.on {
		c.on = false
		c.a.arm()
	}
}

func (c *clock) pause(now time.Time) {
	if c != nil && c.running {
		c.left, c.running = c.due.Sub(now), false
		c.a.arm()
	}
}

// full makes a held clock's whole limit left again.
func (c *clock) full() {
	if c != nil {
		c.left = c.d
	}
}

func (c *clock) resume(now time.Time) {
	if c != nil && !c.running {
		c.due, c.running = now.Add(max(c.left, 0)), true
		c.a.arm()
	}
}

// renew starts a running clock's whole limit again.
func (c *clock) renew() {
	if c != nil {
		c.due = c.a.clk.Now().Add(c.d)
		c.a.arm()
	}
}

// arm sets the timer for the earliest clock running, or stops it where none is; nothing where it is set
// for that already.
func (a *Attempt) arm() {
	best := -1
	for i := range a.clocks {
		if c := &a.clocks[i]; c.on && c.running && (best < 0 || c.due.Before(a.clocks[best].due)) {
			best = i
		}
	}
	was := a.armed.Load()
	if best < 0 {
		if was != 0 {
			a.armed.Store(0)
			if !a.timer.Stop() {
				a.fired = true // it ran out, set
			}
		}
		return
	}
	due := a.clocks[best].due
	p := armedAt(due.Sub(a.base), best)
	if p == was {
		return
	}
	a.armed.Store(p)
	d := max(due.Sub(a.clk.Now()), 0)
	if a.timer == nil {
		a.timer = a.clk.AfterFunc(d, a.fire)
		return
	}
	if !a.timer.Reset(d) && was != 0 {
		a.fired = true // it ran out, set
	}
}

// armedAt packs a clock's due (from the attempt's base) and its index for Attempt.armed.
func armedAt(due time.Duration, i int) uint64 {
	return uint64(min(max(due, 0), 1<<55-1))<<8 | uint64(i+1)
}

// fire is the timer's: it cancels the attempt with the cause of the clock it is set for, where that
// clock's due has come (else the timer was set again since, for later, and runs again then).
func (a *Attempt) fire() {
	p := a.armed.Load()
	if p == 0 || a.clk.Now().Sub(a.base) < time.Duration(p>>8) {
		return
	}
	a.cancel(clockCauses[p&0xff-1])
}

// localError is an error of a part the caller gave, as request returns it.
type localError struct{ err error }

func (e *localError) Error() string { return e.err.Error() }

// noteSource keeps the first error of the caller's body source.
func (a *Attempt) noteSource(err error) {
	a.sourceErr.CompareAndSwap(nil, &err)
}

// sourceAt is the caller's BodyAt of size bytes, its errors noted as the caller's: a read failing, or
// ending before size (a source shorter than the size given).
type sourceAt struct {
	r    io.ReaderAt
	size int64
	a    *Attempt
}

func (s sourceAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := s.r.ReadAt(p, off)
	switch {
	case err == nil:
	case err != io.EOF:
		s.a.noteSource(err)
	case off+int64(n) < min(off+int64(len(p)), s.size):
		err = fmt.Errorf("attempt: the body's source ends at %d of its %d bytes: %w", off+int64(n), s.size, io.ErrUnexpectedEOF)
		s.a.noteSource(err)
	}
	return n, err
}

// watched is a response body that remembers the first error reading it (other than its end), counts
// the bytes read, and renews the idle clock after each read that brings bytes.
type watched struct {
	r    io.ReadCloser
	err  error
	idle *clock
	n    int64 // bytes read
	shut bool  // read no more (Limits.FinishBuffered)
}

// errShut is a read of a body read no more (Limits.FinishBuffered): never seen in a record.
var errShut = errors.New("attempt: the body is read no more")

func (w *watched) Read(p []byte) (int, error) {
	if w.shut {
		return 0, errShut
	}
	n, err := w.r.Read(p)
	if n > 0 {
		w.n += int64(n)
		w.idle.renew()
	}
	if err != nil && err != io.EOF && w.err == nil {
		w.err = err
	}
	return n, err
}

func (w *watched) Close() error { return w.r.Close() }
