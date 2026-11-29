package dialect

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// InboundError is a caller's request an API does not take before decoding it: 404 when no route of the
// dialect ends its path, 405 when one does for other methods (Allow), 400 when the query lacks what the
// route always carries or the body does not scan, 413 when the body is over the limit.
type InboundError struct {
	// Dialect is the dialect whose API refused the request.
	Dialect string
	Status  int
	Message string
	// Allow lists the methods the path is served with (405).
	Allow []string
}

func (e *InboundError) Error() string { return fmt.Sprintf("dialect: %d: %s", e.Status, e.Message) }

// Neutral is the error as a neutral error, to answer in the dialect (EncodeError).
func (e *InboundError) Neutral() *neutral.Error {
	kind := wire.KindOfStatus(e.Status)
	if e.Status == http.StatusMethodNotAllowed {
		kind = neutral.ErrNotFound
	}
	return &neutral.Error{Kind: kind, Status: e.Status, Message: e.Message, Origin: e.Dialect}
}

// Inbound is a caller's request to an API, read once: the route its path takes, the body, and what one
// scan of the body's top level tells (model, stream flag). The rest is read when asked for and kept:
// the credential, the session, the beta flags, the decoded request. It has methods only, so that nothing
// is read before it is known.
type Inbound[Req any] struct {
	info *info
	dec  interface {
		DecodeRequest(*wire.Inbound) (*Req, error)
	}
	lists wire.Lists
	r     *http.Request
	auths []catalog.Auth
	wire  wire.Inbound // Path: the route's part of the path, without the query
	op    Op
	start int // where the route's part of the escaped path starts
	// at, atSize: the body given by WithBodyAt; wire.Body is nil until load reads it whole
	at     io.ReaderAt
	atSize int64

	model     string
	stream    bool
	framing   neutral.StreamFraming // the framing the body asks for, where the dialect has several
	jsonArray bool
	jobID     string
	index     int

	credDone bool
	creds    []neutral.Credential
	sessDone bool
	sessions []neutral.Session
	betaDone bool
	betas    []string
	decoded  bool
	req      *Req
	reqErr   error
}

// Inbound reads a caller's request: it matches the path by its suffix against the paths the dialect
// serves (the gateway mounts the dialect wherever it likes), reads the body once (one allocation sized
// by Content-Length when known; WithMaxBody bounds it; WithBody gives bytes the caller holds instead, and
// WithBodyAt an io.ReaderAt it keeps the body in, which is scanned a window at a time and never held),
// and scans its top level once for the model and the stream flag (in the path for Gemini). A body that
// names model or stream twice is refused. Errors are *InboundError, but for WithBodyAt given to a dialect
// that cannot scan a body in place (an error wrapping errors.ErrUnsupported). r.Body is read and not closed;
// nothing of r is changed (its headers keep their credentials: see Credentials and StripCredentials).
func (a *API[Req, Resp, E]) Inbound(r *http.Request, opts ...InboundOption) (*Inbound[Req], error) {
	c := inboundConfig{maxBody: DefaultMaxBody}
	for _, o := range opts {
		c = o.applyInbound(c)
	}
	in, err := a.inbound(r, c)
	if ie, ok := err.(*InboundError); ok {
		ie.Dialect = a.info.name
	}
	return in, err
}

func (a *API[Req, Resp, E]) inbound(r *http.Request, c inboundConfig) (*Inbound[Req], error) {
	m, err := a.matchRoute(r)
	if err != nil {
		return nil, err
	}
	in := &Inbound[Req]{info: a.info, dec: a.codec, lists: a.lists, r: r, op: m.t.op, start: m.start,
		jsonArray: m.jsonArray, jobID: m.id, model: m.model, auths: defaultAuths}
	if c.authSet {
		in.auths = c.auths
	}
	escaped := r.URL.EscapedPath()
	in.wire = wire.Inbound{Method: r.Method, Path: escaped[m.start:], Headers: r.Header}
	switch {
	case c.hasBody && max(int64(len(c.body)), c.atSize) > c.maxBody:
		return nil, &InboundError{Status: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("the request body is over %d bytes", c.maxBody)}
	case c.at != nil:
		in.at, in.atSize = c.at, c.atSize
	case c.hasBody:
		in.wire.Body = c.body
	default:
		if in.wire.Body, err = readRequestBody(r, c.maxBody); err != nil {
			return nil, err
		}
	}
	switch in.op {
	case OpRequest:
		var p wire.Peek
		if in.at != nil {
			pa, ok := a.codec.(wire.PeekerAt)
			if !ok {
				return nil, unsupported(a.info.name, "reading a body through an io.ReaderAt")
			}
			p, err = pa.PeekAt(in.at, in.atSize)
		} else {
			p, err = a.codec.Peek(&in.wire)
		}
		if err != nil {
			return nil, &InboundError{Status: http.StatusBadRequest, Message: err.Error()}
		}
		in.model, in.stream, in.framing = p.Model, p.Stream, p.Framing
		if in.model == "" {
			in.model = m.model
		}
	case OpPoll, OpResult, OpCancel, OpContent:
		w, err := in.wireWithQuery()
		if err != nil {
			return nil, err
		}
		var id string
		ok := false
		switch in.op {
		case OpPoll:
			id, ok = a.jobs.DecodePoll(w)
		case OpResult:
			id, ok = a.results.DecodeResult(w)
		case OpCancel:
			id, ok = a.cancels.DecodeCancel(w)
		case OpContent:
			id, in.index, ok = a.contents.DecodeContent(w)
		}
		if ok {
			in.jobID = id
		}
		if in.jobID == "" {
			return nil, &InboundError{Status: http.StatusBadRequest, Message: "the request names no job"}
		}
	}
	return in, nil
}

