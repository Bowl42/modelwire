package wire

import (
	"bytes"
	"errors"
	"io"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// A passthrough forwards a dialect's answer to a caller of the same dialect as it came, wire event by wire
// event, changing only what a patch says: unknown events, members the patch does not touch, content and
// event order go on as they came. A codec that supports this implements Patcher; API.ReadRaw drives it
// over a stream, API.ReadRawResponse over a whole response.

// BodyPatcher is implemented by codecs whose response bodies can be forwarded in their own dialect with a
// patch, without decoding them: the body is scanned and spliced.
type BodyPatcher interface {
	// PatchBody applies a patch to a whole response body and adds the members add to its usage object;
	// the result may be built in dst (from dst[:0]). An unchanged body comes back as body.
	PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error)
	// ScanBody reads what a response body says of itself without decoding the rest: its usage (only that
	// object; nil when it has none; its Raw the object in body, where the counts are one object), or why
	// it cannot be read (BodyScan.UsageErr: never an error of the scan), and the model it names. A body
	// that is not the dialect's (not JSON, or without the members every answer of
	// the dialect carries: an HTML page, an error object, another dialect's answer) is an error wrapping
	// ErrNotDialectBody, told in the same pass; a codec whose answers are raw media (audio bytes) has no
	// shape to tell and takes any body.
	ScanBody(body []byte) (BodyScan, error)
	// ReportsModel reports whether the dialect's answers name the model they are made by (in a body, and
	// in the events of a stream that Facts.Model reads); a static fact of the dialect.
	ReportsModel() bool
	// BodyReasoning reports whether a body carries reasoning (a thinking block, a reasoning item or
	// member, a thought part), by a narrow scan of where the dialect puts it.
	BodyReasoning(body []byte) (bool, error)
}

// ErrNotDialectBody is wrapped by the error ScanBody returns for a body that is not of the dialect's
// shape.
var ErrNotDialectBody = errors.New("not a body of the dialect")

// BodyScan is what ScanBody reads of a response body.
type BodyScan struct {
	// Usage is the body's usage, read: a count the body states that cannot be read (a count, a unit, a
	// tool count or a charge written as none of them) is left out of it and named in its Unread, the
	// others read all the same (the usage is then partial).
	Usage *neutral.Usage
	// UsageErr is why the body's usage cannot be read at all (Usage is then nil): its usage member is not
	// an object, or not JSON; UnreadUsage is the usage member it was to be read from. The body's other
	// facts are whole.
	UsageErr    error
	UnreadUsage []byte
	// Model spans, in the body, the text of the string naming the model the API answered with (as
	// written, between the quotes); zero where the body names none.
	Model Span
	// Seconds spans, in the body, the length in seconds of the audio a transcription answer states apart
	// from its usage (OpenAI's top-level duration), the number as written; zero where the body states
	// none, or states one that is no length (named in the usage's Unread).
	Seconds Span
	// Stop is why the answer stopped, read as the dialect's decoder reads it (neutral.Response.StopReason),
	// and StopAt spans its own word for it in the body (a finish reason, a status; the text between the
	// quotes), as the decoder's StopDetail is: a status that is no stop yet (a Responses in_progress) is
	// spanned with no Stop. Both empty where the body says nothing of it or the dialect reads none.
	Stop   neutral.StopReason
	StopAt Span
}

// AddUnread records a number the body is metered by outside its usage object (a tool count, an audio
// length) that is none, name where it is, v as written and c the count it stands for
// (neutral.Usage.AddUnread): it is left out of the usage, whose other counts stay, and the usage is
// partial; a body without a usage object has one holding only it. A usage unreadable at all (UsageErr)
// stays so.
func (b *BodyScan) AddUnread(name string, v []byte, c neutral.UsageCount) {
	if b.UsageErr != nil {
		return
	}
	if b.Usage == nil {
		b.Usage = &neutral.Usage{}
	}
	b.Usage.AddUnread(name, v, c)
}

