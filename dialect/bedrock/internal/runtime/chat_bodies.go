package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"io"
	"reflect"
	"sort"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/streamq"
	"github.com/Bowl42/modelwire/neutral"
)

// What the chat-body codecs on InvokeModel share: a body's fields in order, the one-turn prompt bodies
// take, Bedrock's invocation metrics, and the streams whose chunks each carry a piece of one text.

// MetricsField is the field Bedrock adds to the last chunk of a response stream: its own counts and
// latencies of the call (inputTokenCount, outputTokenCount, invocationLatency, firstByteLatency).
const MetricsField = "amazon-bedrock-invocationMetrics"

// SplitMetrics returns r without the invocation metrics a stream's last chunk carried (kept in its Extra
// under dialect), and the metrics; r itself where it has none. A stream encoder writes them on its last
// chunk; a whole answer has no place for them (LoseMetrics).
func SplitMetrics(dialect string, r *neutral.Response) (*neutral.Response, json.RawMessage) {
	m, ok := r.Extra.Of(dialect)[MetricsField]
	if !ok {
		return r, nil
	}
	out := *r
	out.Extra = neutral.Extra{}
	for d, fs := range r.Extra {
		if d != dialect {
			out.Extra[d] = fs
			continue
		}
		kept := make(map[string]json.RawMessage, len(fs)-1)
		for k, v := range fs {
			if k != MetricsField {
				kept[k] = v
			}
		}
		if len(kept) > 0 {
			out.Extra[d] = kept
		}
	}
	return &out, m
}

// LoseMetrics reports, through opt.Lost, the invocation metrics of a stream (SplitMetrics) a whole answer
// of dialect has no place for: Bedrock sends them on a stream's last chunk only.
func LoseMetrics(dialect string, m json.RawMessage, opt wire.ResponseOptions) {
	if m != nil {
		opt.Lost("response_field", "extra["+dialect+"]["+MetricsField+"]", "a whole answer carries no invocation metrics: only a stream's last chunk does")
	}
}

// StreamLoss is what a stream encoder of the family loses of a response (wire.ReportLost's encode): what
// encode, the whole answer's encoder, loses of it but for the invocation metrics, which the last chunk
// carries, and the counts they hold (metricsUsage), which they carry where the chunks do not.
func (f TextFamily) StreamLoss(encode func(*neutral.Response, wire.ResponseOptions) (*wire.Response, error)) func(*neutral.Response, wire.ResponseOptions) (*wire.Response, error) {
	return func(r *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
		out, m := SplitMetrics(f.Name, r)
		if u, mu := out.Usage, metricsOf(m); u != nil && mu != nil && sameCounts(*u, *mu) {
			if out == r {
				c := *r
				out = &c
			}
			out.Usage = nil
		}
		return encode(out, opt)
	}
}

// sameCounts reports whether a usage is the counts of the metrics (metricsUsage): nothing more.
func sameCounts(u, m neutral.Usage) bool {
	u.Raw, m.Raw = nil, nil
	return reflect.DeepEqual(u, m)
}

// Field is one field of a JSON object.
type Field struct {
	Name  string
	Value json.RawMessage
}

// Fields lists a JSON object's fields in order.
func Fields(b []byte) ([]Field, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("the body is not a JSON object")
	}
	var out []Field
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, Field{Name: t.(string), Value: v})
	}
	return out, nil
}