// matchRoute finds the route the request's path ends with, requests before other operations.
func (a *API[Req, Resp, E]) matchRoute(r *http.Request) (match, error) {
	p := r.URL.EscapedPath()
	var allow []string
	queryMiss := false
	for _, t := range a.routeTable() {
		m, ok := t.matchPath(p)
		if !ok {
			continue
		}
		if t.method != r.Method {
			allow = appendNew(allow, t.method)
			continue
		}
		if !t.matchQuery(r.URL.RawQuery, &m) {
			queryMiss = true
			continue
		}
		return m, nil
	}
	switch {
	case queryMiss:
		return match{}, &InboundError{Status: http.StatusBadRequest, Message: r.URL.Path + " is served with another query"}
	case len(allow) > 0:
		return match{}, &InboundError{Status: http.StatusMethodNotAllowed, Allow: allow,
			Message: r.Method + " is not served at " + r.URL.Path}
	}
	return match{}, &InboundError{Status: http.StatusNotFound, Message: a.info.name + " serves nothing at " + r.URL.Path}
}

func appendNew(xs []string, x string) []string {
	for _, y := range xs {
		if y == x {
			return xs
		}
	}
	return append(xs, x)
}

// readRequestBody reads a request body whole: exactly Content-Length bytes where it is known, else up to
// max+1 to tell a body over the limit.
func readRequestBody(r *http.Request, max int64) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	tooLarge := func() error {
		return &InboundError{Status: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("the request body is over %d bytes", max)}
	}
	if n := r.ContentLength; n >= 0 {
		if n > max {
			return nil, tooLarge()
		}
		if n == 0 {
			return nil, nil
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r.Body, b); err != nil {
			return nil, &InboundError{Status: http.StatusBadRequest, Message: "reading the request body: " + err.Error()}
		}
		return b, nil
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		return nil, tooLarge()
	case err != nil:
		return nil, &InboundError{Status: http.StatusBadRequest, Message: "reading the request body: " + err.Error()}
	case int64(len(b)) > max:
		return nil, tooLarge()
	}
	return b, nil
}

// wireWithQuery is the wire request with the query (its credential parameters left out), as codecs
// decode it, its body read whole (load).
func (in *Inbound[Req]) wireWithQuery() (*wire.Inbound, error) {
	if err := in.load(); err != nil {
		return nil, err
	}
	w := in.wire
	if q := in.query(); q != "" {
		w.Path += "?" + q
	}
	return &w, nil
}

// load reads a body given by WithBodyAt whole, once: for what needs the whole request (decoding it).
func (in *Inbound[Req]) load() error {
	if in.at == nil || in.wire.Body != nil || in.atSize == 0 {
		return nil
	}
	b := make([]byte, in.atSize)
	if n, err := in.at.ReadAt(b, 0); int64(n) < in.atSize {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return fmt.Errorf("%s: reading the request body: %w", in.info.name, err)
	}
	in.wire.Body = b
	return nil
}

// query is the request's raw query without its credential parameters.
func (in *Inbound[Req]) query() string {
	if in.r.URL.RawQuery == "" {
		return ""
	}
	return queryWithout(in.r.URL.RawQuery, in.auths)
}

// Op is the operation the request asks for.
func (in *Inbound[Req]) Op() Op { return in.op }

// Model is the model a request names, as the dialect carries it (in the body, or in the path); empty for
// other operations.
func (in *Inbound[Req]) Model() string { return in.model }

// Stream reports whether the request asks for a stream, as the dialect carries it (the body's flag, the
// path for Gemini, a header for DashScope).
func (in *Inbound[Req]) Stream() bool { return in.stream }

