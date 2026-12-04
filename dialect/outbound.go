package dialect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// NewRequest renders a request for the upstream at WithBaseURL, in the dialect, for the catalog model of
// WithModel, with the dialect's protocol headers. Whether it asks for a stream is the request's own Stream
// field (where its kind has one); there is no option for it. The body is the encoder's segments, not
// copied: Body and GetBody are readers of them, ContentLength is set. It aliases the request's byte
// fields (a Media's Data, sent as it is or encoded as base64 while read), which must stay unchanged until
// the exchange is over, replays through GetBody included. Authenticate the request with a
// signer of package auth before sending it.
//
// It renders the request as it is: it never removes, clamps or fills anything. A request with an issue
// of the dialect's scope (what its wire format has no place for, requires and the request lacks, or
// cannot read: the rules Check reports as Encoding, the same checks) is refused with an *IssueError
// listing them, and nothing is rendered; Check and Apply resolve them. The catalog's facts about the
// model, endpoint and account are not enforced here: whether to send what the catalog says the target
// does not take is the caller's decision (Check reports them). The model steers translation: how it
// expresses thinking, the headers a feature needs, a service mode's fields. The notes say how the
// request was translated where that is not plain.
func (a *API[Req, Resp, E]) NewRequest(ctx context.Context, req *Req, opts ...RequestOption) (*http.Request, []Note, error) {
	if req == nil {
		return nil, nil, fmt.Errorf("%s: no request", a.info.name)
	}
	c, err := a.requestConfig(opts)
	if err != nil {
		return nil, nil, err
	}
	var d wire.Diagnosis
	a.codec.CheckRequest(req, c.enc, &d)
	namespaceIssues(a.codec, req, &d)
	videoIssues(a.codec, req, &d)
	if len(d.Issues) > 0 {
		var refused []Issue
		for _, is := range d.Issues {
			if is.Scope == wire.ScopeDialect {
				refused = append(refused, is)
			}
		}
		if len(refused) > 0 {
			return nil, d.Notes, &IssueError{API: a.info.name, Issues: refused}
		}
	}
	w, err := a.codec.EncodeRequest(req, c.enc)
	if err != nil {
		return nil, d.Notes, fmt.Errorf("%s: encoding the request: %w", a.info.name, err)
	}
	r, err := a.httpRequest(ctx, w, c)
	return r, d.Notes, err
}

// NewPoll renders the request that reads a job's state; its answer reads with ReadResponse.
func (a *API[Req, Resp, E]) NewPoll(ctx context.Context, id string, opts ...RequestOption) (*http.Request, error) {
	if a.jobs == nil {
		return nil, unsupported(a.info.name, "polling jobs")
	}
	return a.jobRequest(ctx, a.jobs.EncodePoll(id), opts)
}

// NewResult renders the request that reads a done job's outputs where a poll answers only its state
// (fal's queue); its answer reads with ReadResponse.
func (a *API[Req, Resp, E]) NewResult(ctx context.Context, id string, opts ...RequestOption) (*http.Request, error) {
	if a.results == nil {
		return nil, unsupported(a.info.name, "reading job results")
	}
	return a.jobRequest(ctx, a.results.EncodeResult(id), opts)
}

// NewCancel renders the request that cancels a job (or deletes a finished one); its answer reads with
// ReadCancelled.
func (a *API[Req, Resp, E]) NewCancel(ctx context.Context, id string, opts ...RequestOption) (*http.Request, error) {
	if a.cancels == nil {
		return nil, unsupported(a.info.name, "cancelling jobs")
	}
	return a.jobRequest(ctx, a.cancels.EncodeCancel(id), opts)
}

// NewList renders the request for a page of the account's jobs (q nil: the first page); its answer
// reads with ReadJobs.
func (a *API[Req, Resp, E]) NewList(ctx context.Context, q *neutral.JobQuery, opts ...RequestOption) (*http.Request, error) {
	if a.lists == nil {
		return nil, unsupported(a.info.name, "listing jobs")
	}
	if q == nil {
		q = &neutral.JobQuery{}
	}
	return a.jobRequest(ctx, a.lists.EncodeList(q), opts)
}

