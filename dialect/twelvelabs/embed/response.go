package embed

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

// Answer members.
const (
	memberData        = "data"
	memberUsage       = "usage"
	memberMetadata    = "metadata"
	memberID          = "_id"
	memberStatus      = "status"
	memberCreated     = "created_at"
	memberUpdated     = "updated_at"
	memberError       = "error"
	memberEmbedding   = "embedding"
	memberOption      = "embedding_option"
	memberStart       = "start_sec"
	memberEnd         = "end_sec"
	memberInputTokens = "input_tokens"
)

// recordOrder is the order of a data element's members other than embedding, as the reference lists them.
var recordOrder = []string{memberUncertainty, memberOption, "embedding_scope", memberStart, memberEnd, "start_page_number",
	"end_page_number", "quadrant", "chunk_index"}

// options are the embedding_option words that name a modality.
var options = [...]struct{ wire, modality string }{{"audio", "audio"}, {"text", "text"}, {"fused", "fusion"}}

// tokenKeys are the usage.input_tokens keys, in the reference's order.
var tokenKeys = []string{"video", "audio", "image", "document", "text"}

// usageOrder is the order of the usage members other than input_tokens.
var usageOrder = []string{memberTruncated, "truncation_reason"}

// memberTruncated is the usage member saying whether the input was truncated (a boolean, kept in the
// usage's Extra as it came).
const memberTruncated = "truncated"

// The marks of a usage this dialect read (neutral.Usage.Marks, of Name): input_tokens or truncated left
// out, though the schema requires them: written again without them, no loss.
const (
	usageNoInputTokens uint32 = 1 << iota
	usageNoTruncated
)

// Task states.
var statuses = [...]struct {
	wire   string
	status neutral.JobStatus
}{{"processing", neutral.JobRunning}, {"ready", neutral.JobCompleted}, {"failed", neutral.JobFailed}}

func jobStatus(word string) neutral.JobStatus {
	for _, s := range statuses {
		if s.wire == word {
			return s.status
		}
	}
	return ""
}

// statusWord is the status a job is written with: its own word where it came from this dialect and still
// says the same, else the word of its state (pending and running: processing; cancelled and expired:
// failed, the states the API has).
func statusWord(j *neutral.Job) string {
	if j.Detail != "" && jobStatus(j.Detail) == j.Status {
		return j.Detail
	}
	switch j.Status {
	case neutral.JobCompleted:
		return "ready"
	case neutral.JobFailed, neutral.JobCancelled, neutral.JobExpired:
		return "failed"
	}
	return "processing"
}

// DecodeResponse reads a synchronous answer, a task answer (create or poll), its records owned copies.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	br := newBodyReader(bytes.NewReader(w.Body), wire.BodyLimits{})
	var vs []neutral.Vector
	for {
		v, err := br.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		vs = append(vs, v.Clone())
	}
	r, err := br.Response()
	if err != nil {
		return nil, err
	}
	if vs == nil && br.list {
		vs = []neutral.Vector{}
	}
	r.Vectors = vs
	return r, nil
}

// EncodeResponse writes the answer: a task where Job is set, else {data, usage, metadata}. What the body
// has no place for is reported by Unread.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	b, err := encodeResponse(r, opt)
	if err != nil {
		return nil, err
	}
	w := wire.JSONResponse(b)
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func encodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) ([]byte, error) {
	x := r.Extra.Of(Name)
	var w writer
	w.open('{')
	if j := r.Job; j != nil {
		if j.ID == "" {
			return nil, fmt.Errorf("%s: a task is named by its _id; the job has no id", Name)
		}
		w.member(memberID, j.ID)
		w.member(memberStatus, statusWord(j))
	}
	w.key(memberData)
	if r.Vectors == nil && r.Job != nil && r.Job.Status != neutral.JobCompleted {
		w.value(json.RawMessage("null"))
	} else {
		w.open('[')
		for i := range r.Vectors {
			v := &r.Vectors[i]
			if v.Type != neutral.VectorFloat || v.Input != 0 {
				continue
			}
			w.elem()
			writeRecord(&w, v)
		}
		w.close(']')
	}
	if r.Job != nil {
		for _, k := range [...]string{memberCreated, memberUpdated} {
			if v, ok := x[k]; ok {
				w.member(k, v)
			}
		}
	}
	if r.Usage != nil {
		if u := usageObject(r.Usage, opt); u != nil {
			w.member(memberUsage, u)
		}
	}
	if v, ok := x[memberMetadata]; ok {
		w.member(memberMetadata, v)
	}
	if j := r.Job; j != nil && j.Error != nil {
		w.member(memberError, errorObject(j.Error))
	}
	w.ordered(x, nil, memberCreated, memberUpdated, memberMetadata)
	w.close('}')
	return w.body().Flat(), nil
}