// Framing is the framing the request asks its answer in: FramingNone for a whole answer, else the
// framing its body chooses where the dialect has several (OpenAI speech's raw bytes or events), a Gemini
// stream asked for without alt=sse as one JSON array (FramingJSONArray), else the dialect's events. Give
// it to DescribeStream (WithFraming) where the request's neutral form cannot say it.
func (in *Inbound[Req]) Framing() neutral.StreamFraming {
	switch {
	case !in.stream:
		return neutral.FramingNone
	case in.jsonArray:
		return neutral.FramingJSONArray
	case in.framing != neutral.FramingNone:
		return in.framing
	}
	return neutral.FramingEvents
}

// JobID is the job a poll, result, cancel or content download names.
func (in *Inbound[Req]) JobID() string { return in.jobID }

// Index is the output a content download asks for.
func (in *Inbound[Req]) Index() int { return in.index }

// Body is the request body as it came; it must not be changed (patch.Patch.Request edits a copy). For a
// body given by WithBodyAt it is nil until something read it whole (Decode); BodyAt gives it.
func (in *Inbound[Req]) Body() []byte { return in.wire.Body }

// BodyAt is the body WithBodyAt gave: its source and size, for patch.Patch.RequestAt; ok false for a body
// in memory (Body).
func (in *Inbound[Req]) BodyAt() (src io.ReaderAt, size int64, ok bool) {
	return in.at, in.atSize, in.at != nil
}

// Path is the request's path relative to the dialect's base URL, escaped, with its query less every
// credential parameter (Credentials): where to send the request on in the same dialect. It is computed;
// the request's URL is not changed.
func (in *Inbound[Req]) Path() string {
	p := in.wire.Path
	if q := in.query(); q != "" {
		p += "?" + q
	}
	return p
}

// Decode decodes the whole request, once; for crossing dialects or inspecting the content. The request
// may alias the body (a multipart file's data is a subslice of it, not a copy): the body must not change
// while the request, or a request encoded from it, is in use.
func (in *Inbound[Req]) Decode() (*Req, error) {
	if !in.decoded {
		in.decoded = true
		if in.op != OpRequest {
			in.reqErr = fmt.Errorf("%s: a %s names no request to decode", in.info.name, in.op)
		} else {
			w, err := in.wireWithQuery()
			if err != nil {
				in.reqErr = err
				return nil, err
			}
			in.req, in.reqErr = in.dec.DecodeRequest(w)
			if in.reqErr != nil {
				in.reqErr = &neutral.Error{Kind: neutral.ErrInvalidRequest, Status: http.StatusBadRequest, Message: in.reqErr.Error(), Origin: in.info.name}
			}
		}
	}
	return in.req, in.reqErr
}

// ListQuery is what a list asks for.
func (in *Inbound[Req]) ListQuery() (*neutral.JobQuery, error) {
	if in.op != OpList || in.lists == nil {
		return nil, fmt.Errorf("%s: not a list", in.info.name)
	}
	w, err := in.wireWithQuery()
	if err != nil {
		return nil, err
	}
	q, ok := in.lists.DecodeList(w)
	if !ok {
		return nil, &InboundError{Status: http.StatusBadRequest, Message: "not a list request"}
	}
	return q, nil
}

// Betas are the members of the dialect's protocol list header (anthropic-beta), every line split at
// commas; nil where the dialect has none or the request sends none.
func (in *Inbound[Req]) Betas() []string {
	if !in.betaDone {
		in.betaDone = true
		if in.info.betaHeader != "" && len(in.r.Header[in.info.betaHeader]) > 0 {
			in.betas = wire.HeaderList(in.r.Header, in.info.betaHeader)
		}
	}
	return in.betas
}

// ---------------------------------------------------------------- credentials

// Credentials are discovered, selected and removed apart: Credentials lists every credential the request
// carries; Credential picks one by the order WithAuth gives (a default order without it); StripCredentials
// removes them all from a header set the caller sends on, and Path leaves them out of the query. Nothing
// here changes the caller's request: its headers and URL stay as they came, so that a signature over
// them can still be verified (Request).

// defaultAuths is the order Credential picks in without WithAuth: every way a catalog site uses but
// jwt_hs256, signatures first (a signed request's Authorization is its credential, whatever other key
// it carries). It is a default, not a protocol fact: a gateway that prefers x-api-key says so with
// WithAuth.
var defaultAuths = []catalog.Auth{
	{Kind: "aws_sigv4"}, {Kind: "volc_signature"}, {Kind: "header", Name: "Authorization", Scheme: "Key"},
	{Kind: "bearer"}, {Kind: "header", Name: "X-Api-Key"}, {Kind: "header", Name: "X-Goog-Api-Key"},
	{Kind: "query", Name: "key"}, {Kind: "query", Name: "access_token"},
}