// Object writes fields as a JSON object, in order.
func Object(fs []Field) []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range fs {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(MustJSON(f.Name))
		buf.WriteByte(':')
		buf.Write(f.Value)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// OneTurn returns the single user message of a request whose body takes one prompt (a text the caller
// renders in the model's own chat template): no system instructions, one message, from the user.
func OneTurn(origin string, r *neutral.Request) (*neutral.Message, error) {
	if len(r.System) > 0 || len(r.Messages) != 1 || r.Messages[0].Role != neutral.RoleUser {
		return nil, fmt.Errorf("%s: the body takes one prompt, a text in the model's own chat template; render the conversation (system instructions included) into one user message", origin)
	}
	return &r.Messages[0], nil
}

// ---------------------------------------------------------------- text streams

// TextChunk is one chunk of a stream that carries one text: a piece of it and, on the last chunk, the
// stop reason.
type TextChunk struct {
	Text string
	// Stop is the family's stop word, set on the last chunk only.
	Stop string
	// Usage counts what the chunk reports; nil when it reports none. A count of it that is no count is
	// left out and named in its Unread, the others read.
	Usage *neutral.Usage
	// Kept are the chunk's other fields, kept on the last chunk for the end event.
	Kept map[string]json.RawMessage
}

// TextFamily is a body family whose response stream is text chunks.
type TextFamily struct {
	Name string
	// Terminal names the chunk that ends a stream, for the error of a cut one.
	Terminal string
	Parse    func(data []byte) (TextChunk, error)
	Render   func(c TextChunk) []byte
	Stop     func(word string) neutral.StopReason
	WireStop func(r neutral.StopReason, detail string) string
}

// NewDecoder reads a response stream: a start, one text part, and at the chunk with a stop reason its
// end, the usage (Bedrock's invocation metrics when the chunk has them, else the chunk's counts) and the
// end event, whose Extra keeps the metrics and the last chunk's other fields under the family's name.
// Chunks are read in buffers b gives, each of at most b.MaxEvent bytes.
func (f TextFamily) NewDecoder(r io.Reader, b wire.Buffers) wire.EventDecoder[neutral.Event] {
	return &textDecoder{f: f, chunks: NewChunkReader(f.Name, r, b)}
}

type textDecoder struct {
	f       TextFamily
	chunks  *ChunkReader
	q       streamq.Queue
	started bool
	open    bool
	usage   *neutral.Usage
	err     error
}

func (d *textDecoder) Raw() wire.RawEvent { return d.q.Raw() }

func (d *textDecoder) Next() (neutral.Event, error) {
	for d.q.Len() == 0 {
		if err := d.step(); err != nil {
			return neutral.Event{}, err
		}
	}
	return d.q.Pop(), nil
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *textDecoder) Buffered() int { return d.chunks.Buffered() + d.q.Len() }

// step reads the next wire event (or the end of input) and queues the events it decodes; an error is the
// one Next returns.
func (d *textDecoder) step() error {
	if d.err != nil {
		return d.err
	}
	data, exc, err := d.chunks.Next()
	switch {
	case err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF): // the input ended, between or inside frames
		d.err = wire.Truncated(d.f.Name, d.f.Terminal)
	case err != nil:
		d.err = err
	case exc != nil:
		d.q.Cur = d.chunks.Raw()
		d.q.Emit(neutral.Event{Type: neutral.EventError, Error: exc})
		d.err = io.EOF
	default:
		d.q.Cur = d.chunks.Raw()
		if err := d.handle(data); err != nil {
			d.err = err
		}
	}
	return nil
}

// Ready reports whether Next returns without reading: an event is queued, or the reader has a complete
// wire event buffered (decoded here, so that one yielding no event is not mistaken for one that does).
func (d *textDecoder) Ready() bool {
	for d.q.Len() == 0 {
		if !d.chunks.Ready() {
			return false
		}
		if d.step() != nil {
			return true
		}
	}
	return true
}