// NewContent renders the request for output index of a job, where the API serves outputs itself: the
// answer's body is the file (an error status reads with ReadError).
func (a *API[Req, Resp, E]) NewContent(ctx context.Context, id string, index int, opts ...RequestOption) (*http.Request, error) {
	if a.contents == nil {
		return nil, unsupported(a.info.name, "serving job content")
	}
	return a.jobRequest(ctx, a.contents.EncodeContent(id, index), opts)
}

func (a *API[Req, Resp, E]) jobRequest(ctx context.Context, w *wire.Outbound, opts []RequestOption) (*http.Request, error) {
	c, err := a.requestConfig(opts)
	if err != nil {
		return nil, err
	}
	return a.httpRequest(ctx, w, c)
}

func (a *API[Req, Resp, E]) requestConfig(opts []RequestOption) (*requestConfig, error) {
	c := &requestConfig{}
	for _, o := range opts {
		o.applyRequest(c)
	}
	if c.base == "" {
		return nil, fmt.Errorf("%s: no base URL (WithBaseURL)", a.info.name)
	}
	return c, a.view(&c.encodeConfig)
}

// view makes the model of an encoding the API's own view of it, with the overlay's and the caller's
// capabilities layered over it.
func (a *API[Req, Resp, E]) view(c *encodeConfig) error {
	m := c.enc.Model
	if m == nil {
		return nil
	}
	if m.Dialect != a.info.name {
		v, err := m.For(a.info.name)
		if err != nil {
			return fmt.Errorf("%s: %w", a.info.name, err)
		}
		m = v
	}
	m, err := layer(m, c.caps)
	if err != nil {
		return err
	}
	c.enc.Model = m
	return nil
}

// httpRequest turns an encoded request into an *http.Request: the base URL and the path joined by one
// slash, the codec's headers with the caller's after, the body read from the Outbound's segments (Body
// and GetBody each a new reader of them, ContentLength their length; nothing copied).
func (a *API[Req, Resp, E]) httpRequest(ctx context.Context, w *wire.Outbound, c *requestConfig) (*http.Request, error) {
	method := w.Method
	if method == "" {
		method = http.MethodPost
	}
	h := w.Headers
	if h == nil {
		h = http.Header{}
	}
	for k, vs := range c.header {
		h[k] = vs
	}
	r, err := http.NewRequestWithContext(ctx, method, JoinURL(c.base, w.Path), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", a.info.name, err)
	}
	r.Header = h
	w.Body.SetBody(r)
	return r, nil
}

// JoinURL joins a base URL and a path relative to it with exactly one slash, the base's own path kept:
// the URL of an upstream for a caller's request forwarded as it came (JoinURL(base, in.Path())), as
// NewRequest joins WithBaseURL and the request's path.
func JoinURL(base, path string) string { return wire.JoinURL(base, path) }

// DoubledSegment reports whether a path relative to a base URL starts with the segments the base's path
// ends with, so that JoinURL(base, path) would repeat them (https://host/v1 and v1/messages: /v1/v1/), and
// returns the repeated segments, unescaped, the longest run first. Segments are compared as the base
// escapes them, each unescaped on its own (tenant%2Fblue is one segment); a segment of path with a
// parameter ({model}) never repeats one. A base that does not parse repeats nothing.
func DoubledSegment(base, path string) ([]string, bool) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, false
	}
	bs, ps := escapedSegments(u.EscapedPath()), escapedSegments(path)
	for k := min(len(bs), len(ps)); k >= 1; k-- {
		if equalSegments(bs[len(bs)-k:], ps[:k]) {
			return ps[:k], true
		}
	}
	return nil, false
}

func equalSegments(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] || strings.ContainsAny(b[i], "{}") {
			return false
		}
	}
	return true
}

