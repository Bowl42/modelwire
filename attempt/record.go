package attempt

import (
	"net/http"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Record is what one attempt came to: facts only, for the caller's own policy (retrying, switching
// targets, health, billing) to act on.
type Record struct {
	// Outcome is how the attempt ended; empty while a stream is still being read.
	Outcome Outcome
	// Verdict classifies a failed attempt: all zero where Outcome is completed; an aborted attempt's
	// has no Class, its Fault caller and its Retry unknown.
	Verdict

	// Status is the HTTP status as received, never rewritten (a 2xx body that is an error keeps its
	// 2xx); 0 where no response came.
	Status int
	// Response is the response's head as it came, its headers not copied nor filtered; nil where no
	// response came. A caller forwarding headers picks those it forwards: the upstream's
	// Content-Length and hop-by-hop headers are not those of a body patched (dialect.WithPatch).
	Response *ResponseInfo
	// Streamed says the answer was read as a stream (Request.Stream, or its Content-Type as
	// Request.ReadAs says); false for a whole answer and where none was read.
	Streamed bool
	// Error is the upstream's error as it came: an error response's body (read up to
	// Limits.MaxErrorBody), the error object of a 2xx body, or a stream's error event. Nil otherwise.
	Error *neutral.Error
	// Cause is what ended the attempt on this side: a transport error (dial, TLS, a failed read), one
	// of the timeout errors (ErrFirstByteTimeout, ...), the caller's context's cause, ErrClosed, why
	// the request could not be built or the answer read, or the error of a part the caller gave (Local).
	// It is the error as it came, wrapped only with %w: errors.Is and errors.As see through it to the
	// caller's own errors.
	Cause error
	// Phase is where the attempt was when it ended: building the request (the dialect, the patch),
	// signing it, sending it (until the response headers), or reading the answer.
	Phase Phase
	// Local says the attempt failed in a part the caller gave, not on the wire nor at the upstream: its
	// Signer, its BodyAt (a read failing, or the source shorter than Size), the store of
	// dialect.WithLargeEvents (dialect.ErrStore). The body of an *http.Request given (Request.HTTP) is
	// the caller's own reader, not watched: its error is in Cause (errors.As finds it), the attempt a
	// connect_error. Cause is that part's error; the Verdict is class
	// local, fault caller, whatever the Outcome (a request_error, a connect_error, a bad_response).
	Local bool

	// Start is when the attempt began; Headers when the response headers came; FirstEvent when the
	// first event of a stream was read; FirstContent when the first content came (the first content
	// event of a stream, see Limits.ContentArgs; a whole answer's body read); End when the attempt
	// ended. Zero where it did not happen.
	Start, Headers, FirstEvent, FirstContent, End time.Time
	// Events is the number of events a stream yielded; Terminal says the last of them was its terminal
	// event (the stream complete as read, though the caller may have given it up: Attempt.Abort).
	Events   int
	Terminal bool
	// BodyRead is how many bytes of the response's body were read (as the transport gave them: decoded
	// where it decompressed the body), an answer's or an error's, whatever came of the read: a read that
	// failed at 0 bytes is one that got nothing. A drain after a stream (Limits.DrainBytes) is not
	// counted. Set when the attempt ends.
	BodyRead int64
	// Visible says the stream yielded an event a client sees as output (dialect.Facts.Visible: a tool
	// call's name counts, whatever Limits.ContentArgs says). Streams only.
	Visible bool

	// Usage is the usage read from the answer as it came, and UsageStatus how complete it is.
	Usage       neutral.Usage
	UsageStatus neutral.UsageStatus
	// Stop is why the answer stopped, the last a stream's events gave, or a whole answer's; empty where
	// it gave none. A completed attempt that stopped at max_tokens or for a content filter is still
	// completed: Stop tells.
	Stop neutral.StopReason
	// Model is the model the upstream says answered, as it named it (before any patch); nil where it
	// named none.
	Model []byte
	// Meta is what the response's headers said: the request id in the dialect's header (else a router's
	// or relay's: Target.RequestIDHeaders), the retry delay, rate limits.
	Meta neutral.Meta

	// patched is the body the request patch made, for Changes.
	patched *patch.Spliced
}

// Changes are what the request patch changed (patch.Spliced.Changes): made when asked, by patching the
// body again, so that an attempt whose changes no one reads does not pay for them. The body (Request.Body
// or BodyAt) must be unchanged when it is called.
func (r *Record) Changes() []patch.Change {
	if r.patched == nil {
		return nil
	}
	return r.patched.Changes()
}

// Phase is a step of an attempt (Record.Phase).
type Phase string

const (
	PhaseBuild Phase = "build"
	PhaseSign  Phase = "sign"
	PhaseSend  Phase = "send"
	PhaseRead  Phase = "read"
)

// ResponseInfo is a response's head as it came (Record.Response).
type ResponseInfo struct {
	Status int
	Header http.Header
	// ContentLength is the response's (http.Response.ContentLength): -1 where it is not known.
	ContentLength int64
}

// Outcome is how one HTTP attempt ended. "2xx" below is an answer read: a 2xx, or a status
// Target.OK takes.
type Outcome string

const (
	// Completed: an answer (a 2xx, or a status Target.OK takes) read to its end: a stream to its terminal event (or where its dialect lets
	// it end, after a finish reason) with no error event, a whole answer of the dialect.
	Completed Outcome = "completed"
	// Cut: a 2xx stream ended before its end, the upstream closing it (Class cut) or a read failing
	// (Class network, Cause the error); or reading a whole answer's body failed (Class network).
	Cut Outcome = "cut"
	// StreamError: a 2xx stream carried an error event (Error); the attempt reads nothing after it.
	StreamError Outcome = "stream_error"
	// HTTPError: a status that is not an answer to read (2xx, or as Target.OK says) nor a redirect
	// refused; Error is its body.
	HTTPError Outcome = "http_error"
	// ResponseError: a 2xx whole answer whose body is the dialect's error object (Error), Status kept as
	// it came.
	ResponseError Outcome = "response_error"
	// BadResponse: a 2xx answer that is not the dialect's: not its framing or JSON, no event at all, an
	// event that cannot be read, a body over the read bound.
	BadResponse Outcome = "bad_response"
	// ConnectError: no response headers came: DNS, connecting, TLS (a certificate refused too), the
	// connection reset before them, or the client failing to send (Class network, Cause its error).
	ConnectError Outcome = "connect_error"
	// FirstByteTimeout, FirstEventTimeout, FirstContentTimeout, WholeTimeout and IdleTimeout (Think
	// too): the Limits ran out.
	FirstByteTimeout    Outcome = "first_byte_timeout"
	FirstEventTimeout   Outcome = "first_event_timeout"
	FirstContentTimeout Outcome = "first_content_timeout"
	WholeTimeout        Outcome = "whole_timeout"
	IdleTimeout         Outcome = "idle_timeout"
	// Aborted: the caller's context was cancelled (even where a timer ran out at the same time), or the
	// caller closed a stream before its end.
	Aborted Outcome = "aborted"
	// RequestError: the attempt failed before anything was sent (the patch, signing, the request), or a
	// redirect (301, 302, 303, 307, 308) was refused, by the attempt (Target.Redirects RefuseRedirects)
	// or by the client's CheckRedirect (Class redirect_refused, Status the redirect's).
	RequestError Outcome = "request_error"
)

// Verdict classifies a failed attempt by the evidence the protocol and transport give: no policy.
type Verdict struct {
	Class Class
	// Basis is what the class rests on; empty for class other where nothing does.
	Basis Basis
	// Fault is whose the failure is.
	Fault Fault
	// Retry is what the evidence says of sending the same request again: a possibility, not a promise.
	Retry Retryable
	// RetryAfter is how long the upstream asked to wait (the error's, else its headers'); zero where it
	// did not say.
	RetryAfter time.Duration
	// RateLimitSource is whose limit a rate limit is, where the dialect tells.
	RateLimitSource neutral.RateLimitSource
}

// Class is the kind of a failure.
type Class string

const (
	// ClassContentRejected: moderation refused the input or output (an error's Reason moderation, in an
	// error response, a 2xx body or a stream's error event). An answer that completed with Stop
	// content_filter or refusal is not one: it completed.
	ClassContentRejected Class = "content_rejected"
	ClassContextLength   Class = "context_length"
	ClassTooLarge        Class = "too_large"
	ClassInvalidRequest  Class = "invalid_request"
	ClassAuthentication  Class = "authentication"
	ClassPermission      Class = "permission"
	// ClassModelUnavailable: the upstream does not find what the request names (not_found: the model, or the
	// path where the base URL is wrong), or does not serve the model to the caller (Reason
	// model_unavailable); another target may serve it.
	ClassModelUnavailable Class = "model_unavailable"
	ClassPayment          Class = "payment"
	// ClassQuotaExhausted: a usage quota is used up until it resets (Reason quota_exhausted).
	ClassQuotaExhausted Class = "quota_exhausted"
	ClassRateLimit      Class = "rate_limit"
	ClassOverloaded     Class = "overloaded"
	ClassServer         Class = "server"
	// ClassTimeout: one of the timeout outcomes, or an upstream's own timeout error (408, 504).
	ClassTimeout Class = "timeout"
	// ClassNetwork: a connection or read failed (connect_error, or cut by a failed read).
	ClassNetwork Class = "network"
	// ClassCut: the upstream closed a stream before its end.
	ClassCut             Class = "cut"
	ClassBadResponse     Class = "bad_response"
	ClassRedirectRefused Class = "redirect_refused"
	// ClassRequestBuild: the request could not be patched, signed or made.
	ClassRequestBuild Class = "request_build"
	// ClassLocal: a part the caller gave failed (Record.Local).
	ClassLocal Class = "local"
	// ClassOther: none of these (mostly a 4xx no dialect reading places).
	ClassOther Class = "other"
)

// Basis is what a Verdict rests on.
type Basis string

const (
	// BasisCode: the error's own type or code, as the dialect documents it (its Reason, or a Kind the
	// status alone would not give).
	BasisCode Basis = "code"
	// BasisStatus: the HTTP status alone.
	BasisStatus Basis = "status"
	// BasisMessage: the error's wording, matched (an inference; a caller may distrust it).
	BasisMessage Basis = "message"
	// BasisTransport: what happened on the connection and the bytes read (timeouts, cuts, framing).
	BasisTransport Basis = "transport"
	// BasisAttempt: the attempt's own doing (a request it could not build).
	BasisAttempt Basis = "attempt"
)

// Fault is whose a failure is.
type Fault string

const (
	FaultContent    Fault = "content"
	FaultRequest    Fault = "request"
	FaultCredential Fault = "credential" // the key (401, 403)
	FaultAccount    Fault = "account"    // the account behind the key: money, quota, rate
	FaultTarget     Fault = "target"     // this target does not take the request; another may
	FaultUpstream   Fault = "upstream"   // the upstream failed: 5xx, timeouts, cuts, bad answers
	FaultNetwork    Fault = "network"
	FaultCaller     Fault = "caller"
	FaultUnknown    Fault = "unknown"
)

// Retryable is what the evidence says of sending the same request again as it was.
type Retryable string

const (
	// RetryCan: sending it again now may succeed.
	RetryCan Retryable = "can"
	// RetryLater: sending it again may succeed after RetryAfter; only where the upstream said when.
	RetryLater Retryable = "later"
	// RetryCannot: sending it again as it is will not succeed (with the same key or target: see Fault).
	RetryCannot Retryable = "cannot"
	// RetryUnknown: no evidence either way.
	RetryUnknown Retryable = "unknown"
)

// Classify classifies an upstream error (an error response, a 2xx body's error object, a stream's
// error event): by its Reason where it has one (Basis code); else by its Kind, where the error's own type
// or code gave one (Basis code, or status where the Kind is the one its status gives); else, where its
// Kind is empty or other, by its Status alone (Basis status, or none where the status tells nothing: a
// 2xx error object or a stream's error event of no known kind; 400 and 422 invalid_request, 401 authentication, 402
// payment, 403 permission, 404 not_found, 413 too_large, 429 rate_limit, 503 and 529 overloaded, 408 and
// 504 timeout, any other 5xx server):
//
//	Reason moderation         content_rejected   content    cannot
//	Reason context_length     context_length     request    cannot
//	Reason insufficient_balance payment          account    cannot
//	Reason quota_exhausted    quota_exhausted    account    later with a retry delay, else unknown
//	Reason model_unavailable  model_unavailable  target     cannot
//	Kind too_large            too_large          request    cannot
//	Kind invalid_request      invalid_request    request    cannot
//	Kind authentication       authentication     credential cannot
//	Kind permission           permission         credential cannot
//	Kind not_found            model_unavailable  target     cannot
//	Kind payment              payment            account    cannot
//	Kind rate_limit           rate_limit         by RateLimitSource (unknown without one);
//	                                                        later with a retry delay, else can
//	Kind overloaded           overloaded         upstream   can
//	Kind timeout              timeout            upstream   can
//	Kind server               server             upstream   can
//	anything else             other              unknown    unknown
//
// An error a relay marks as its upstream's failure (Relayed) is the upstream's where it would be the
// credential's or the account's: the key and account it speaks of (a RateLimitSource account too) are
// the relay's own with its upstream.
func Classify(e *neutral.Error) Verdict {
	v := classify(e)
	if e.Relayed && (v.Fault == FaultCredential || v.Fault == FaultAccount) {
		v.Fault = FaultUpstream
	}
	return v
}

func classify(e *neutral.Error) Verdict {
	v := Verdict{RetryAfter: e.RetryAfter, RateLimitSource: e.RateLimitSource}
	if v.RetryAfter <= 0 {
		v.RetryAfter = e.Meta.RetryAfter
	}
	set := func(c Class, f Fault, r Retryable) { v.Class, v.Fault, v.Retry = c, f, r }
	later := func(otherwise Retryable) Retryable {
		if v.RetryAfter > 0 {
			return RetryLater
		}
		return otherwise
	}
	v.Basis = BasisCode
	switch e.Reason {
	case neutral.ReasonModeration:
		set(ClassContentRejected, FaultContent, RetryCannot)
		return v
	case neutral.ReasonContextLength:
		set(ClassContextLength, FaultRequest, RetryCannot)
		return v
	case neutral.ReasonInsufficientBalance:
		set(ClassPayment, FaultAccount, RetryCannot)
		return v
	case neutral.ReasonQuotaExhausted:
		set(ClassQuotaExhausted, FaultAccount, later(RetryUnknown))
		return v
	case neutral.ReasonModelUnavailable:
		set(ClassModelUnavailable, FaultTarget, RetryCannot)
		return v
	}
	k, byStatus := e.Kind, wire.KindOfStatus(e.Status)
	switch {
	case (k == "" || k == neutral.ErrOther) && byStatus == neutral.ErrOther:
		k, v.Basis = byStatus, ""
	case k == "" || k == neutral.ErrOther:
		k, v.Basis = byStatus, BasisStatus
	case k == byStatus:
		v.Basis = BasisStatus
	}
	switch k {
	case neutral.ErrTooLarge:
		set(ClassTooLarge, FaultRequest, RetryCannot)
	case neutral.ErrInvalidRequest:
		set(ClassInvalidRequest, FaultRequest, RetryCannot)
	case neutral.ErrAuthentication:
		set(ClassAuthentication, FaultCredential, RetryCannot)
	case neutral.ErrPermission:
		set(ClassPermission, FaultCredential, RetryCannot)
	case neutral.ErrNotFound:
		set(ClassModelUnavailable, FaultTarget, RetryCannot)
	case neutral.ErrPayment:
		set(ClassPayment, FaultAccount, RetryCannot)
	case neutral.ErrRateLimit:
		f := FaultUnknown
		switch e.RateLimitSource {
		case neutral.RateLimitAccount:
			f = FaultAccount
		case neutral.RateLimitUpstream:
			f = FaultUpstream
		}
		set(ClassRateLimit, f, later(RetryCan))
	case neutral.ErrOverloaded:
		set(ClassOverloaded, FaultUpstream, RetryCan)
	case neutral.ErrTimeout:
		set(ClassTimeout, FaultUpstream, RetryCan)
	case neutral.ErrServer:
		set(ClassServer, FaultUpstream, RetryCan)
	default:
		set(ClassOther, FaultUnknown, RetryUnknown)
	}
	return v
}

// verdicts of the outcomes that are not the upstream's error
var (
	timedOut   = Verdict{Class: ClassTimeout, Basis: BasisTransport, Fault: FaultUpstream, Retry: RetryCan}
	network    = Verdict{Class: ClassNetwork, Basis: BasisTransport, Fault: FaultNetwork, Retry: RetryCan}
	cutShort   = Verdict{Class: ClassCut, Basis: BasisTransport, Fault: FaultUpstream, Retry: RetryCan}
	badAnswer  = Verdict{Class: ClassBadResponse, Basis: BasisTransport, Fault: FaultUpstream, Retry: RetryCan}
	redirected = Verdict{Class: ClassRedirectRefused, Basis: BasisStatus, Fault: FaultTarget, Retry: RetryCannot}
	notBuilt   = Verdict{Class: ClassRequestBuild, Basis: BasisAttempt, Fault: FaultCaller, Retry: RetryCannot}
	aborted    = Verdict{Fault: FaultCaller, Retry: RetryUnknown}
	local      = Verdict{Class: ClassLocal, Basis: BasisAttempt, Fault: FaultCaller, Retry: RetryUnknown}
)