// Patcher is implemented by codecs whose streams, too, can be forwarded with a patch: every method scans
// or splices the wire bytes.
type Patcher interface {
	BodyPatcher
	// PatchEvent applies a patch to the data of one wire event of a stream and adds the members add to the
	// usage object it carries: the patched data is appended to dst, in one copy, and changed reports
	// whether there is any (else out is nil). The spans given (of ev.Data, as Facts.Text gives them) are
	// moved to where they are in the patched data; a patch never changes the text they span. The result
	// reports whether the patch's changes depend on the text of the event (as a reasoning mirror's do), so
	// that the change cannot be repeated on an event of the same shape without scanning it.
	PatchEvent(dst []byte, ev RawEvent, p *patch.Patch, add []patch.Member, spans []Span) (Patched, error)
	// ScanEvent tells what a wire event is into sc (zero when given), reading no more of it than it must;
	// usage is the stream's usage so far (nil before any), which ScanEvent reads and never changes: an
	// event that carries usage reports in Scan.Usage the stream's usage once it is taken (so that a
	// dropped event leaves it as it was), its own report combined with usage as the dialect states its
	// reports combine (a report that restates the whole replaces the one before; one that states only
	// some counts is merged into it, neutral.Merge, a count unread before and read again no longer
	// unread), or, where it cannot read it at all, why (Facts.UsageErr, Scan.TakeUsage): a usage never
	// fails the event, and a count of it that cannot be read is left out of it (neutral.Usage.Unread), the
	// others read. The decoder's usage events carry the same usage. The usage returned belongs to the
	// stream; it may be usage itself.
	ScanEvent(ev RawEvent, usage *neutral.Usage, sc *Scan) error
	// NewRawReader reads wire events in the dialect's stream framing (where the dialect has several, the
	// one ctx says), each at most buf.MaxEvent bytes (an error wrapping ErrEventTooLarge past it; 0:
	// DefaultMaxEvent), in buffers buf gives; NewRawWriter writes them.
	NewRawReader(r io.Reader, buf Buffers, ctx StreamContext) RawReader
	NewRawWriter(w io.Writer) Writer
}

// Buffers is how a stream reader gets the buffer it reads events into: MaxEvent bounds one event (0:
// DefaultMaxEvent), and Pool, where set, lends the buffers (else the library's pool does: Lend). A reader
// holds a buffer only while it holds bytes not consumed or an event it returned: it gives its buffer back
// before a read with nothing buffered (ReadParked), and lends one again for what that read returns; it
// lends one of twice the size each time an event outgrows it (giving the old one back once its bytes
// are copied), and gives its buffer back at the end of input, at an error, at Close: never one an event
// it returned may still be read from.
type Buffers struct {
	MaxEvent int
	Pool     BufferPool
	// Large has the readers that can read events over its threshold as skeletons (LargeReader); nil:
	// every event is read whole, up to MaxEvent
	Large *LargeEvents
	// EOFTail has a server-sent events reader take a last line the input's clean end (io.EOF) cuts for
	// the end of its event (dialect.WithEOFTail)
	EOFTail bool
}

// RawReaderReuser is implemented by patchers whose raw readers can read a stream again (a RawStream read
// into again, dialect.API.ReadRawTo): ReuseRawReader has old, a reader its NewRawReader made, read r as
// a new one made with b and sc would, and reports whether it could; old is closed (its buffers given
// back) already.
type RawReaderReuser interface {
	ReuseRawReader(old RawReader, r io.Reader, b Buffers, sc StreamContext) bool
}

// BufferPool lends stream readers their buffers (dialect.WithBufferPool). Get returns a buffer of
// length n, its contents any; Put takes back a buffer Get returned, which its reader no longer uses. Both
// may be called from several goroutines at once (one per stream).
type BufferPool interface {
	Get(n int) []byte
	Put(b []byte)
}

// StreamScanner scans the events of one stream (Patcher.ScanEvent, keeping what the facts or the usage of
// an event depend on in events before it).
type StreamScanner interface {
	ScanEvent(ev RawEvent, usage *neutral.Usage, sc *Scan) error
	// Unscan forgets what the last ScanEvent kept of its event (it failed, or the event's patch did, and
	// the stream drops the event): the scanner is as it was before that call.
	Unscan()
}

// StreamScanners is implemented by Patchers whose events' facts or usage depend on events before them
// (Gemini's grounding queries, counted once across a stream): RawStream scans each stream with its own
// StreamScanner.
type StreamScanners interface {
	NewStreamScanner() StreamScanner
}

// Patched is what PatchEvent made of an event's data.
type Patched struct {
	// Data is dst with the patched data appended; nil when the patch changes nothing.
	Data []byte
	// TextDependent: the change depends on the event's text (its spans), not only on its shape.
	TextDependent bool
}

