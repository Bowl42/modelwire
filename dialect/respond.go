package dialect

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Writing back to a caller: the API renders bodies and the headers its protocol requires; the gateway
// owns the ResponseWriter, decides when to WriteHeader and when to flush, and which other headers pass.

// ResponseHeader sets the protocol headers of a streamed answer in the dialect: the Content-Type of the
// descriptor (DescribeStream) the stream is written from. A whole answer's headers are set by
// EncodeResponse.
func (a *API[Req, Resp, E]) ResponseHeader(h http.Header, d StreamDescriptor) {
	h[wire.HeaderContentType] = []string{d.ContentType}
}

// setHeaders copies a rendered answer's headers into h.
func setHeaders(h http.Header, from http.Header) {
	for k, vs := range from {
		h[k] = vs
	}
}

// EncodeResponse renders a whole answer in the dialect (a response, or a job's state for a poll or
// result) and sets the headers it carries (Content-Type, and any the dialect puts there) in h. Content
// the dialect has no place for (a signature, encrypted reasoning, another API's data, a usage count) is
// refused with an *IssueError listing it, and nothing is rendered, unless the caller allowed its code
// (WithResponseLoss); the issues returned are the losses allowed, each saying what was left out.
func (a *API[Req, Resp, E]) EncodeResponse(h http.Header, resp *Resp, opts ...ResponseOption) ([]byte, []Issue, error) {
	var o wire.ResponseOptions
	for _, x := range opts {
		x.applyResponse(&o)
	}
	d := &wire.Diagnosis{}
	o.Diag = d
	namespaceLosses(a.codec, resp, o)
	w, err := a.codec.EncodeResponse(resp, o)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: encoding the response: %w", a.info.name, err)
	}
	if refused := refusedLoss(d.Issues, o.AllowLoss); len(refused) > 0 {
		return nil, nil, &IssueError{API: a.info.name, Issues: refused}
	}
	setHeaders(h, w.Headers)
	return w.Body, d.Issues, nil
}

// refusedLoss are the losses whose codes are not allowed.
func refusedLoss(is []Issue, allow []string) []Issue {
	var out []Issue
	for _, x := range is {
		if _, ok := slices.BinarySearch(allow, x.Code); !ok {
			out = append(out, x)
		}
	}
	return out
}

// EncodeCancelled renders the answer to a cancel that succeeded, setting its headers in h.
func (a *API[Req, Resp, E]) EncodeCancelled(h http.Header, c *neutral.Cancellation) ([]byte, error) {
	if a.cancels == nil {
		return nil, unsupported(a.info.name, "cancelling jobs")
	}
	w, err := a.cancels.EncodeCancelled(c)
	if err != nil {
		return nil, err
	}
	setHeaders(h, w.Headers)
	return w.Body, nil
}

// EncodeJobs renders a page of jobs, the answer to a list, setting its headers in h.
func (a *API[Req, Resp, E]) EncodeJobs(h http.Header, p *neutral.JobPage) ([]byte, error) {
	if a.lists == nil {
		return nil, unsupported(a.info.name, "listing jobs")
	}
	w, err := a.lists.EncodeJobs(p)
	if err != nil {
		return nil, err
	}
	setHeaders(h, w.Headers)
	return w.Body, nil
}

// EncodeError renders an error in the dialect: the status its kind takes there (a status the error
// came with, for an error of this dialect) and the body, with the headers the dialect carries errors in
// (Content-Type; Bedrock's x-amzn-errortype) set in h. Errors of other kinds read as ErrorOf says.
func (a *API[Req, Resp, E]) EncodeError(h http.Header, e *neutral.Error) (int, []byte) {
	w := a.codec.EncodeError(e)
	setHeaders(h, w.Headers)
	return w.Status, w.Body
}

// ErrorOf reads any error as a neutral error to answer a caller with (EncodeError). A *neutral.Error
// (an upstream's error status or error event, read by ReadError, Err or Facts) comes back as it is: the
// upstream's own message, type, code, Extra and Meta, not sanitised; what a caller may see of an
// upstream's error is the gateway's policy, applied before EncodeError. Other errors are the library's
// own words: a body over WithMaxBody as too large, a stream cut short as a server error, a context's end
// as a timeout, anything else as a server error whose message does not leak the cause.
//
// An *IssueError (a request NewRequest refused, an answer EncodeResponse refused, a stream DescribeStream
// refused before any header: output_format_mismatch, stream_unsupported) is by default an invalid request
// (400 in the dialect's error shape) whose message names each issue's code and path, in issue order, and
// whose Cause is the *IssueError, so a gateway can read the issues and answer otherwise. A refusal during
// a stream whose headers are written is not answered with ErrorOf: the stream writer's error path ends the
// stream (StreamWriter.Write returns the *IssueError; the gateway writes the dialect's error event, where
// it has one, or cuts the stream).
func ErrorOf(err error) *neutral.Error {
	var ne *neutral.Error
	var ie *InboundError
	var issues *IssueError
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &ne):
		return ne
	case errors.As(err, &ie):
		return ie.Neutral()
	case errors.As(err, &issues):
		return &neutral.Error{Kind: neutral.ErrInvalidRequest, Status: http.StatusBadRequest, Message: issueMessage(issues), Cause: issues}
	case errors.As(err, &tooLarge):
		return &neutral.Error{Kind: neutral.ErrTooLarge, Status: http.StatusRequestEntityTooLarge,
			Message: fmt.Sprintf("the request body is over %d bytes", tooLarge.Limit)}
	case errors.Is(err, ErrBodyTooLarge):
		return &neutral.Error{Kind: neutral.ErrServer, Message: "the upstream's answer was too large"}
	case errors.Is(err, ErrTruncated):
		return &neutral.Error{Kind: neutral.ErrServer, Message: "the upstream stream ended before its end"}
	case isTimeout(err):
		return &neutral.Error{Kind: neutral.ErrTimeout, Message: "the request timed out"}
	}
	return &neutral.Error{Kind: neutral.ErrServer, Message: "the server could not complete the request"}
}