// writeRecord writes one data element.
func writeRecord(w *writer, v *neutral.Vector) {
	x := v.Extra.Of(Name)
	w.open('{')
	w.key(memberEmbedding)
	w.buf = appendFloats(w.buf, v.Float)
	for _, k := range recordOrder {
		switch k {
		case memberOption:
			if s := optionWord(v.Modality); s != "" {
				w.member(k, s)
			} else if raw, ok := x[k]; ok {
				w.member(k, raw)
			}
		case memberStart, memberEnd:
			var f *float64
			if v.Span != nil {
				f = v.Span.StartSeconds
				if k == memberEnd {
					f = v.Span.EndSeconds
				}
			}
			if f != nil {
				w.key(k)
				w.buf = appendSeconds(w.buf, *f, x["@"+k])
			} else if raw, ok := x[k]; ok {
				w.member(k, raw)
			}
		default:
			if raw, ok := x[k]; ok {
				w.member(k, raw)
			}
		}
	}
	w.ordered(x, nil, recordOrder...)
	w.close('}')
}

// optionWord is the embedding_option of a modality: audio, text, fused; image and video are visual.
func optionWord(modality string) string {
	for _, o := range options {
		if o.modality == modality {
			return o.wire
		}
	}
	if modality == "image" || modality == "video" {
		return "visual"
	}
	return ""
}

// appendSeconds appends a time as the literal it was read from (lit) where that literal is this value,
// else as the shortest form of the value.
func appendSeconds(b []byte, f float64, lit json.RawMessage) []byte {
	if len(lit) > 0 {
		if g, err := strconv.ParseFloat(string(lit), 64); err == nil && g == f {
			return append(b, lit...)
		}
	}
	return strconv.AppendFloat(b, f, 'g', -1, 64)
}

func appendFloats(b []byte, v []float32) []byte {
	b = append(b, '[')
	for i, f := range v {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendFloat(b, float64(f), 'g', -1, 32)
	}
	return append(b, ']')
}

// ---------------------------------------------------------------- usage

// DecodeUsage reads a usage object as the response decoder does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := readUsage(raw)
	return u, "", err
}

// readUsage reads a usage object: each input_tokens entry that is a count is InputByModality (reported by
// its key). The reference states no total, so InputTokens is left unreported: a sum of the entries would be
// derived, not stated. The other members stay in the usage's Extra. An entry the reference names
// (tokenKeys) that is no count (a string, a fraction, a negative number) is left out and named in Unread
// ("input_tokens.video"), the others read; it, an entry stated as null (no count of 0), and an entry of
// another key that is no count stay as they came ("@input_tokens", written again after the counts). An
// input_tokens that is not an object is unread itself and kept whole. Only a usage that is not one JSON
// object is an error.
func readUsage(raw []byte) (*neutral.Usage, error) {
	if jsonscan.IsNull(raw) {
		return nil, nil
	}
	o, err := strictObject("usage", raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Raw: raw}
	switch t, ok := o.TakeRaw(memberInputTokens); {
	case !ok:
		// left out, though the schema requires it: written again without it, no loss (usageObject)
		u.Marks.Set(Name, usageNoInputTokens)
	case jsonscan.IsNull(t):
		o[memberInputTokens] = t // kept as it came
	default:
		if kept := inputTokens(u, t); kept != nil {
			o[kept.name] = kept.raw
		}
	}
	if _, ok := o[memberTruncated]; !ok {
		// left out, though the schema requires it: written again without it, no loss (usageObject)
		u.Marks.Set(Name, usageNoTruncated)
	}
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u, nil
}