// Scan is what a codec's scan tells of a wire event: its Facts (the public facts, with Model and Error
// left for the stream to read from the event as it came), and what only the stream uses.
type Scan struct {
	Facts
	// Usage is the stream's usage so far when the event carries usage (else nil).
	Usage *neutral.Usage
	// ModelAt spans, in Data, the text of the string naming the model the API answers with, as written
	// (between the quotes); zero (End 0) where the event names none (the stream reads it into Facts.Model).
	ModelAt Span
	// StopAt spans, in Data, the text of the string giving why the answer stopped (a finish or stop
	// reason, a final status), as written; zero where the event gives none (the stream reads it into
	// Facts.Stop).
	StopAt Span
	// UsageAt spans, in Data, the usage object the event carries, as written: the one the usage it
	// reports (Usage) was read from (SetUsageAt); zero where the event carries none, or its counts are
	// not one object (the stream reads it into Facts.RawUsage).
	UsageAt Span
	// Noise spans, in Data, string values no fact depends on and no patch changes, that differ from one
	// event to the next of a stream (an obfuscation padding): an event that differs from one before only
	// there, in its text and in numbers is of that one's shape. Noises of them are set.
	Noise  [MaxNoise]Span
	Noises int
	// Fixed spans, in Data, a number a fact depends on (a Chat Completions choice's index, whether the
	// choice is the answer's): an event of the shape of one before it has the same number there.
	Fixed Span
	// Shows: the event shows a client something besides the text it spans (Text) and a tool call's name
	// (ToolCall): a reasoning block's start that carries reasoning itself (redacted or encrypted, or text
	// seen), a tool call's input it does not span that is seen, text it does not span that VisibleText
	// says is seen, a whole part. The stream reads it, with the text
	// spans' text and the media payload, into Facts.Visible.
	Shows bool
	// Stateful: what the scan tells of the event depends on, or changes, what the scanner keeps of the
	// stream (a StreamScanner's announced items, its grounding counts): no other event is taken for this
	// one without being scanned.
	Stateful bool
	// UsageAtEnd: the usage the event carries (read or not), where it is not the final usage
	// (FinalUsage) by what the event says, is the final one if the stream ends cleanly after it without
	// carrying usage again (its terminal event, or the end of input once Complete): Chat Completions'
	// last usage may come on a chunk whose choice is still open, then [DONE].
	UsageAtEnd bool
	// Failed: the event reports an error (the stream reads it into Facts.Error).
	Failed bool
}

// MaxNoise is the number of noise spans Scan holds.
const MaxNoise = 2

// AddNoise adds a span to Noise, for codecs' scans: the span of a string value's text (between the
// quotes); one past MaxNoise is not added.
func (s *Scan) AddNoise(start, end int) {
	if s.Noises < MaxNoise {
		s.Noise[s.Noises] = Span{Start: start, End: end}
		s.Noises++
	}
}

// AddText adds a span of text, for codecs' scans: a span of no text is not added; one past MaxTextSpans
// goes to MoreText.
func (s *Scan) AddText(start, end int, reasoning bool) {
	switch {
	case end <= start:
	case s.Texts < MaxTextSpans:
		s.Text[s.Texts] = Span{start, end, reasoning}
		s.Texts++
	default:
		s.MoreText = append(s.MoreText, Span{start, end, reasoning})
	}
}

// SetModel spans the model a string value d[start:end] (with its quotes) names, for codecs' scans; a
// value that is not a non-empty string is not spanned.
func (s *Scan) SetModel(d []byte, start, end int) {
	s.ModelAt = StringSpan(d, start, end) // of a model named twice the last holds; none where it is no string
}

// ResetStop forgets the stop an event's scan took, for a member that gives it named again (a decoder
// reads the last): the stop is then the later one's, if it gives one.
func (s *Scan) ResetStop() { s.Stop, s.StopAt = "", Span{} }

// SetStop records the stop an event gives, for codecs' scans: read, the dialect's reading (of the text, a
// function that converts it for a call of its own, allocating nothing), of the string value d[start:end]
// (with its quotes), spanned as its detail (Facts.StopDetail). A value that is not a
// non-empty string, or that read takes for no stop (a "null" while generating), gives none; the first
// stop an event gives is kept. A nil read gives none: the dialect's answers state no stop.
func (s *Scan) SetStop(d []byte, start, end int, read func([]byte) neutral.StopReason) {
	if s.Stop != "" || read == nil {
		return
	}
	if sp := StringSpan(d, start, end); sp.End > 0 {
		if r := read(Unquoted(d, sp)); r != "" {
			s.StopAt, s.Stop = sp, r
		}
	}
}