// signatureSchemes are the Authorization schemes of the signing auth kinds.
var signatureSchemes = map[string]string{
	"aws_sigv4":      "AWS4-HMAC-SHA256",
	"volc_signature": "HMAC-SHA256",
}

const (
	headerAuthorization = "Authorization"
	// headerAmzSecurityToken carries the session token of temporary AWS credentials beside a SigV4
	// signature (https://docs.aws.amazon.com/IAM/latest/UserGuide/create-signed-request.html, checked
	// 2026-11-19): a secret of the caller's, removed with the credentials.
	headerAmzSecurityToken = "X-Amz-Security-Token"
	// headerVolcSecurityToken carries the STS token beside a Volcengine signature (package auth's
	// Volcengine signer sends it so): removed with the credentials.
	headerVolcSecurityToken = "X-Security-Token"
)

// keyHeaders are the headers that carry a key as they are, canonical, besides those WithAuth names.
var keyHeaders = []string{"X-Api-Key", "X-Goog-Api-Key"}

// keyParams are the query parameters that carry a key, besides those WithAuth names.
var keyParams = []string{"key", "access_token"}

// Request is the caller's request as it came, unchanged (its headers still carry the credentials, for
// verifying a signature against them).
func (in *Inbound[Req]) Request() *http.Request { return in.r }

// Credentials lists every credential the request carries, in the order: the Authorization header's
// (each line), the key headers (x-api-key, x-goog-api-key, then those WithAuth names), the query's key
// parameters (key, access_token, then those WithAuth names) in their order in the query. An
// Authorization value is read by its scheme: AWS4-HMAC-SHA256 (aws_sigv4) and HMAC-SHA256
// (volc_signature) give the access key and scope their Credential names; Bearer gives the token
// (jwt_hs256 instead, with the iss as Value, where WithAuth lists jwt_hs256 and the token is an HS256
// JSON Web Token); Key gives the key (kind header); a value without a scheme is a bearer token; another
// scheme is listed as kind header with the whole value. A header way WithAuth names with a scheme and a
// separator (Authorization: Bearer;<token>) is read by them first. A header_pair way WithAuth names is one
// credential when both its headers carry a value (Name and Value the first, SecondName and SecondValue the
// second), none when either is missing or empty. Values are not checked.
func (in *Inbound[Req]) Credentials() []neutral.Credential {
	if !in.credDone {
		in.credDone = true
		in.creds = discoverCredentials(in.auths, in.r)
	}
	return in.creds
}

// Credential is the credential the caller authenticated with by the default selection: the first of the
// ways WithAuth lists, in its order, that the request carries (without WithAuth, the default order:
// aws_sigv4, volc_signature, Authorization Key, bearer, x-api-key, x-goog-api-key, the query parameters
// key and access_token). ok is false when it carries none of them. It is not checked.
func (in *Inbound[Req]) Credential() (neutral.Credential, bool) {
	cs := in.Credentials()
	for _, a := range in.auths {
		for _, c := range cs {
			if matchesAuth(c, a) {
				return c, true
			}
		}
	}
	return neutral.Credential{}, false
}

// matchesAuth reports whether a discovered credential is of a catalog way to authenticate.
func matchesAuth(c neutral.Credential, a catalog.Auth) bool {
	switch a.Kind {
	case "bearer", "aws_sigv4", "volc_signature", "jwt_hs256":
		return c.Kind == a.Kind
	case "header":
		return c.Kind == "header" && c.Name == a.Name && strings.EqualFold(c.Scheme, a.Scheme) // a.Name canonical (WithAuth)
	case "header_pair":
		return c.Kind == "header_pair" && c.Name == a.Name && c.SecondName == a.SecondName // names canonical (WithAuth)
	case "query":
		return c.Kind == "query" && c.Name == a.Name
	}
	return false
}

// StripCredentials deletes from h, a header set the caller sends on (a copy of the request's, or one it
// builds), every header a credential may come in, whatever it holds and whether or not it reads as one:
// Authorization, x-api-key, x-goog-api-key, the headers WithAuth names (both of a header_pair's, even
// where only one came or one is empty), and the session tokens that go
// with a signature (X-Amz-Security-Token, X-Security-Token), whatever WithAuth selects; other spellings of
// their names too. The request's own headers are not changed.
func (in *Inbound[Req]) StripCredentials(h http.Header) {
	delHeader(h, headerAuthorization)
	for _, n := range keyHeaders {
		delHeader(h, n)
	}
	delHeader(h, headerAmzSecurityToken)
	delHeader(h, headerVolcSecurityToken)
	for _, a := range in.auths {
		switch {
		case a.Kind == "header" && a.Name != "":
			delHeader(h, a.Name)
		case a.Kind == "header_pair":
			// both halves, whether or not they read as a pair (one missing, one empty)
			if a.Name != "" {
				delHeader(h, a.Name)
			}
			if a.SecondName != "" {
				delHeader(h, a.SecondName)
			}
		}
	}
}