func (d *textDecoder) handle(data []byte) error {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return fmt.Errorf("%s: chunk: %w", d.f.Name, err)
	}
	metrics := all[MetricsField]
	c, err := d.f.Parse(data)
	if err != nil {
		return fmt.Errorf("%s: chunk: %w", d.f.Name, err)
	}
	if !d.started {
		d.started = true
		d.q.Emit(neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{Origin: d.f.Name}})
	}
	if c.Text != "" {
		if !d.open {
			d.open = true
			d.q.Emit(neutral.Event{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartText}})
		}
		d.q.Emit(neutral.Event{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: c.Text}})
	}
	if c.Usage != nil {
		d.usage = mergeCounts(d.usage, c.Usage, data)
	}
	if c.Stop == "" {
		return nil
	}
	if d.open {
		d.q.Emit(neutral.Event{Type: neutral.EventPartEnd, Index: 0})
	}
	end := &neutral.Response{StopReason: d.f.Stop(c.Stop), StopDetail: c.Stop}
	if metrics != nil {
		end.Extra.Set(d.f.Name, MetricsField, metrics)
		if d.usage == nil { // the metrics are the usage where the chunks state no counts
			u, err := metricsUsage(metrics)
			if err != nil {
				return fmt.Errorf("%s: %w", d.f.Name, err)
			}
			if u != nil {
				u.Raw = metrics
				d.usage = u
			}
		}
	}
	for _, k := range sortedKeys(c.Kept) {
		end.Extra.Set(d.f.Name, k, c.Kept[k])
	}
	if d.usage != nil {
		d.q.Emit(neutral.Event{Type: neutral.EventUsage, Usage: d.usage})
	}
	end.Usage = d.usage
	d.q.Emit(neutral.Event{Type: neutral.EventEnd, Response: end})
	d.err = io.EOF
	return nil
}

// mergeCounts takes a chunk's counts (read from the chunk data) over the ones so far (a chunk may report
// only some). A count unread before stays so but where the chunk reads it again.
func mergeCounts(prev, next *neutral.Usage, data []byte) *neutral.Usage {
	if prev == nil {
		u := *next
		return &u
	}
	u := *prev
	if next.Reported.Has(neutral.UsageInputTokens) { // a reported 0 is a report
		u.InputTokens = next.InputTokens
	}
	if next.Reported.Has(neutral.UsageOutputTokens) {
		u.OutputTokens = next.OutputTokens
	}
	u.Reported |= next.Reported // each chunk states its own counts; the stream's are their union
	if len(prev.Unread) > 0 || len(next.Unread) > 0 {
		// neutral.Merge's rule: the counts the chunk (its data, where they are members) reads again
		// are no longer unread
		read := *next // the chunk's own counts, which say what it reads again
		read.Raw = data
		u.Unread = neutral.Merge(&neutral.Usage{Unread: prev.Unread}, &read).Unread
		// a count the chunk states it could not read is no longer the one an earlier chunk gave
		for _, c := range next.Unread {
			if c.Count.Map != "" || next.States(c.Count) {
				continue
			}
			if c.Count.Field&neutral.UsageInputTokens != 0 {
				u.InputTokens = 0
			}
			if c.Count.Field&neutral.UsageOutputTokens != 0 {
				u.OutputTokens = 0
			}
			u.Reported &^= c.Count.Field
		}
	}
	return &u
}

// CountValue is what an encoder writes for the count c of a usage in its member name: n where the usage
// states it (neutral.Usage.States); where it does not, the value it came as in that member when it came
// as no count (Unstated, an unread count of that name), and nothing (ok false) otherwise: a count no one
// stated is never written, as 0 or otherwise.
func CountValue(u *neutral.Usage, name string, n int, c neutral.UsageCount) (v any, ok bool) {
	if u.States(c) {
		return n, true
	}
	if u.Unstated(c) {
		for _, x := range u.Unread {
			if x.Count == c && x.Name == name {
				return x.Value, true
			}
		}
	}
	return nil, false
}

// metricsOf is metricsUsage's usage, nil where it has none or cannot be read.
func metricsOf(raw json.RawMessage) *neutral.Usage {
	u, _ := metricsUsage(raw)
	return u
}

// MetricsUsage reads Bedrock's invocation metrics as a usage object (wire.UsageDecoder), for the text
// families, whose stream decoders and scanners read the metrics so where the chunks carry no counts.
func MetricsUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := metricsUsage(raw)
	return u, "", err
}

// The names of the invocation metrics' counts, where they are unread (neutral.UnreadCount).
const (
	metricsIn  = MetricsField + ".inputTokenCount"
	metricsOut = MetricsField + ".outputTokenCount"
)

