package wire

import (
	"context"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/body"
)

// Outbound is an encoded request, as a codec renders it for the wire (EncodeRequest, and the requests of
// a job: poll, result, cancel, list, content): the method (POST when empty), the path, the headers and
// the body.
//
// Path is relative to the base URL the publisher documents for the dialect (what its official SDK takes
// as base_url, as the catalog's endpoints give it), with any query, and never repeats a segment that
// base carries: chat/completions under https://api.openai.com/v1, v1/messages under
// https://api.anthropic.com, v1beta/models/x:generateContent under
// https://generativelanguage.googleapis.com. Headers are keyed in canonical form
// (http.CanonicalHeaderKey); a list header (anthropic-beta) may come in several lines, each a
// comma-separated list.
//
// Ownership: Body aliases the neutral request's byte fields (a Media's Data, encoded as it is or as a
// lazy base64 segment) and whatever they alias in turn (an Inbound body a decoded request was read
// from). Nothing is copied. Those bytes must stay unchanged until the HTTP exchange is over, including
// every replay of the body through GetBody (a redirect, a retry, a signer hashing it). The body itself is
// immutable: any number of readers read the same bytes.
type Outbound struct {
	Method, Path string
	Headers      http.Header
	Body         body.Body
}

// HTTPRequest is the request for the upstream at base: the method (POST when empty), base and Path
// joined as JoinURL joins them, the headers (the map itself, not a copy; an empty one when nil) and the
// body: Body a reader of it, GetBody a new reader for each call, ContentLength its length (the empty
// body is http.NoBody).
func (o *Outbound) HTTPRequest(ctx context.Context, base string) (*http.Request, error) {
	method := o.Method
	if method == "" {
		method = http.MethodPost
	}
	r, err := http.NewRequestWithContext(ctx, method, JoinURL(base, o.Path), nil)
	if err != nil {
		return nil, err
	}
	if o.Headers != nil {
		r.Header = o.Headers
	}
	o.Body.SetBody(r)
	return r, nil
}

// JoinURL joins a base URL and a path relative to it with exactly one slash, the base's own path kept.
func JoinURL(base, path string) string {
	base = strings.TrimRight(base, "/")
	path = strings.TrimLeft(path, "/")
	if path == "" {
		return base
	}
	return base + "/" + path
}

// Inbound is a buffered request a caller sent, as DecodeRequest, Peek and the job decoders (DecodePoll,
// ...) read it: the method, the path relative to the dialect's base URL (as Outbound's, with its query),
// the headers in canonical form, and the body's bytes as received (or as the caller gave them).
//
// Ownership: Body belongs to the caller. A codec reads it and never writes it, and what it decodes
// aliases it: a multipart file's Media.Data is a subslice of Body, and Peek's model may share its memory.
// The caller must not change or reuse Body while the decoded request, or any Outbound encoded from it, is
// in use (until the HTTP exchange of that Outbound is over).
type Inbound struct {
	Method, Path string
	Headers      http.Header
	Body         []byte
}

// Inbound is the request as a server receives it: the same method, path and headers, and the body read
// into one buffer (Body.Flat: not copied when it is one byte segment). For tests and loopbacks that
// decode what was encoded.
func (o *Outbound) Inbound() *Inbound {
	return &Inbound{Method: o.Method, Path: o.Path, Headers: o.Headers, Body: o.Body.Flat()}
}
