package dialect

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The paths an API serves are read from its codec: it renders probe requests (EncodeRequest, and
// EncodePoll, EncodeResult, EncodeCancel, EncodeList, EncodeContent where it has them) whose model and job
// id are sentinels, and the method and path it renders, sentinels turned into parameters, are where that
// operation is served, relative to the dialect's base URL. No path is written down here.

const (
	probeModel = "awprobemodel0"
	probeID    = "awprobeid0"
)

// Op is the operation a caller's request asks of an endpoint.
type Op string

const (
	// OpRequest is a request the dialect decodes: a generation, a job's creation, or any operation of a
	// files or batches API, whose request type carries the operation.
	OpRequest Op = "request"
	// OpPoll reads a job's state; answer with EncodeResponse.
	OpPoll Op = "poll"
	// OpResult reads a done job's outputs where a poll answers only its state; answer with
	// EncodeResponse.
	OpResult Op = "result"
	// OpCancel cancels or deletes a job; answer with EncodeCancelled.
	OpCancel Op = "cancel"
	// OpList lists jobs (Inbound.ListQuery); answer with EncodeJobs.
	OpList Op = "list"
	// OpContent downloads a job's output (Inbound.JobID, Index); answer with the file.
	OpContent Op = "content"
)

const (
	paramModel = "model"
	paramID    = "id"
)

// segment is one path segment of a route: a literal, or a parameter with the text around it in the
// segment (models/{model}:generateContent has the segment "{model}:generateContent").
type segment struct {
	lit            string
	param          string
	prefix, suffix string
}

// route is where one operation is served: a method, a path relative to the dialect's base URL, the query
// parameters it always carries with their values (Action=..., alt=sse), and the query parameters that
// carry a parameter (file_id -> id).
type route struct {
	op     Op
	method string
	segs   []segment
	query  [][2]string
	params [][2]string
}

func (t *route) key() string {
	var b strings.Builder
	b.WriteString(t.method + " ")
	for _, s := range t.segs {
		b.WriteString("/")
		if s.param != "" {
			b.WriteString(s.prefix + "{" + s.param + "}" + s.suffix)
		} else {
			b.WriteString(s.lit)
		}
	}
	for _, q := range t.query {
		b.WriteString("?" + q[0] + "=" + q[1])
	}
	return b.String()
}

func parseRoute(op Op, w *wire.Outbound) *route {
	if w == nil {
		return nil
	}
	method := w.Method
	if method == "" {
		method = "POST"
	}
	p, q, _ := strings.Cut(w.Path, "?")
	t := &route{op: op, method: method}
	if p = strings.Trim(p, "/"); p != "" {
		for _, s := range strings.Split(p, "/") {
			if u, err := url.PathUnescape(s); err == nil {
				s = u
			}
			t.segs = append(t.segs, segmentOf(s))
		}
	}
	vs, err := url.ParseQuery(q)
	if err != nil {
		return nil
	}
	for _, k := range wire.SortedKeys(vs) {
		v := vs[k]
		switch {
		case len(v) == 1 && v[0] == probeModel:
			t.params = append(t.params, [2]string{k, paramModel})
		case len(v) == 1 && v[0] == probeID:
			t.params = append(t.params, [2]string{k, paramID})
		case len(v) == 1:
			t.query = append(t.query, [2]string{k, v[0]})
		}
	}
	return t
}

func segmentOf(s string) segment {
	for _, x := range []struct{ sentinel, param string }{{probeModel, paramModel}, {probeID, paramID}} {
		if i := strings.Index(s, x.sentinel); i >= 0 {
			return segment{param: x.param, prefix: s[:i], suffix: s[i+len(x.sentinel):]}
		}
	}
	return segment{lit: s}
}

// routesOf renders the probes of an endpoint's kind and its job operations into routes, requests first:
// where a poll or content download has the same method and path as a request the codec decodes itself
// (a files API's get), the request serves it.
func (a *API[Req, Resp, E]) routeTable() []*route {
	a.routesOnce.Do(func() {
		seen := map[string]bool{}
		first := true
		add := func(op Op, w *wire.Outbound) {
			if w != nil {
				a.headers = commonHeaders(a.headers, w.Headers, first)
				first = false
			}
			t := parseRoute(op, w)
			if t == nil || seen[t.key()] {
				return
			}
			seen[t.key()] = true
			a.routes = append(a.routes, t)
		}
		for _, r := range probes[Req](a.info.name) {
			if w, err := a.codec.EncodeRequest(r, wire.EncodeOptions{}); err == nil {
				add(OpRequest, w)
			}
		}
		if a.jobs != nil {
			add(OpPoll, a.jobs.EncodePoll(probeID))
		}
		if a.results != nil {
			add(OpResult, a.results.EncodeResult(probeID))
		}
		if a.cancels != nil {
			add(OpCancel, a.cancels.EncodeCancel(probeID))
		}
		if a.lists != nil {
			add(OpList, a.lists.EncodeList(&neutral.JobQuery{}))
		}
		if a.contents != nil {
			add(OpContent, a.contents.EncodeContent(probeID, 0))
		}
	})
	return a.routes
}

// commonHeaders keeps of acc the headers h has with the same values (all of h on the first call), leaving
// out those that describe a body (Content-Type, Content-Length) and any whose value carries a probe's
// model or id.
func commonHeaders(acc, h http.Header, first bool) http.Header {
	if first {
		acc = http.Header{}
		for k, vs := range h {
			k = http.CanonicalHeaderKey(k)
			if k == wire.HeaderContentType || k == "Content-Length" || probed(vs) {
				continue
			}
			acc[k] = append([]string(nil), vs...)
		}
		return acc
	}
	for k, vs := range acc {
		if !slices.Equal(vs, h.Values(k)) {
			delete(acc, k)
		}
	}
	return acc
}

func probed(vs []string) bool {
	for _, v := range vs {
		if strings.Contains(v, probeModel) || strings.Contains(v, probeID) {
			return true
		}
	}
	return false
}

// RequestHeaders are the headers every request the API renders carries, whatever it holds and whatever
// its operation, other than those that describe its body (Content-Type, Content-Length): the protocol's
// own headers with the values the encoder sends by default (Anthropic's anthropic-version). NewRequest
// writes them itself; a gateway forwarding requests it does not render needs them. A new map on every
// call, canonical keys; empty where the API has none.
func (a *API[Req, Resp, E]) RequestHeaders() http.Header {
	a.routeTable()
	return a.headers.Clone()
}

// Paths lists the paths the API's operations are served at, relative to the dialect's base URL, each
// once, in the order Routes lists them: parameters in braces ({model}, {id}), no query.
func (a *API[Req, Resp, E]) Paths() []string {
	var out []string
	for _, t := range a.routeTable() {
		var b strings.Builder
		for i, s := range t.segs {
			if i > 0 {
				b.WriteByte('/')
			}
			if s.param != "" {
				b.WriteString(s.prefix + "{" + s.param + "}" + s.suffix)
			} else {
				b.WriteString(s.lit)
			}
		}
		if p := b.String(); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// Routes lists where the API serves each operation, as "op METHOD /path?query" relative to the dialect's
// base URL, parameters in braces ({model}, {id}).
func (a *API[Req, Resp, E]) Routes() []string {
	var out []string
	for _, t := range a.routeTable() {
		out = append(out, string(t.op)+" "+t.key())
	}
	return out
}

// probes are requests of a kind carrying what codecs require of a well-formed request, so that each
// renders at least one; variants reach operations served at other paths (stream, deferred, edits).
func probes[Req any](name string) []*Req {
	var out []*Req
	add := func(x any) { out = append(out, x.(*Req)) }
	switch any((*Req)(nil)).(type) {
	case *neutral.Request:
		for _, r := range chatProbes() {
			add(r)
		}
	case *neutral.ImageRequest:
		for _, r := range imageProbes() {
			add(r)
		}
	case *neutral.VideoRequest:
		for _, r := range videoProbes(name) {
			add(r)
		}
	case *neutral.CountTokensRequest:
		for _, r := range chatProbes() {
			if !r.Stream {
				add(&neutral.CountTokensRequest{Model: probeModel, Request: r})
			}
		}
	case *neutral.FileRequest:
		file := &neutral.Media{Data: []byte("{}\n"), Filename: "x.jsonl", MIMEType: "application/jsonl"}
		for _, op := range resourceOps {
			r := &neutral.FileRequest{Operation: op, ID: probeID}
			if op == neutral.OpCreate {
				r.File, r.Purpose = file, "batch"
			}
			add(r)
		}
	case *neutral.BatchRequest:
		for _, op := range resourceOps {
			add(&neutral.BatchRequest{Operation: op, ID: probeID, Model: probeModel, Name: "x",
				Input: &neutral.Media{FileID: "file-x", URL: "tos://bucket/input.jsonl"}, Output: &neutral.Media{URL: "tos://bucket/output/"},
				Endpoint: "/v1/chat/completions", Window: "24h"})
		}
	case *neutral.ModelsRequest:
		for _, r := range []*neutral.ModelsRequest{{}, {Task: "image_generation"}, {Task: "video_generation"}, {ID: probeID}} {
			add(r)
		}
	case *neutral.SpeechRequest:
		for _, r := range speechProbes() {
			add(r)
		}
	case *neutral.TranscriptionRequest:
		for _, r := range transcriptionProbes() {
			add(r)
		}
	case *neutral.EmbeddingRequest:
		for _, r := range embeddingProbes() {
			add(r)
		}
	}
	return out
}

var resourceOps = []neutral.ResourceOperation{neutral.OpCreate, neutral.OpGet, neutral.OpList, neutral.OpDelete,
	neutral.OpContent, neutral.OpCancel, neutral.OpUpdate, neutral.OpResume}

func chatProbes() []*neutral.Request {
	max := 16
	text := []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "x"}}}}
	video := []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
		{Type: neutral.PartVideo, Media: &neutral.Media{URL: "s3://bucket/key.mp4", MIMEType: "video/mp4"}},
		{Type: neutral.PartText, Text: "x"}}}}
	var out []*neutral.Request
	for _, m := range [][]neutral.Message{text, video} {
		for _, stream := range []bool{false, true} {
			out = append(out, &neutral.Request{Model: probeModel, Messages: m, MaxOutputTokens: &max, Stream: stream})
		}
	}
	return out
}