// keptTokens is what of input_tokens stays in the usage's Extra as it came.
type keptTokens struct {
	name string
	raw  json.RawMessage
}

// inputTokens reads the entries of input_tokens (t) into u.InputByModality; it returns what stays as it
// came (nil when every entry was read): input_tokens itself where it is not an object, else an object of
// the entries not read ("@input_tokens"), built only then.
func inputTokens(u *neutral.Usage, t json.RawMessage) *keptTokens {
	if t[0] != '{' {
		u.AddUnread(memberInputTokens, t, neutral.UsageCount{}) // stands for no count apart
		return &keptTokens{memberInputTokens, t}
	}
	var rest writer // the entries not read
	it := jsonscan.Open(t)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		v := t[m.Start:m.End]
		k := m.Name()
		if n, stated, isCount := jsonscan.Count(v); isCount && stated {
			if u.InputByModality == nil {
				u.InputByModality = make(map[string]int, len(tokenKeys))
			}
			u.InputByModality[k] = n
			if len(u.Unread) > 0 {
				wire.Forget(u, memberInputTokens+"."+k) // the last of an entry named twice
			}
			continue
		} else if !isCount && contains(tokenKeys, k) {
			delete(u.InputByModality, k) // the last of an entry named twice
			u.AddUnread(memberInputTokens+"."+k, v, neutral.CountIn(neutral.UsageInputByModality, k))
		}
		if rest.buf == nil {
			rest.open('{')
		}
		rest.member(k, json.RawMessage(v))
	}
	switch {
	case it.Err() != nil:
		u.InputByModality = nil
		u.AddUnread(memberInputTokens, t, neutral.UsageCount{})
		return &keptTokens{memberInputTokens, t}
	case rest.buf == nil:
		return nil
	}
	rest.close('}')
	return &keptTokens{"@" + memberInputTokens, rest.buf}
}

// usageObject writes the usage object: input_tokens holds the entries the usage states
// (neutral.Usage.States: a key of InputByModality, never a negative count), and those kept as they came.
// EmbeddingUsage requires input_tokens and truncated (https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/create-embeddings.md
// and .../retrieve-embeddings.md, EmbeddingUsage, checked 2026-11-22; the usage object itself is
// optional): a usage that states counts but no input_tokens, and whose own answer did not leave it out
// or carry it raw, has it left out and reported (wire.UsageUnstated); so has a usage object written
// without truncated (a boolean, kept as it came in Extra) where its own answer did not leave it out. Nil
// where there is nothing to write.
func usageObject(u *neutral.Usage, opt wire.ResponseOptions) json.RawMessage {
	x := u.Extra.Of(Name)
	var w writer
	w.open('{')
	kept := x["@"+memberInputTokens] // the entries not read, as they came (readUsage)
	var skip []string
	n := 0
	for k, v := range u.InputByModality {
		if v >= 0 && u.States(neutral.CountIn(neutral.UsageInputByModality, k)) {
			n++
		}
	}
	if n > 0 || kept != nil {
		skip = []string{memberInputTokens}
		w.key(memberInputTokens)
		w.open('{')
		for _, k := range tokenKeys {
			if v, ok := u.InputByModality[k]; ok && v >= 0 {
				w.member(k, v)
			}
		}
		for _, k := range wire.SortedKeys(u.InputByModality) {
			if v := u.InputByModality[k]; !contains(tokenKeys, k) && v >= 0 {
				w.member(k, v)
			}
		}
		if kept != nil {
			it := jsonscan.Open(kept)
			for {
				m, ok := it.Next()
				if !ok {
					break
				}
				// an entry the usage now has a count for is written from it
				if _, counted := u.InputByModality[m.Name()]; !counted {
					w.member(m.Name(), json.RawMessage(kept[m.Start:m.End]))
				}
			}
		}
		w.close('}')
	} else if _, raw := x[memberInputTokens]; !raw && !u.Marks.Has(Name, usageNoInputTokens) && statesCounts(u) {
		_ = wire.UsageUnstated(opt, "usage."+memberInputTokens) // EncodeResponse refuses from the Diag
	}
	w.ordered(x, usageOrder, skip...)
	w.close('}')
	due := len(w.buf) > 2 || statesCounts(u)
	if due && x[memberTruncated] == nil && !u.Marks.Has(Name, usageNoTruncated) {
		_ = wire.UsageUnstated(opt, "usage."+memberTruncated) // EncodeResponse refuses from the Diag
	}
	if len(w.buf) == 2 {
		return nil
	}
	return w.buf
}