// credentialParam reports whether a query parameter's name (as written, escaped) is one a credential may
// come in: key, access_token, or one WithAuth names; a name that does not unescape is compared as written.
func credentialParam(auths []catalog.Auth, raw string) (string, bool) {
	k, err := url.QueryUnescape(raw)
	if err != nil {
		k = raw
	}
	if slices.Contains(keyParams, k) {
		return k, true
	}
	for _, a := range auths {
		if a.Kind == "query" && a.Name == k {
			return k, true
		}
	}
	return k, false
}

func discoverCredentials(auths []catalog.Auth, r *http.Request) []neutral.Credential {
	var out []neutral.Credential
	jwt := false
	for _, a := range auths {
		jwt = jwt || a.Kind == "jwt_hs256"
	}
	h := r.Header
	for _, v := range h[headerAuthorization] {
		v = strings.TrimSpace(v)
		if c, ok := configuredScheme(auths, headerAuthorization, v); ok {
			out = append(out, c) // a scheme the caller's auth names, with its own separator (Bearer;<token>)
			continue
		}
		if c, ok := authorization(v, jwt); ok {
			out = append(out, c)
		}
	}
	for _, n := range keyHeaders {
		scheme, sep := headerWay(auths, n)
		out = appendKeyHeader(out, h, n, scheme, sep)
	}
	for _, a := range auths { // names canonical (WithAuth)
		switch {
		case a.Kind == "header" && a.Name != "" && a.Name != headerAuthorization && !slices.Contains(keyHeaders, a.Name):
			out = appendKeyHeader(out, h, a.Name, a.Scheme, a.Separator)
		case a.Kind == "header_pair" && a.Name != "" && a.SecondName != "":
			first, second := headerValue(h, a.Name), headerValue(h, a.SecondName)
			if first != "" && second != "" {
				out = append(out, neutral.Credential{Kind: "header_pair", In: neutral.InHeader, Name: a.Name, Value: first,
					SecondName: a.SecondName, SecondValue: second})
			}
		}
	}
	if q := r.URL.RawQuery; q != "" {
		for part := range strings.SplitSeq(q, "&") {
			rk, rv, _ := strings.Cut(part, "=")
			k, ok := credentialParam(auths, rk)
			if !ok {
				continue
			}
			v, err := url.QueryUnescape(rv)
			if err != nil {
				v = rv // a value that does not unescape is listed as written
			}
			if v != "" {
				out = append(out, neutral.Credential{Kind: "query", In: neutral.InQuery, Name: k, Value: v})
			}
		}
	}
	return out
}

// appendKeyHeader appends the keys a header carries: as they are, or after the scheme word (and the
// separator, where the way names one) the way names (a value with another scheme, or none, is listed
// whole, without one).
func appendKeyHeader(out []neutral.Credential, h http.Header, name, scheme, sep string) []neutral.Credential {
	for _, v := range h[name] {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		c := neutral.Credential{Kind: "header", In: neutral.InHeader, Name: name, Value: v}
		if scheme != "" {
			if sc, rest, ok := cutNamedScheme(v, scheme, sep); ok {
				c.Scheme, c.Value = sc, rest
			}
		}
		out = append(out, c)
	}
	return out
}

// headerWay is the scheme and separator the caller's auth names for a header (kind header, the name
// given; names canonical, WithAuth), or none.
func headerWay(auths []catalog.Auth, name string) (scheme, sep string) {
	for _, a := range auths {
		if a.Kind == "header" && a.Name == name && a.Scheme != "" {
			return a.Scheme, a.Separator
		}
	}
	return "", ""
}

// configuredScheme reads a header value by a header way the caller's auth names with a scheme and a
// separator of its own (kind header, the name given): the scheme as written and the key after the
// separator. A way without a separator is left to the generic reading.
func configuredScheme(auths []catalog.Auth, name, v string) (neutral.Credential, bool) {
	for _, a := range auths {
		if a.Kind != "header" || a.Name != name || a.Scheme == "" || a.Separator == "" {
			continue
		}
		if sc, rest, ok := cutNamedScheme(v, a.Scheme, a.Separator); ok {
			return neutral.Credential{Kind: "header", In: neutral.InHeader, Name: name, Scheme: sc, Value: rest}, true
		}
	}
	return neutral.Credential{}, false
}