// StopAs records the stop r an event gives, for codecs' scans that read it from more than one value:
// the string value d[start:end] (with its quotes) is its detail (Facts.StopDetail). The first stop an
// event gives is kept.
func (s *Scan) StopAs(d []byte, start, end int, r neutral.StopReason) {
	if s.Stop != "" || r == "" {
		return
	}
	if sp := StringSpan(d, start, end); sp.End > 0 {
		s.StopAt = sp
	}
	s.Stop = r
}

// TakeUsage records the usage object raw (a subslice of d) an event carries, for codecs' scans: the usage
// read from it (u, its counts that cannot be read in its Unread, Facts.UsageCountErr), or, where it cannot
// be read at all, why (err, Facts.UsageErr), the event's other facts kept whole. FinalUsage is the codec's
// to set. A codec whose stream's usage combines several events' takes the event's own with TakeUsage, then
// sets Usage to the stream's.
func (s *Scan) TakeUsage(d, raw []byte, u *neutral.Usage, err error) {
	s.DropUsage() // of a usage member named twice, the last holds, as a decoder reads it
	s.SetUsageAt(d, raw)
	if err != nil {
		s.UsageErr = err
		return
	}
	s.Usage = u
	s.UsageCountErr = u.UnreadErr()
}

// DropUsage forgets the usage an event's scan took (TakeUsage), for a usage member named again with null:
// a decoder reads the last, so the event carries none.
func (s *Scan) DropUsage() {
	s.Usage, s.UsageErr, s.UsageCountErr, s.UsageAt = nil, nil, nil, Span{}
}

// SetUsageAt spans the usage object raw, a subslice of d (as jsonscan returns a member's value), for
// codecs' scans; raw that is not one is not spanned.
func (s *Scan) SetUsageAt(d, raw []byte) {
	if sp := SubSpan(d, raw); sp.End > sp.Start {
		s.UsageAt = sp
	}
}

// SubSpan spans sub in d, where sub is a subslice of d (found by the slices' capacities and addresses,
// never by searching); zero where it is not one.
func SubSpan(d, sub []byte) Span {
	if len(sub) == 0 || len(d) == 0 {
		return Span{}
	}
	at := cap(d) - cap(sub)
	if at < 0 || at+len(sub) > len(d) || &d[at] != &sub[0] {
		return Span{}
	}
	return Span{Start: at, End: at + len(sub)}
}

// StringSpan spans the text of a non-empty JSON string value d[start:end] (with its quotes); zero for
// any other value.
func StringSpan(d []byte, start, end int) Span {
	if end-start > 2 && d[start] == '"' && d[end-1] == '"' {
		return Span{Start: start + 1, End: end - 1}
	}
	return Span{}
}

// Unquoted is the text of the JSON string d[sp] spans (StringSpan) as a reader reads it: its bytes where
// it has no escapes (allocating nothing), else unescaped into bytes of its own ("max\u005ftokens" is
// max_tokens); nil where it is no string.
func Unquoted(d []byte, sp Span) []byte {
	if sp.End <= sp.Start || sp.Start < 1 || sp.End+1 > len(d) {
		return nil
	}
	t := d[sp.Start:sp.End]
	if bytes.IndexByte(t, '\\') < 0 {
		return t
	}
	s, ok := jsonscan.String(d[sp.Start-1 : sp.End+1])
	if !ok {
		return nil
	}
	return []byte(s)
}

// Span is a part of a wire event's Data: Data[Start:End], with Reasoning set when the text spanned is
// reasoning, not the answer.
type Span struct {
	Start, End int
	Reasoning  bool
}

// MaxTextSpans is the number of text spans Facts holds in Text; an event with more has the rest in
// MoreText.
const MaxTextSpans = 4