// statesCounts reports whether the usage has counts to write (a scalar count, a key of a count map, a
// charge) or counts that could not be read: a usage object of the dialect is due for it.
func statesCounts(u *neutral.Usage) bool {
	return len(u.Unread) > 0 || u.Reported != 0 || // a scalar count it states is Reported
		len(u.InputByModality) > 0 || len(u.Units) > 0 || len(u.ToolUses) > 0 || u.Cost != nil
}

// ---------------------------------------------------------------- reading answers as they arrive

// NewEmbeddingBodyReader reads an answer as it arrives, one record per element of data, each vector into
// a buffer the reader reuses; a task's state comes with Response.
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return newBodyReader(r, limits)
}

const (
	atStart = iota
	inTop
	inList
	atEnd
)

type bodyReader struct {
	s      *wire.JSONReader
	limits wire.BodyLimits
	stage  int
	first  bool
	found  bool // data was read
	list   bool // data was a list, not null
	rest   wire.MemberBuffer

	v      neutral.Vector
	span   neutral.EmbeddingSpan
	floats []float32
	err    error
	resp   *neutral.EmbeddingResponse
}

func newBodyReader(r io.Reader, limits wire.BodyLimits) *bodyReader {
	return &bodyReader{s: wire.NewJSONReader(r, Name), limits: limits, rest: wire.NewMemberBuffer(limits.Rest)}
}

func (b *bodyReader) fail(err error) (*neutral.Vector, error) {
	b.err = err
	return nil, err
}

func (b *bodyReader) Next() (*neutral.Vector, error) {
	if b.err != nil {
		return nil, b.err
	}
	s := b.s
	for {
		switch b.stage {
		case atEnd:
			return nil, io.EOF
		case atStart:
			if err := s.Expect('{'); err != nil {
				return b.fail(err)
			}
			b.stage, b.first = inTop, true
		case inTop:
			more, err := s.More('}', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				if err := s.End(); err != nil {
					return b.fail(err)
				}
				b.stage = atEnd
				continue
			}
			key, err := s.Key()
			if err != nil {
				return b.fail(err)
			}
			if string(key) != memberData {
				if err := b.rest.Add(s, key); err != nil {
					return b.fail(err)
				}
				continue
			}
			if b.found {
				return b.fail(fmt.Errorf("%s response: data twice", Name))
			}
			b.found = true
			c, err := s.Peek()
			if err != nil {
				return b.fail(err)
			}
			if c == 'n' {
				raw, err := s.Raw(nil, 8)
				if err != nil {
					return b.fail(err)
				}
				if string(raw) != "null" {
					return b.fail(fmt.Errorf("%s response: data is %s", Name, raw))
				}
				continue
			}
			if err := s.Expect('['); err != nil {
				return b.fail(err)
			}
			b.list = true
			b.stage, b.first = inList, true
		case inList:
			more, err := s.More(']', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				b.stage, b.first = inTop, false
				continue
			}
			if err := b.record(); err != nil {
				return b.fail(err)
			}
			return &b.v, nil
		}
	}
}