// cutNamedScheme splits a value at a scheme word named by a way: with sep, the scheme (any case) then sep
// then the key; without, the scheme then one or more spaces or tabs (cutScheme). ok is false for another
// scheme or an empty key.
func cutNamedScheme(v, scheme, sep string) (sc, rest string, ok bool) {
	if sep == "" {
		sc, rest, ok = cutScheme(v)
		return sc, rest, ok && strings.EqualFold(sc, scheme) && rest != ""
	}
	n := len(scheme)
	if len(v) <= n || !strings.EqualFold(v[:n], scheme) || !strings.HasPrefix(v[n:], sep) {
		return "", "", false
	}
	rest = strings.TrimSpace(v[n+len(sep):])
	return v[:n], rest, rest != ""
}

// headerValue is a header's first non-empty value, trimmed, under its canonical name, else under any
// other spelling of it (in name order, so the choice is the same every time); "" where it has none.
func headerValue(h http.Header, name string) string {
	for _, v := range h[name] {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	var others []string
	for k := range h {
		if k != name && strings.EqualFold(k, name) {
			others = append(others, k)
		}
	}
	slices.Sort(others)
	for _, k := range others {
		for _, v := range h[k] {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return ""
}

// cutScheme splits an authorization value at its first space or tab (RFC 9110 section 11.4 allows one or
// more of either after the scheme), the rest trimmed.
func cutScheme(v string) (scheme, rest string, ok bool) {
	i := strings.IndexAny(v, " \t")
	if i < 0 {
		return v, "", false
	}
	return v[:i], strings.TrimSpace(v[i+1:]), true
}

// authorization reads an Authorization value by its scheme.
func authorization(v string, jwt bool) (neutral.Credential, bool) {
	c := neutral.Credential{In: neutral.InHeader, Name: headerAuthorization}
	if v == "" {
		return c, false
	}
	scheme, rest, ok := cutScheme(v)
	switch {
	case !ok:
		// a token sent without its scheme word
		c.Kind, c.Value = "bearer", v
	case scheme == signatureSchemes["aws_sigv4"] || scheme == signatureSchemes["volc_signature"]:
		c.Kind, c.Scheme = "aws_sigv4", scheme
		if scheme == signatureSchemes["volc_signature"] {
			c.Kind = "volc_signature"
		}
		for f := range strings.SplitSeq(rest, ",") {
			if k, val, _ := strings.Cut(strings.TrimSpace(f), "="); k == "Credential" {
				c.Value, c.Scope, _ = strings.Cut(val, "/")
			}
		}
		if c.Value == "" {
			return c, false // a signature naming no access key: not a credential to select (still stripped)
		}
	case strings.EqualFold(scheme, "Bearer"):
		if rest == "" {
			return c, false
		}
		c.Kind, c.Scheme, c.Value = "bearer", scheme, rest
		if jwt {
			if iss, ok := jwtIssuer(rest); ok {
				c.Kind, c.Value = "jwt_hs256", iss
			}
		}
	case rest == "":
		return c, false
	default:
		// Key (the catalog's header auth with a scheme), or another scheme, kept whole
		c.Kind, c.Scheme, c.Value = "header", scheme, rest
		if !strings.EqualFold(scheme, "Key") {
			c.Value = v
		}
	}
	return c, true
}

// queryWithout is a raw query without the parameters a credential may come in (credentialParam),
// whatever they hold; the others as they came.
func queryWithout(q string, auths []catalog.Auth) string {
	if q == "" {
		return q
	}
	var b strings.Builder
	dropped := false
	for part := range strings.SplitSeq(q, "&") {
		k, _, _ := strings.Cut(part, "=")
		if _, ok := credentialParam(auths, k); ok {
			dropped = true
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		b.WriteString(part)
	}
	if !dropped {
		return q
	}
	return b.String()
}

// delHeader deletes a header under its canonical name and any other spelling of it.
func delHeader(h http.Header, canonical string) {
	delete(h, canonical)
	for k := range h {
		if len(k) == len(canonical) && strings.EqualFold(k, canonical) {
			delete(h, k)
		}
	}
}

// jwtIssuer reads the iss of a JSON Web Token signed with HS256, without checking the signature.
func jwtIssuer(token string) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", false
	}
	var header struct {
		Alg string `json:"alg"`
	}
	var payload struct {
		Iss string `json:"iss"`
	}
	hb, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	pb, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	if err1 != nil || err2 != nil || json.Unmarshal(hb, &header) != nil || json.Unmarshal(pb, &payload) != nil {
		return "", false
	}
	return payload.Iss, header.Alg == "HS256" && payload.Iss != ""
}

// ---------------------------------------------------------------- sessions

// Session headers, canonical. Most are client conventions observed on the wire, not protocol facts;
// where a publisher documents one it is cited.
const (
	// Claude Code 2.1 and later sends X-Claude-Code-Session-Id, the same value as the session_id in its
	// metadata.user_id.
	headerClaudeCodeSession = "X-Claude-Code-Session-Id"
	// Codex sends session_id (and conversation_id in other versions).
	headerCodexSession      = "Session_id"
	headerCodexConversation = "Conversation_id"
	// X-Session-Id is common among clients; OpenRouter documents it (and the body's session_id, which
	// wins over it) as the key it groups a conversation's requests by across turns and routes them
	// stickily with, at most 256 characters
	// (https://openrouter.ai/docs/guides/best-practices/prompt-caching, checked 2026-11-19).
	headerSessionID = "X-Session-Id"
	// xAI documents x-grok-conv-id: it "routes requests with the same conversation ID to the same
	// server" (https://docs.x.ai/developers/advanced-api-usage/prompt-caching/maximizing-cache-hits,
	// checked 2026-11-18). Its purpose there is cache affinity, but what it carries is a conversation's
	// id, so it is a conversation candidate.
	headerGrokConversation = "X-Grok-Conv-Id"
)

// DefaultMaxSessionID is the longest id Session takes by its default profile; a longer one is passed
// over. SessionCandidates bounds nothing.
const DefaultMaxSessionID = 256

// SessionCandidates lists every session id the request carries, unfiltered (neither trimmed nor bounded:
// the caller bounds them), each with where it came and what it identifies, in this order: the body's
// metadata.session_id; the session inside an Anthropic metadata.user_id (Claude Code 2.1 and later send
// user_id as a JSON string {"device_id","account_uuid","session_id"}; older Claude Code sends
// user_<hash>_account_<uuid>_session_<uuid>, split at the last _session_); the body's session_id
// (OpenRouter); the headers X-Claude-Code-Session-Id, Session_id (Codex), X-Session-Id, X-Grok-Conv-Id
// (xAI), Conversation_id (Codex) — all of these conversation ids; then the body's prompt_cache_key, a
// cache-affinity key (OpenAI documents it as the key it routes similar requests by to raise cache hits;
// Codex sets it to the conversation id, other clients choose other granularities). Each dialect looks in
// the body only where its requests carry these. An id is never made up: no hashing, no fallback to the
// whole user_id. Empty values are left out.
func (in *Inbound[Req]) SessionCandidates() []neutral.Session {
	if !in.sessDone {
		in.sessDone = true
		in.sessions = in.findSessions(false).all
		if in.sessions == nil {
			in.sessions = []neutral.Session{}
		}
	}
	return in.sessions
}

// Session is a session id picked by a default profile, a convenience and not a protocol fact: the first
// of SessionCandidates, in their order, that is not empty once spaces are trimmed and is at most
// DefaultMaxSessionID bytes (conversation ids come before the cache-affinity key). A gateway with its
// own precedence or bound picks from SessionCandidates. ok is false when none qualifies.
func (in *Inbound[Req]) Session() (neutral.Session, bool) {
	if !in.sessDone {
		f := in.findSessions(true) // the first that qualifies, without listing the rest
		return f.one, f.n == 1
	}
	for _, c := range in.sessions {
		if c, ok := defaultSession(c); ok {
			return c, true
		}
	}
	return neutral.Session{}, false
}

// defaultSession is a candidate as the default profile takes it, trimmed; false when it does not qualify.
func defaultSession(c neutral.Session) (neutral.Session, bool) {
	c.ID = strings.TrimSpace(c.ID)
	return c, c.ID != "" && len(c.ID) <= DefaultMaxSessionID
}

// maxSessionMember is the largest top-level member sessionMembersAt copies out of a body read through an
// io.ReaderAt: a larger one names no session id that the default profile (256 bytes) or any client
// convention would take.
const maxSessionMember = 64 << 10

// sessionMembersAt gives take the top-level members of a body read through src that may carry a session
// id (each copied, up to maxSessionMember bytes), scanning it a window at a time.
func sessionMembersAt(src io.ReaderAt, size int64, take func(m jsonscan.Member, v []byte)) {
	w := jsonscan.NewWindow(src, size)
	defer w.Release()
	it := w.Members(0)
	for {
		m, ok := it.Next()
		if !ok {
			return
		}
		if !(m.Is("metadata") || m.Is("session_id") || m.Is("prompt_cache_key")) || m.End-m.Start > maxSessionMember {
			continue
		}
		v, err := w.Append(nil, m.Start, m.End)
		if err != nil {
			return
		}
		take(jsonscan.Member{Key: m.Key}, v)
	}
}

// findSessions lists the candidates in order; first: only up to the first the default profile takes.
func (in *Inbound[Req]) findSessions(first bool) sessionFinder {
	places := in.info.sessions
	var metaSession, userID, sessionID, cacheKey []byte
	take := func(m jsonscan.Member, v []byte) {
		switch {
		case places.Metadata && m.Is("metadata"):
			metaSession, _ = jsonscan.Find(v, "session_id")
			userID, _ = jsonscan.Find(v, "user_id")
		case places.SessionID && m.Is("session_id"):
			sessionID = v
		case places.CacheKey && m.Is("prompt_cache_key"):
			cacheKey = v
		}
	}
	switch {
	case !places.Metadata && !places.SessionID && !places.CacheKey:
	case in.at != nil && in.wire.Body == nil:
		sessionMembersAt(in.at, in.atSize, take)
	case len(in.wire.Body) > 0:
		it := jsonscan.Open(in.wire.Body)
		for {
			m, ok := it.Next()
			if !ok {
				break
			}
			take(m, in.wire.Body[m.Start:m.End])
		}
	}
	f := sessionFinder{first: first}
	h := in.r.Header
	_ = f.body(metaSession, "metadata.session_id", neutral.SessionConversation, jsonString) ||
		f.body(userID, "metadata.user_id", neutral.SessionConversation, userSession) ||
		f.body(sessionID, "session_id", neutral.SessionConversation, jsonString) ||
		f.header(h, headerClaudeCodeSession) || f.header(h, headerCodexSession) || f.header(h, headerSessionID) ||
		f.header(h, headerGrokConversation) || f.header(h, headerCodexConversation) ||
		f.body(cacheKey, "prompt_cache_key", neutral.SessionCacheAffinity, jsonString)
	return f
}

// sessionFinder collects candidates; first: it keeps only the first the default profile takes, in an
// array of its own, and stops there.
type sessionFinder struct {
	first bool
	one   neutral.Session // trimmed
	n     int
	all   []neutral.Session
}

// add adds a candidate; true when the search can stop.
func (f *sessionFinder) add(c neutral.Session) bool {
	if !f.first {
		f.all = append(f.all, c)
		return false
	}
	if c, ok := defaultSession(c); ok {
		f.one, f.n = c, 1
		return true
	}
	return false
}

func (f *sessionFinder) body(v []byte, name string, kind neutral.SessionKind, read func([]byte) string) bool {
	if v == nil {
		return false
	}
	if id := read(v); id != "" {
		return f.add(neutral.Session{ID: id, In: neutral.InBody, Name: name, Kind: kind})
	}
	return false
}

func (f *sessionFinder) header(h http.Header, name string) bool {
	for _, v := range h[name] {
		if v != "" && f.add(neutral.Session{ID: v, In: neutral.InHeader, Name: name, Kind: neutral.SessionConversation}) {
			return true
		}
	}
	return false
}

// jsonString is a JSON string value's text; empty for anything else.
func jsonString(v []byte) string {
	v = bytes.TrimSpace(v)
	if len(v) < 2 || v[0] != '"' {
		return ""
	}
	s, _ := jsonscan.String(v)
	return s
}

// userSession is the session a Claude Code metadata.user_id (the JSON string token as written) carries:
// the session_id of the JSON object it holds (Claude Code 2.1 and later), else what follows the last
// _session_ of user_<hash>_account_<uuid>_session_<uuid> (earlier versions); empty otherwise. It reads
// the token in place, allocating only the id.
func userSession(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return ""
	}
	s := bytes.TrimSpace(raw[1 : len(raw)-1])
	if bytes.HasPrefix(s, []byte("{")) {
		const key = `\"session_id\"`
		if i := bytes.Index(s, []byte(key)); i >= 0 {
			rest := bytes.TrimLeft(s[i+len(key):], " ")
			if bytes.HasPrefix(rest, []byte(":")) {
				rest = bytes.TrimLeft(rest[1:], " ")
				if v, ok := bytes.CutPrefix(rest, []byte(`\"`)); ok {
					if j := bytes.IndexByte(v, '\\'); j >= 0 && bytes.HasPrefix(v[j:], []byte(`\"`)) {
						return string(v[:j]) // an id without escapes, ended by the escaped quote
					}
				}
			}
		}
		// escapes inside the id, or another layout: decode it whole
		var x struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(jsonString(raw)), &x) != nil {
			return ""
		}
		return x.SessionID
	}
	if bytes.HasPrefix(s, []byte("user_")) && bytes.IndexByte(s, '\\') < 0 {
		if i := bytes.LastIndex(s, []byte("_session_")); i >= 0 {
			return string(s[i+len("_session_"):])
		}
	}
	return ""
}