// Facts is what a wire event is, from the one scan of it, made on its bytes as they came: a patch
// applied after (dialect.WithPatch) changes the event written, never its facts. Package dialect gives it
// to callers as dialect.Facts.
type Facts struct {
	// Malformed: the event is not one its dialect sends (its data is not the JSON the dialect writes: a
	// line of text, an HTML fragment, JSON cut short), forwarded all the same: patched (as it came where
	// the patch changes nothing in it), or unpatched where the caller asked (dialect.WithForwardMalformed
	// or a report's decision). It tells nothing else (every other fact is zero), the stream as it was
	// before it (dialect.ErrMalformedEvent).
	Malformed bool
	// Heartbeat: the event only keeps the connection alive (a comment, a ping, an empty delta of an item
	// the stream never announced).
	Heartbeat bool
	// Content: the event carries content: text, reasoning, a signature, a citation, a tool call, a whole
	// part (media, a server tool result, an opaque block) — as neutral.Event.HasContent says of a decoded
	// event.
	Content bool
	// Answer: the event carries the first content of the answer (text, a tool call, a refusal; not
	// reasoning): the answer has started. Set on one event of a stream at most, by dialects that tell.
	Answer bool
	// ReasoningStart: the event starts a block of reasoning (thinking), with or without text, where the
	// dialect announces reasoning in blocks: Anthropic's thinking and redacted_thinking blocks, a
	// Responses reasoning item, an Interactions thought step. Dialects that stream reasoning only as text
	// (Chat Completions' reasoning members, Gemini's thought parts) mark its text spans Reasoning instead.
	ReasoningStart bool
	// Visible: the event carries what a client sees as output (any event that does, not only the first):
	// answer or reasoning text that holds a character other than white space, control and format characters
	// (VisibleText: "\u200b" or " \n" alone is not seen), the start of a reasoning block that carries
	// reasoning itself (redacted or encrypted reasoning with data, or text seen), a tool call (its name, or
	// arguments text seen), a whole part (media, a server tool's call or result), the next bytes of a speech
	// stream's media. An opening that only names a role or starts a message, an empty text or reasoning
	// block (Anthropic's thinking block, a Responses reasoning item or an Interactions thought step with no
	// text or encrypted content: what is seen of it starts with its first delta whose text is), a signature,
	// a citation and a heartbeat are not visible: an upstream that opens a reasoning block and then only
	// keeps the connection alive has shown nothing yet. Decided in the one scan of the event, on its text as
	// written: nothing is decoded for it.
	Visible bool
	// ToolCall: the event starts a tool call the answer makes for the caller to run, naming its tool (a
	// function or custom tool call; not a server tool's, which the API runs). NameOnly: the event is
	// Visible for that name alone, nothing else of it seen (the call's arguments not begun, or white
	// space so far): a caller that waits for content takes its first arguments, not its name.
	ToolCall, NameOnly bool
	// Usage: the event carries usage, read. FinalUsage: it carries the stream's final usage, definitively
	// (dialect.RawStream.AddUsage may add to it), read or not (UsageErr).
	Usage      bool
	FinalUsage bool
	// Terminal: the dialect's stream ends with the event; Complete: the input may end after it without
	// having been cut short (a dialect whose terminal marker is optional, once a finish reason came).
	Terminal bool
	Complete bool
	// KeysKnown: Escaped and UsageKey were read (dialect.WithKeyFacts), from the event's data as it
	// came; false (and they say nothing) without it, and for an event whose data was not read as JSON: a
	// comment, a malformed event, a raw media chunk, an event read as a skeleton (WithLargeEvents), whose
	// strings are elsewhere. Escaped: the data
	// has a backslash, which JSON has only in strings: a key or a value is written with an escape.
	// UsageKey, where Escaped is false (else false): an object at some depth has a member whose key is
	// written "usage" (the string, then white space or none, then a colon); without escapes, no string
	// holds those bytes, so this is exact.
	KeysKnown, Escaped, UsageKey bool
	// UsageErr is why the usage the event carries (RawUsage) cannot be read at all: its usage member is
	// not an object, or not JSON. Usage is then false; the event's other facts are whole (a metering
	// field the dialect cannot read never fails the event that carries it). Nil where the event carries
	// no usage, or its usage was read.
	UsageErr error
	// UsageCountErr is why counts of the usage the event itself carries (RawUsage; Usage set) are left
	// out of it: a count, a unit, a tool count or a charge written as none of them (a
	// *neutral.UnreadCountsError naming them); the other counts are read. Members the dialect does not
	// read as counts never make one. Nil where every count the event stated was read. The stream's own
	// is dialect.EventScanner.UsageCountErr, which a later event may read again.
	UsageCountErr error
	// Error is the error the event reports (an error event, an exception, a failed response), read from
	// its bytes by the dialect's own error reading: kind, status where the dialect gives one, type, code,
	// message and, where the dialect documents the case, Reason (ReasonModeration for a content
	// rejection). It is the upstream's own error, as it came, not sanitised: what a caller sees of it is
	// the gateway's choice. Nil when the event reports none.
	Error *neutral.Error
	// RawUsage is the usage object the event carries, as it came (before any patch or AddUsage changes
	// it): the bytes Usage's counts were read from, a subslice of the event's data as the reader gave it
	// (for an AWS event-stream chunk, its decoded JSON), for a ledger to keep the upstream's own figures.
	// Nil where the event carries no usage, or its counts are not one JSON object; where a dialect
	// reports usage over several events (Anthropic: input in message_start, output in message_delta),
	// each event's is its own object, and the one with FinalUsage carries the final one. Valid until the
	// next event: a caller that keeps it copies it.
	RawUsage []byte
	// Stop is why the answer stopped, on an event that says so, read as the dialect's decoder reads it
	// (neutral.Response.StopReason): the answer's (the first choice or candidate, as the decoder takes
	// it), a stop for tool results where the dialect tells one by the answer's calls (Gemini's STOP after
	// a functionCall, a Responses completed with a function call), the one a decoder takes where an
	// event gives two (a finishReason over a blocked prompt's blockReason). The stream's is the last an
	// event gives. Empty where the event says nothing of it. StopDetail is the dialect's own word for it,
	// as the event gives it (the JSON string's text as written, before any patch; a Gemini blocked
	// prompt's blockReason), valid until the next event; nil where the event gives none, or the dialect
	// reads it decoded (Bedrock's text families).
	Stop       neutral.StopReason
	StopDetail []byte
	// Model is the model the upstream says answers, as the event names it before any patch renames it:
	// the JSON string's text as written (escapes as they came; model names have none in practice). Nil
	// where the event names none; whether the dialect names it at all is dialect.API.ReportsModel. Valid
	// until the next event.
	Model []byte
	// Text spans, in the event's Data (as patched), the text of the text and reasoning deltas the event
	// carries, as written (escaped JSON string content, never empty): for estimating tokens and scanning
	// without decoding. Texts of Text are set; an event with more than MaxTextSpans has the rest in
	// MoreText, in order (nothing is left out; valid until the next event). TextSpans gives them all.
	Text     [MaxTextSpans]Span
	Texts    int
	MoreText []Span
	// Media spans, in the event's Data (as patched), the media payload the event carries (the next audio
	// bytes of a speech stream), as written: a JSON string's text, encoded as MediaEncoding says
	// ("base64", "hex"), or the whole of Data for a raw byte stream ("raw"). Zero (and MediaEncoding
	// empty) where the event carries none. A payload that repeats the whole answer's media (MiniMax's
	// aggregated audio on its last chunk) is not spanned: it is not the next bytes.
	Media         Span
	MediaEncoding string
}