// record reads one element of data into b.v.
func (b *bodyReader) record() error {
	s := b.s
	b.v = neutral.Vector{Type: neutral.VectorFloat}
	b.span = neutral.EmbeddingSpan{}
	if err := s.Expect('{'); err != nil {
		return err
	}
	first, gotVector := true, false
	for {
		more, err := s.More('}', &first)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		key, err := s.Key()
		if err != nil {
			return err
		}
		if string(key) == memberEmbedding {
			if gotVector {
				return fmt.Errorf("%s response: embedding twice in a record", Name)
			}
			gotVector = true
			if b.floats, err = s.Floats(b.floats, b.limits.Record); err != nil {
				return err
			}
			b.floats = wire.Fit(b.floats)
			b.v.Float, b.v.Dimensions = b.floats, len(b.floats)
			continue
		}
		k := string(key)
		raw, err := s.Raw(nil, int64(b.limits.Record))
		if err != nil {
			return err
		}
		if !json.Valid(raw) {
			return fmt.Errorf("%s response: %s is not JSON", Name, k)
		}
		if b.v.Extra.Of(Name)[k] != nil || k == memberOption && b.v.Modality != "" {
			return fmt.Errorf("%s response: %s twice in a record", Name, k)
		}
		switch k {
		case memberOption:
			if m := modalityOf(raw); m != "" {
				b.v.Modality = m
				continue
			}
		case memberStart, memberEnd:
			if f, err := strconv.ParseFloat(string(raw), 64); err == nil {
				if k == memberStart {
					b.span.StartSeconds = &f
				} else {
					b.span.EndSeconds = &f
				}
				if string(strconv.AppendFloat(nil, f, 'g', -1, 64)) != string(raw) {
					b.v.Extra.Set(Name, "@"+k, raw)
				}
				b.v.Span = &b.span
				continue
			}
		}
		b.v.Extra.Set(Name, k, raw)
	}
	if !gotVector {
		return fmt.Errorf("%s response: a record without embedding", Name)
	}
	return nil
}

func modalityOf(raw []byte) string {
	for _, o := range options {
		if len(raw) == len(o.wire)+2 && string(raw[1:len(raw)-1]) == o.wire {
			return o.modality
		}
	}
	return ""
}

func (b *bodyReader) Response() (*neutral.EmbeddingResponse, error) {
	if b.resp != nil {
		return b.resp, nil
	}
	for {
		_, err := b.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	rest, err := b.rest.Object()
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	o, err := strictObject("response", rest)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingResponse{Packing: neutral.PackJSON, Origin: Name}
	if raw, ok := o.TakeRaw(memberUsage); ok {
		if r.Usage, err = readUsage(raw); err != nil {
			return nil, err
		}
	}
	if raw, ok := o.TakeRaw(memberID); ok {
		var id, status string
		if err := json.Unmarshal(raw, &id); err != nil {
			return nil, fmt.Errorf("%s response: _id: %w", Name, err)
		}
		if _, err := take(o, memberStatus, &status); err != nil {
			return nil, err
		}
		j := &neutral.Job{ID: id, Status: jobStatus(status), Detail: status}
		if raw, ok := o.TakeRaw(memberError); ok {
			j.Error = readJobError(raw)
		}
		r.Job = j
	} else if !b.found {
		return nil, fmt.Errorf("%s response: no data", Name)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	b.resp = r
	return r, nil
}

// readJobError reads a failed task's error {message}; members other than message stay in its Extra.
func readJobError(raw json.RawMessage) *neutral.Error {
	if jsonscan.IsNull(raw) {
		return nil
	}
	o, err := strictObject("error", raw)
	if err != nil {
		return apierror.Job(Name, raw)
	}
	e := &neutral.Error{Kind: neutral.ErrOther, Message: o.String("message"), Origin: Name}
	mediawire.Keep(&e.Extra, Name, o.Rest())
	return e
}

// errorObject writes a failed task's error: message, then the members kept where it came from here.
func errorObject(e *neutral.Error) json.RawMessage {
	var w writer
	w.open('{')
	w.member("message", e.Message)
	if e.Origin == Name {
		w.ordered(e.Extra.Of(Name), nil, "message")
	}
	w.close('}')
	return w.buf
}

// ---------------------------------------------------------------- passthrough

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	memberInputTokens: patch.Leaf, "truncated": patch.Leaf, "truncation_reason": patch.Leaf,
}}