// escapedSegments splits an escaped URL path into its non-empty segments, each unescaped (a segment that
// does not unescape is kept as it is), without the query.
func escapedSegments(p string) []string {
	p, _, _ = strings.Cut(p, "?")
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s == "" {
			continue
		}
		if u, err := url.PathUnescape(s); err == nil {
			s = u
		}
		out = append(out, s)
	}
	return out
}

func ok2xx(status int) bool { return status >= 200 && status <= 299 }

// readBody reads a response body whole, at most max bytes (an error wrapping ErrBodyTooLarge past it,
// told by Content-Length before anything is allocated, else by reading one byte more), sized by
// ContentLength where known, and closes it.
func readBody(resp *http.Response, max int64) ([]byte, error) { return readBodyTo(resp, max, nil) }

// readBodyTo is readBody reading into dst's room where it is enough (a buffer read into before, given
// again), else into a new one.
func readBodyTo(resp *http.Response, max int64, dst []byte) ([]byte, error) {
	defer resp.Body.Close()
	if n := resp.ContentLength; n > 0 {
		if n > max {
			return nil, bodyTooLarge(max)
		}
		b := dst[:0]
		if int64(cap(b)) < n {
			b = make([]byte, n)
		}
		b = b[:n]
		if _, err := io.ReadFull(resp.Body, b); err != nil {
			return nil, err
		}
		return b, nil
	}
	b, err := readUpTo(resp.Body, max+1, dst)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, bodyTooLarge(max)
	}
	return b, nil
}

func bodyTooLarge(max int64) error { return fmt.Errorf("%w: over %d bytes", ErrBodyTooLarge, max) }

// readUpTo reads r to its end, or to limit bytes, into dst's room, grown as needed: what io.ReadAll of
// io.LimitReader(r, limit) reads, without their allocations but the buffer's.
func readUpTo(r io.Reader, limit int64, dst []byte) ([]byte, error) {
	b := dst[:0]
	if cap(b) == 0 {
		b = make([]byte, 0, 512)
	}
	for int64(len(b)) < limit {
		if len(b) == cap(b) {
			b = append(b, 0)[:len(b)]
		}
		room := b[len(b):cap(b)]
		if left := limit - int64(len(b)); int64(len(room)) > left {
			room = room[:left]
		}
		n, err := r.Read(room)
		b = b[:len(b)+n]
		if err == io.EOF {
			return b, nil
		}
		if err != nil {
			return b, err
		}
	}
	return b, nil
}

// readBodyLarge reads a whole answer's body as readBody does, or, with large events (WithLargeEvents),
// one over the event threshold as a skeleton (wire.ReadLargeBody), max then bounding the skeleton; the
// Large is nil where no string was spilled. A body at most the threshold is read as readBody reads it.
func readBodyLarge(resp *http.Response, max int64, lg *wire.LargeEvents, dst []byte) ([]byte, *wire.Large, error) {
	if lg == nil {
		b, err := readBodyTo(resp, max, dst)
		return b, nil, err
	}
	at := int64(lg.Event)
	if at <= 0 {
		at = wire.DefaultLargeEvent
	}
	at = min(at, max) // a body over the bound is a skeleton or refused, never held whole
	if n := resp.ContentLength; n >= 0 && n <= at {
		b, err := readBodyTo(resp, max, dst)
		return b, nil, err
	}
	defer resp.Body.Close()
	var head []byte
	if resp.ContentLength < 0 {
		var err error
		if head, err = readUpTo(resp.Body, at+1, dst); err != nil {
			return nil, nil, err
		}
		if int64(len(head)) <= at {
			if int64(len(head)) > max {
				return nil, nil, fmt.Errorf("%w: over %d bytes", ErrBodyTooLarge, max)
			}
			return head, nil, nil
		}
	}
	var r io.Reader = resp.Body
	if n := resp.ContentLength; n >= 0 {
		r = io.LimitReader(r, n) // what is past its length is not the body's, as readBody reads it
	}
	return wire.ReadLargeBody(head, r, resp.ContentLength, *lg, max)
}