// TextSpans are all the event's text spans: Text's, then MoreText (which costs an allocation only for an
// event that has more than MaxTextSpans).
func (f *Facts) TextSpans() []Span {
	if len(f.MoreText) == 0 {
		return f.Text[:f.Texts]
	}
	return append(f.Text[:f.Texts:f.Texts], f.MoreText...)
}

// RawReader reads wire events; io.EOF at the end of input. An event's Data (and Frame) is valid until
// the next call: the reader may reuse its buffer, and a caller that keeps an event copies it.
type RawReader interface {
	Next() (RawEvent, error)
}

// Writer writes wire events as a dialect frames them (server-sent events, AWS event-stream
// messages); codecs implement it.
type Writer interface {
	Write(ev RawEvent) error
}

// Buffered is implemented by stream readers and decoders that read ahead: Buffered is the number of
// bytes read from the input and not yet consumed; Ready reports whether the next call to Next returns
// without reading the input (a complete event is buffered, or the input has ended or failed). Ready may
// say false when unsure, never true when a read would follow.
type Buffered interface {
	Buffered() int
	Ready() bool
}

// Reframer is implemented by readers whose frames carry an event's data as it is (Data a subslice of
// Frame): Reframe completes the frame of an event whose data changed. frame holds ev.Frame up to where
// the data begins and then the new data; Reframe appends what follows the data in ev.Frame and sets what
// depends on the data (an AWS event-stream message's length and checksums). Readers that do not
// implement it have changed events framed again by the writer.
type Reframer interface {
	Reframe(frame []byte, ev RawEvent) []byte
}