func imageProbes() []*neutral.ImageRequest {
	png := neutral.Media{MIMEType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}, Filename: "x.png"}
	edit := []neutral.MediaInput{{Role: neutral.RoleSource, Kind: "image", Media: png}}
	return []*neutral.ImageRequest{
		{Model: probeModel, Prompt: "x"},
		{Model: probeModel, Prompt: "x", Stream: true},
		{Model: probeModel, Prompt: "x", Deferred: true},
		{Model: probeModel, Prompt: "x", Inputs: edit},
		{Model: probeModel, Prompt: "x", Inputs: edit, Stream: true},
	}
}

// videoProbes carry, besides a prompt, an output location (APIs where the caller chooses it) and, in the
// codec's own Extra, the template field a template API names; each operation is probed with a source
// video.
func videoProbes(name string) []*neutral.VideoRequest {
	var extra neutral.Extra
	extra.Set(name, "template_id", json.RawMessage(`"x"`))
	out := &neutral.Media{URL: "s3://bucket/prefix/"}
	frame := neutral.MediaInput{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/x.png", MIMEType: "image/png"}}
	source := neutral.MediaInput{Role: neutral.RoleSource, Kind: "video", Media: neutral.Media{URL: "https://example.com/x.mp4", MIMEType: "video/mp4"}}
	ps := []*neutral.VideoRequest{
		{Model: probeModel, Prompt: "x", Output: out, Extra: extra},
		{Model: probeModel, Prompt: "x", Output: out, Extra: extra, Inputs: []neutral.MediaInput{frame}},
	}
	for _, op := range []neutral.VideoOperation{neutral.VideoEdit, neutral.VideoExtend, neutral.VideoRegenerate, neutral.VideoRevisePrompt} {
		ps = append(ps, &neutral.VideoRequest{Model: probeModel, Operation: op, Prompt: "x", Output: out, Extra: extra,
			Inputs: []neutral.MediaInput{source}})
	}
	return ps
}

// ---------------------------------------------------------------- matching

// match is a route that a request's path ends with.
type match struct {
	t         *route
	start     int // where the route's part of the escaped path starts
	model, id string
	jsonArray bool
}

// lastSegment returns the segment of the escaped path p that ends at end, and where it starts (the index
// of the slash before it, or -1).
func lastSegment(p string, end int) (string, int) {
	i := strings.LastIndexByte(p[:end], '/')
	return p[i+1 : end], i
}

// unescape unescapes a path segment, allocating only where it has escapes.
func unescape(s string) string {
	if strings.IndexByte(s, '%') < 0 {
		return s
	}
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

// matchPath reports whether the escaped path p ends with the route's path, reading its parameters.
func (t *route) matchPath(p string) (match, bool) {
	m := match{t: t}
	end := len(p)
	for len(p) > 0 && end > 0 && p[end-1] == '/' {
		end--
	}
	for i := len(t.segs) - 1; i >= 0; i-- {
		if end <= 0 {
			return m, false
		}
		raw, slash := lastSegment(p, end)
		s := t.segs[i]
		v := unescape(raw)
		if s.param == "" {
			if v != s.lit {
				return m, false
			}
		} else {
			if len(v) <= len(s.prefix)+len(s.suffix) || !strings.HasPrefix(v, s.prefix) || !strings.HasSuffix(v, s.suffix) {
				return m, false
			}
			x := v[len(s.prefix) : len(v)-len(s.suffix)]
			if s.param == paramModel {
				m.model = x
			} else {
				m.id = x
			}
		}
		end = slash
	}
	m.start = end + 1 // past the slash before the route's first segment
	return m, true
}

// matchQuery reports whether a raw query carries what the route always carries, reading the parameters
// it carries there. A Google stream route's alt=sse may be left out: the stream then comes as one JSON
// array (https://ai.google.dev/api/generate-content#method:-models.streamgeneratecontent).
func (t *route) matchQuery(raw string, m *match) bool {
	for _, q := range t.query {
		v, ok := queryValue(raw, q[0])
		if q[0] == "alt" && q[1] == "sse" && !ok {
			m.jsonArray = true
			continue
		}
		if !ok || v != q[1] {
			return false
		}
	}
	for _, p := range t.params {
		if v, ok := queryValue(raw, p[0]); ok && v != "" {
			if p[1] == paramModel {
				m.model = v
			} else {
				m.id = v
			}
		}
	}
	return true
}

// queryValue is the first value of a query parameter, allocating only where it has escapes.
func queryValue(raw, key string) (string, bool) {
	for raw != "" {
		var kv string
		kv, raw, _ = strings.Cut(raw, "&")
		k, v, _ := strings.Cut(kv, "=")
		if strings.ContainsAny(k, "%+") {
			k, _ = url.QueryUnescape(k)
		}
		if k != key {
			continue
		}
		if strings.ContainsAny(v, "%+") {
			if u, err := url.QueryUnescape(v); err == nil {
				v = u
			}
		}
		return v, true
	}
	return "", false
}

// withoutQueryParam returns a raw query without a parameter, and its first value.
func withoutQueryParam(raw, key string) (string, string, bool) {
	rest, pos := raw, 0
	for rest != "" {
		kv, after, more := strings.Cut(rest, "&")
		k, v, _ := strings.Cut(kv, "=")
		if strings.ContainsAny(k, "%+") {
			k, _ = url.QueryUnescape(k)
		}
		if k == key {
			if strings.ContainsAny(v, "%+") {
				if u, err := url.QueryUnescape(v); err == nil {
					v = u
				}
			}
			before := strings.TrimSuffix(raw[:pos], "&")
			if !more {
				return before, v, true
			}
			if before == "" {
				return after, v, true
			}
			return before + "&" + after, v, true
		}
		pos += len(kv) + 1
		rest = after
	}
	return raw, "", false
}