// metricsUsage reads the token counts of Bedrock's invocation metrics; nil where they lack one (none
// stated, as null or not at all) and neither is unread. A count that is no count (a string, a fraction, a negative number) is
// left out, named in Unread (metricsIn, metricsOut), the other read, never a count of 0; metrics that
// are no object are an error.
func metricsUsage(raw json.RawMessage) (*neutral.Usage, error) {
	raw = bytes.TrimSpace(raw)
	if jsonscan.IsNull(raw) {
		return nil, nil
	}
	if raw[0] != '{' {
		return nil, fmt.Errorf("%s is not an object: %s", MetricsField, raw)
	}
	in, _ := jsonscan.Find(raw, "inputTokenCount")
	out, _ := jsonscan.Find(raw, "outputTokenCount")
	in, out = bytes.TrimSpace(in), bytes.TrimSpace(out)
	_, hasIn, okIn := jsonscan.Count(in)
	_, hasOut, okOut := jsonscan.Count(out)
	if okIn && okOut && (!hasIn || !hasOut) {
		return nil, nil // a count unread is reported all the same
	}
	u := &neutral.Usage{}
	wire.ReadCount(u, metricsIn, in, &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	wire.ReadCount(u, metricsOut, out, &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	return u, nil
}

// NewEncoder writes events as text chunks: one per text delta, then a last chunk with the stop reason,
// the usage and the end event's kept fields and metrics.
func (f TextFamily) NewEncoder(w io.Writer) wire.EventEncoder[neutral.Event] {
	return &textEncoder{f: f, w: w, written: map[int]int{}, text: map[int]bool{}}
}

type textEncoder struct {
	f       TextFamily
	w       io.Writer
	written map[int]int // bytes of a text part sent
	text    map[int]bool
	usage   *neutral.Usage
}

func (s *textEncoder) send(c TextChunk, metrics json.RawMessage) error {
	b := s.f.Render(c)
	if metrics != nil {
		fs, err := Fields(b)
		if err != nil {
			return err
		}
		b = Object(append(fs, Field{Name: MetricsField, Value: metrics}))
	}
	return WriteChunk(s.w, b)
}

func (s *textEncoder) Write(e neutral.Event) error {
	switch e.Type {
	case neutral.EventPartStart:
		if e.Part.Type == neutral.PartText {
			s.text[e.Index] = true
			return s.flush(e.Index, e.Part.Text)
		}
	case neutral.EventDelta:
		if s.text[e.Index] && e.Delta != nil && e.Delta.Text != "" {
			s.written[e.Index] += len(e.Delta.Text)
			return s.send(TextChunk{Text: e.Delta.Text}, nil)
		}
	case neutral.EventPartEnd:
		if s.text[e.Index] && e.Part != nil {
			return s.flush(e.Index, e.Part.Text)
		}
	case neutral.EventUsage:
		s.usage = e.Usage
	case neutral.EventEnd:
		r := e.Response
		if r == nil {
			r = &neutral.Response{}
		}
		if r.Usage != nil {
			s.usage = r.Usage
		}
		kept := map[string]json.RawMessage{}
		for k, v := range r.Extra.Of(s.f.Name) {
			if k != MetricsField {
				kept[k] = v
			}
		}
		return s.send(TextChunk{Stop: s.f.WireStop(r.StopReason, r.StopDetail), Usage: s.usage, Kept: kept},
			r.Extra.Of(s.f.Name)[MetricsField])
	case neutral.EventError:
		return WriteException(s.w, s.f.Name, e.Error)
	}
	return nil
}

func (s *textEncoder) flush(i int, text string) error {
	if len(text) > s.written[i] {
		t := text[s.written[i]:]
		s.written[i] = len(text)
		return s.send(TextChunk{Text: t}, nil)
	}
	return nil
}

func (s *textEncoder) Close() error { return nil }

func sortedKeys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *textDecoder) Close() { d.chunks.Close() }