var spec = &patch.Spec{
	Body: patch.Obj(patch.KindResponse, []string{memberData, memberMetadata, memberID, memberStatus, memberCreated, memberUpdated, memberError},
		map[string]*patch.Shape{memberUsage: usageShape}),
	UsageAt: memberUsage,
	// an answer's data, or a task's _id (its data is null until it is ready; the references above)
	Identity: []patch.Ident{patch.AnyOf(memberData, memberID)},
	DecodeUsage: func(raw []byte) (*neutral.Usage, error) {
		u, err := readUsage(raw)
		if u != nil {
			u.Extra = nil
		}
		return u, err
	},
}

// PatchBody applies a patch to a whole answer (its usage; the records are passed over whole).
func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

// ScanBody reads an answer's usage; the answers name no model.
func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

// ReportsModel is false: the answers name no model.
func (codec) ReportsModel() bool { return false }

// BodyReasoning is false: an embedding answer carries no reasoning.
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

// ---------------------------------------------------------------- errors

// errorCodes are the documented codes that classify an error more finely than its status.
var errorCodes = map[string]struct {
	kind   neutral.ErrorKind
	reason neutral.ErrorReason
}{
	"too_many_requests":            {neutral.ErrRateLimit, ""},
	"api_key_invalid":              {neutral.ErrAuthentication, ""},
	"unauthorized":                 {neutral.ErrAuthentication, ""},
	"resource_not_exists":          {neutral.ErrNotFound, ""},
	"parameter_invalid":            {neutral.ErrInvalidRequest, ""},
	"parameter_not_provided":       {neutral.ErrInvalidRequest, ""},
	"parameter_unknown":            {neutral.ErrInvalidRequest, ""},
	"usage_limit_exceeded":         {neutral.ErrPayment, neutral.ReasonQuotaExhausted},
	"workload_allowance_exhausted": {neutral.ErrPayment, neutral.ReasonQuotaExhausted},
	"api_allowed_for_paid_plan":    {neutral.ErrPermission, ""},
	"api_not_allowed":              {neutral.ErrPermission, ""},
	"region_not_allowed":           {neutral.ErrPermission, ""},
}

// DecodeError reads {code, message} with the response's status (the kind of a documented code wins:
// 422 usage_limit_exceeded is a used-up quota), and the Retry-After header.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	e := &neutral.Error{Status: w.Status, Origin: Name, Kind: wire.KindOfStatus(w.Status), RetryAfter: wire.RetryAfter(w.Headers)}
	o, err := strictObject("error", w.Body)
	if err != nil {
		e.Message = string(w.Body)
		return e
	}
	e.Message, e.Code = o.String("message"), o.String("code")
	if c, ok := errorCodes[e.Code]; ok {
		e.Kind, e.Reason = c.kind, c.reason
	}
	mediawire.Keep(&e.Extra, Name, o.Rest())
	return e
}

// kindErrors are the code and status an error of another origin is written with, by kind, from the
// documented codes and statuses; a kind with no documented code is written without one.
var kindErrors = map[neutral.ErrorKind]struct {
	code   string
	status int
}{
	neutral.ErrInvalidRequest: {"parameter_invalid", 400}, neutral.ErrAuthentication: {"api_key_invalid", 401},
	neutral.ErrPermission: {"api_not_allowed", 403}, neutral.ErrNotFound: {"resource_not_exists", 404},
	neutral.ErrTooLarge: {"", 413}, neutral.ErrPayment: {"workload_allowance_exhausted", 422},
	neutral.ErrRateLimit: {"too_many_requests", 429},
}

// EncodeError writes {code, message}: the error's own code and status where it came from here.
func (codec) EncodeError(e *neutral.Error) *wire.Response {
	code, status := e.Code, e.Status
	if e.Origin != Name {
		k := kindErrors[e.Kind]
		code, status = k.code, k.status
	}
	if status == 0 {
		status = 500
	}
	var b wirejson.Builder
	if code != "" {
		b.Set("code", code)
	}
	b.Set("message", e.Message)
	if e.Origin == Name {
		b.Merge(mediawire.Wire(e.Extra, Name))
	}
	return wire.JSONError(status, b.Bytes())
}