// errorResponses are the responses DecodeError gives codecs to read.
var errorResponses = sync.Pool{New: func() any { return new(wire.Response) }}

func wireResponse(status int, h http.Header, body []byte) *wire.Response {
	if h == nil {
		h = http.Header{}
	}
	return &wire.Response{Status: status, Headers: h, Body: body}
}

// readHead reads an error response's body, at most max bytes, and closes it: the body whole, or, with
// the error that kept it from being read whole (one wrapping ErrBodyTooLarge for a body over max, told by
// Content-Length before reading where it is given; a failed read), the head that was read.
func readHead(resp *http.Response, max int64, dst []byte) ([]byte, error) {
	defer resp.Body.Close()
	if n := resp.ContentLength; n > 0 {
		over := n > max
		b := dst[:0]
		if int64(cap(b)) < min(n, max) {
			b = make([]byte, min(n, max))
		}
		b = b[:min(n, max)]
		k, err := io.ReadFull(resp.Body, b)
		switch {
		case err != nil:
			return b[:k], err
		case over:
			return b, fmt.Errorf("%w: over %d bytes", ErrBodyTooLarge, max)
		}
		return b, nil
	}
	b, err := readUpTo(resp.Body, max+1, dst)
	switch {
	case err != nil:
		return b[:min(int64(len(b)), max)], err
	case int64(len(b)) > max:
		return b[:max:max], fmt.Errorf("%w: over %d bytes", ErrBodyTooLarge, max)
	}
	return b, nil
}

// ReadError reads an error response (WithMaxBody bounds it) and closes it, into the dialect's neutral
// error, with the status, Meta from the headers, and Raw the body as it came. A body that cannot be read
// whole (larger than the bound, a failed read) gives an error of the status's kind whose Cause says why
// (errors.Is(err, ErrBodyTooLarge) holds for one over the bound) and whose Raw is the head read, marked
// RawTruncated.
func (a *API[Req, Resp, E]) ReadError(resp *http.Response, opts ...ReadOption) *neutral.Error {
	e := new(neutral.Error)
	a.ReadErrorTo(e, nil, resp, readOptions(opts).maxBody)
	return e
}

// ReadErrorTo is ReadError into e (all it held before given up), reading at most max bytes of the body
// (DefaultMaxBody where max is not positive) into buf's room where it is enough (a buffer read into
// before, given again), for a caller that reads many: it returns the buffer read into, for the next. The
// error's Raw is that buffer: not to be used once the buffer is read into again.
func (a *API[Req, Resp, E]) ReadErrorTo(e *neutral.Error, buf []byte, resp *http.Response, max int64) []byte {
	if max <= 0 {
		max = DefaultMaxBody
	}
	body, err := readHead(resp, max, buf)
	if err != nil {
		*e = neutral.Error{Kind: wire.KindOfStatus(resp.StatusCode), Status: resp.StatusCode, Origin: a.info.name,
			Message: "reading the error response: " + err.Error(), Meta: a.Meta(resp.Header), Cause: err,
			Raw: body, RawTruncated: true}
		return body
	}
	a.DecodeErrorTo(e, resp.StatusCode, resp.Header, body)
	return body
}

// DecodeError reads an error response the caller holds (status, headers, body) into the dialect's
// neutral error, with Meta from the headers and Raw the body itself (not copied). The error is the
// upstream's own, as it came: nothing in it is sanitised (see ErrorOf).
func (a *API[Req, Resp, E]) DecodeError(status int, h http.Header, body []byte) *neutral.Error {
	e := new(neutral.Error)
	a.DecodeErrorTo(e, status, h, body)
	return e
}