// issueMessage names a refusal's issues by code and path, in order ("...: output_format_mismatch at
// output; field_unrepresentable at seed").
func issueMessage(e *IssueError) string {
	var b strings.Builder
	b.WriteString("the request cannot be served as it is: ")
	for i, is := range e.Issues {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(is.Code)
		if is.Path != "" {
			b.WriteString(" at ")
			b.WriteString(is.Path)
		}
	}
	return b.String()
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// StreamWriter writes a streamed answer in the dialect, event by event, to the writer it was given;
// Close ends the stream as the dialect requires (its terminal event or marker). It never flushes: the
// gateway flushes when it chooses (after each event, or when its reader's Buffered is zero).
//
// Content the dialect has no place for is refused as EncodeResponse refuses it, at the event that
// carries it (a part that starts or ends, a signature, the end with its usage): Write returns an
// *IssueError, nothing of that event is written, and the stream takes no more events. What the caller
// allowed (WithResponseLoss) is left out and listed by Losses.
type StreamWriter[E any] struct {
	enc  wire.EventEncoder[E]
	diag wire.Diagnosis
	api  string
	err  error
	// opt are the writer's options; noNamespaces: the dialect has no namespace tools, whose calls'
	// namespaces it loses (namespace.go)
	opt          wire.ResponseOptions
	noNamespaces bool
	namespaced   []string // the paths of the namespaces lost so far
}

// NewStreamWriter starts a streamed answer written to w as d resolves it (DescribeStream; set the headers
// first with ResponseHeader and the same descriptor); nil where the endpoint does not stream. A
// descriptor that resolves no framing the dialect writes makes every Write fail, and so does
// WithTranscriptRevisions(Speculative) without WithResponseLoss("transcript_revised") (an *IssueError
// naming that loss): nothing is written.
func (a *API[Req, Resp, E]) NewStreamWriter(w io.Writer, d StreamDescriptor, opts ...ResponseOption) *StreamWriter[E] {
	if a.streams == nil {
		return nil
	}
	var o wire.ResponseOptions
	for _, x := range opts {
		x.applyResponse(&o)
	}
	s := &StreamWriter[E]{api: a.info.name}
	if !slices.Contains(a.framings(), d.Resolved) {
		s.err = fmt.Errorf("%s: NewStreamWriter: the descriptor resolves the framing %q, which the dialect does not write (DescribeStream)", a.info.name, d.Resolved)
		return s
	}
	if o.TranscriptRevisions == wire.Speculative && !o.Allowed(wire.LossTranscriptRevised) {
		s.err = &IssueError{API: a.info.name, Issues: []Issue{{Code: wire.LossTranscriptRevised, Kind: wire.Unrepresentable, Scope: wire.ScopeDialect,
			Path: "text", Message: "a Speculative transcript writer revises text it has written: make it with WithResponseLoss(\"transcript_revised\")"}}}
		return s
	}
	o.Diag = &s.diag
	s.opt, s.noNamespaces = o, !carriesNamespaces(a.codec)
	s.enc = a.streams.NewEventEncoder(w, o, d)
	return s
}

// Write writes one event; after an error it writes nothing more and returns that error.
func (s *StreamWriter[E]) Write(e E) error {
	if s.err != nil {
		return s.err
	}
	if s.noNamespaces {
		if is := eventNamespaceLoss(e); is != nil && !slices.Contains(s.namespaced, is.Path) {
			if !s.opt.Allowed(is.Code) {
				s.err = &IssueError{API: s.api, Issues: []Issue{*is}}
				return s.err
			}
			s.namespaced = append(s.namespaced, is.Path)
			s.diag.Add(*is)
		}
	}
	if err := s.enc.Write(e); err != nil {
		s.err = s.refusal(err)
		return s.err
	}
	return nil
}

// refusal is an encoder's refusal of a loss as an *IssueError, any other error as it is.
func (s *StreamWriter[E]) refusal(err error) error {
	if err == nil {
		return nil
	}
	var r *wire.Refused
	if errors.As(err, &r) {
		return &IssueError{API: s.api, Issues: r.Issues}
	}
	return err
}

// Close ends the stream.
func (s *StreamWriter[E]) Close() error {
	if s.err != nil {
		return s.err
	}
	err := s.enc.Close()
	s.err = errors.New("dialect: the stream is closed")
	return s.refusal(err)
}

// Losses lists what the dialect had no place for and the caller allowed to leave out; complete after
// Close.
func (s *StreamWriter[E]) Losses() []Issue {
	var out []Issue
	for _, x := range s.diag.Issues {
		if s.refused(x) {
			continue
		}
		out = append(out, x)
	}
	return out
}

// refused reports whether a loss reported is one the writer refused (the stream ended at it).
func (s *StreamWriter[E]) refused(x Issue) bool {
	var ie *IssueError
	if !errors.As(s.err, &ie) {
		return false
	}
	for _, r := range ie.Issues {
		if r.Code == x.Code && r.Path == x.Path {
			return true
		}
	}
	return false
}