// DecodeErrorTo is DecodeError into e, all it held before given up: for a caller that keeps one, which
// then allocates none where the dialect decodes into it (wire.ErrorDecoderTo; else the error decoded is
// copied into e).
func (a *API[Req, Resp, E]) DecodeErrorTo(e *neutral.Error, status int, h http.Header, body []byte) {
	// the response the codec reads, from a pool: no codec keeps it past the call (it keeps its body's
	// bytes and its headers, which are the caller's, not it)
	w := errorResponses.Get().(*wire.Response)
	if h == nil {
		h = http.Header{}
	}
	*w = wire.Response{Status: status, Headers: h, Body: body}
	if d, ok := a.codec.(wire.ErrorDecoderTo); ok {
		d.DecodeErrorTo(e, w)
	} else if got := a.codec.DecodeError(w); got != nil {
		*e = *got
	} else {
		*e = neutral.Error{Kind: wire.KindOfStatus(status), Message: string(body), Origin: a.info.name}
	}
	*w = wire.Response{}
	errorResponses.Put(w)
	if e.Status == 0 {
		e.Status = status
	}
	e.Meta = a.Meta(h)
	e.Raw, e.RawTruncated = body, false
}

// ReadResponse reads a whole answer (a response, or a job's state for a poll or result; WithMaxBody
// bounds it) and closes the body. An error status (not 2xx) is a *neutral.Error (errors.As) with its
// Meta filled.
func (a *API[Req, Resp, E]) ReadResponse(resp *http.Response, opts ...ReadOption) (*Resp, error) {
	body, err := a.readOK(resp, opts)
	if err != nil {
		return nil, err
	}
	return a.DecodeResponse(resp.Header, body)
}

// DecodeResponse decodes a whole 2xx answer the caller holds (its headers, which some APIs tell usage
// in, and its body). An answer that reports an error where a response was due (a 2xx body whose status
// member names a failure) is an error wrapping that *neutral.Error, its Raw the body.
func (a *API[Req, Resp, E]) DecodeResponse(h http.Header, body []byte) (*Resp, error) {
	r, err := a.codec.DecodeResponse(wireResponse(http.StatusOK, h, body))
	if err != nil {
		var ne *neutral.Error
		if errors.As(err, &ne) && ne.Raw == nil {
			ne.Raw = body // an error the answer reports (a 2xx body naming a failure)
		}
		return nil, fmt.Errorf("%s: decoding the response: %w", a.info.name, err)
	}
	return r, nil
}

// readOK reads a 2xx answer's body whole; an error status is the *neutral.Error ReadError makes.
func (a *API[Req, Resp, E]) readOK(resp *http.Response, opts []ReadOption) ([]byte, error) {
	if !ok2xx(resp.StatusCode) {
		return nil, a.ReadError(resp, opts...)
	}
	body, err := readBody(resp, readOptions(opts).maxBody)
	if err != nil {
		return nil, fmt.Errorf("%s: reading the response: %w", a.info.name, err)
	}
	return body, nil
}

// ReadCancelled reads the answer to a cancel (NewCancel); an answer that names no job gets no ID.
func (a *API[Req, Resp, E]) ReadCancelled(resp *http.Response, opts ...ReadOption) (*neutral.Cancellation, error) {
	if a.cancels == nil {
		resp.Body.Close()
		return nil, unsupported(a.info.name, "cancelling jobs")
	}
	body, err := a.readOK(resp, opts)
	if err != nil {
		return nil, err
	}
	return a.cancels.DecodeCancelled(wireResponse(resp.StatusCode, resp.Header, body))
}

// ReadJobs reads a page of jobs (NewList).
func (a *API[Req, Resp, E]) ReadJobs(resp *http.Response, opts ...ReadOption) (*neutral.JobPage, error) {
	if a.lists == nil {
		resp.Body.Close()
		return nil, unsupported(a.info.name, "listing jobs")
	}
	body, err := a.readOK(resp, opts)
	if err != nil {
		return nil, err
	}
	return a.lists.DecodeJobs(wireResponse(resp.StatusCode, resp.Header, body))
}
