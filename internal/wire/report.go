package wire

import (
	"encoding/binary"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/Bowl42/modelwire/neutral"
)

// ReportLost wraps a stream encoder so that the caller decides, before an event is written, whether what
// the dialect cannot carry of it may be lost. The events are checked as the response they make so far:
// as a part starts (and as it ends, where the end adds what decides a loss), and as a delta adds data
// other than text (a signature, encrypted reasoning, a citation), the parts so far, their text aside, are
// encoded as a whole response by encode (the dialect's EncodeResponse) and streamOnly (what the dialect's
// stream carries less of than a whole response). So a loss across parts (a second text joined to the
// first, one reasoning field holding two parts') is found as the part that makes it starts, before
// anything of it is written. At the end event the whole response is checked again, as the backstop.
//
// An event whose check finds a loss of a code opt.AllowLoss does not name is not written: Write returns
// a *Refused listing those losses (reported to opt.Diag too), and the stream takes no more events.
// Allowed losses are reported once, at the end, as the whole response's. Without opt.Diag it returns enc
// as it is.
//
// key (LossKey) names everything besides the parts that decides what the encoder loses of them: the
// dialect, and the values of the options its encoder reads to decide (a reasoning field, the field a model replays
// reasoning in). What the parts so far lose depends only on key and on the parts' loss signatures (lossSig:
// every value of a part an encoder reads to decide a loss, its text aside), so it is found once per exact
// signature and kept: a stream pays a lookup per part. Citations and tool calls enter the signature
// (citation kinds and which of their fields are set; tool names, kinds and whether the arguments are valid
// JSON). Parts whose losses depend on values a signature does not hold (media, raw blocks, tool records)
// are checked each time.
func ReportLost(key string, enc EventEncoder[neutral.Event], opt ResponseOptions, encode func(*neutral.Response, ResponseOptions) (*Response, error),
	streamOnly ...func(*neutral.Response, ResponseOptions)) EventEncoder[neutral.Event] {
	if opt.Diag == nil {
		return enc
	}
	l := &lossReporter{enc: enc, opt: opt, encode: encode, more: streamOnly}
	l.key = appendStr(l.keyBuf[:0], key)
	shapesMu.RLock()
	hint := lossHints[string(l.key)]
	shapesMu.RUnlock()
	if hint > 0 && opt.Diag.Issues == nil {
		opt.Diag.Issues = make([]Issue, 0, hint) // what a stream to this target lost last: one allocation
	}
	return l
}

// Refused is the error of a stream encoder (ReportLost) for an event that would lose what the caller did
// not allow: nothing of the event was written.
type Refused struct{ Issues []Issue }

func (e *Refused) Error() string {
	var b strings.Builder
	b.WriteString("the dialect cannot carry")
	for i, is := range e.Issues {
		if i > 0 {
			b.WriteString(";")
		}
		b.WriteString(" " + is.Path + " (" + is.Code + ")")
	}
	return b.String()
}

type lossReporter struct {
	enc    EventEncoder[neutral.Event]
	opt    ResponseOptions
	encode func(*neutral.Response, ResponseOptions) (*Response, error)
	more   []func(*neutral.Response, ResponseOptions)
	acc    neutral.Accumulator
	broken bool
	err    error
	// parts are the parts being streamed, by index: what of each decides a loss, as far as it came
	parts []seenPart
	first [4]seenPart // the parts of most streams, without an allocation
	// path are the cache's nodes for the parts so far: path[j] stands for parts 0..j-1 (path[0] for none,
	// the key's root); key, sig and names are buffers signatures are built in
	path     []*sigNode
	key, sig []byte
	cmp      []byte
	keyBuf   [64]byte
	pathBuf  [6]*sigNode
	names    []string
	resp     []neutral.Part
}

// seenPart is what of a part streamed decides what a dialect loses of it (its text never does).
type seenPart struct {
	open                       bool
	typ                        neutral.PartType
	origin, signature, id      string
	group                      string
	text, rtext                bool // whether the part, or its reasoning, has text yet
	reasoning                  *neutral.Reasoning
	citations                  []neutral.Citation
	extra                      neutral.Extra
	cache                      *neutral.Cache
	call                       *neutral.ToolCall
	media, raw, server, result bool
	// audio is an audio part's description (its transcript marked as text is: a mark, never the text);
	// data: the part's media has bytes (Media.Data stands for them with a mark)
	audio *neutral.SpokenAudio
	data  bool
	// whole is the part itself where it holds media, a raw block or a tool record (rare: kept whole, its
	// media's bytes a mark: what is kept never grows with the media)
	whole *neutral.Part
}

// payloadMark stands for media bytes in what the reporter keeps: whether a part has bytes may decide a
// loss, how many never does. Encoders only read it.
var payloadMark = []byte{0}

// withoutPayload is p with its media's bytes (where it has any) a mark, its audio's transcript a mark:
// what the reporter keeps of a part is bounded, whatever the media's or the transcript's length.
func withoutPayload(p neutral.Part) neutral.Part {
	if p.Media != nil && len(p.Media.Data) > 0 {
		m := *p.Media
		m.Data = payloadMark
		p.Media = &m
	}
	if p.Audio != nil && p.Audio.Transcript != "" {
		a := *p.Audio
		a.Transcript = "-"
		p.Audio = &a
	}
	return p
}

func seen(p neutral.Part) seenPart {
	p = withoutPayload(p)
	var whole *neutral.Part
	if p.Media != nil || p.Raw != nil || p.ServerToolCall != nil || p.ServerToolResult != nil || p.ToolResult != nil {
		c := p
		whole = &c
	}
	return seenPart{whole: whole, open: true, typ: p.Type, origin: p.Origin, signature: p.Signature, id: p.ID, group: p.Group,
		text: p.Text != "", rtext: p.Reasoning != nil && p.Reasoning.Text != "", reasoning: p.Reasoning, citations: p.Citations, extra: p.Extra, cache: p.Cache, call: p.ToolCall,
		media: p.Media != nil, raw: p.Raw != nil, server: p.ServerToolCall != nil || p.ServerToolResult != nil, result: p.ToolResult != nil,
		audio: p.Audio, data: p.Media != nil && len(p.Media.Data) > 0}
}

// part is the part a seenPart stands for, for a check: its text and its reasoning's a mark where it had
// any (what a loss is never depends on how much text there is).
func (s seenPart) part() neutral.Part {
	var p neutral.Part
	if s.whole != nil {
		p = *s.whole
	}
	p.Type, p.Origin, p.Signature, p.ID, p.Group, p.Citations, p.Extra, p.Cache, p.ToolCall = s.typ, s.origin, s.signature, s.id, s.group, s.citations, s.extra, s.cache, s.call
	p.Text = ""
	if s.text {
		p.Text = "-"
	}
	p.Reasoning = s.reasoning
	if r := s.reasoning; r != nil && (r.Text != "" || s.rtext) {
		c := *r
		c.Text = "-"
		p.Reasoning = &c
	}
	p.Audio = s.audio
	if s.data {
		m := neutral.Media{}
		if p.Media != nil {
			m = *p.Media
		}
		m.Data = payloadMark
		p.Media = &m
	}
	return p
}

// cacheable reports whether what a part loses depends only on its loss signature: not for media, raw
// blocks, tool records, or an audio part's description (checked in full each time it changes; audio parts
// are few).
func (s seenPart) cacheable() bool { return s.whole == nil && s.audio == nil && !s.data }

func (l *lossReporter) Write(e neutral.Event) error {
	if l.err != nil {
		return l.err
	}
	sp, _ := l.partAt(e.Index)
	if !l.broken && l.acc.Add(bounded(e, sp.data)) != nil {
		l.broken = true // events the accumulator does not take: the encoder says what is wrong with them
	}
	var refused []Issue
	switch e.Type {
	case neutral.EventPartStart:
		if e.Part != nil {
			refused = l.part(e.Index, seen(*e.Part))
		}
	case neutral.EventPartEnd, neutral.EventDelta:
		// what the event says merged into the part as it came, and checked where that changes what decides
		// a loss: one path for ends and deltas
		sp, ok := l.partAt(e.Index)
		if !ok {
			if e.Part != nil {
				refused = l.part(e.Index, seen(*e.Part))
			}
			break
		}
		next := sp
		if e.Type == neutral.EventPartEnd {
			if e.Part != nil {
				next = mergedEnd(sp, *e.Part)
			}
		} else if d := e.Delta; d != nil {
			if d.Signature == "" && d.Encrypted == "" && d.Citation == nil && d.Media == nil && (d.Text == "" || sp.text || sp.rtext) {
				break // more text of a part that has some: nothing that decides a loss
			}
			next = mergedDelta(sp, d)
		}
		if l.changed(sp, next) {
			refused = l.part(e.Index, next)
		} else {
			l.parts[e.Index] = next
		}
	case neutral.EventEnd:
		if !l.broken {
			if r, _ := l.acc.Response(); r != nil {
				refused = l.whole(r)
			}
		}
	}
	if len(refused) > 0 {
		l.err = &Refused{Issues: refused}
		return l.err
	}
	return l.enc.Write(e)
}

func (l *lossReporter) partAt(i int) (seenPart, bool) {
	if i < 0 || i >= len(l.parts) || !l.parts[i].open {
		return seenPart{}, false
	}
	return l.parts[i], true
}

// bounded is an event as the reporter's accumulator takes it: a part's media bytes a mark, and an audio
// delta's bytes a mark for a part that has none yet, else none (whether there are any is what may decide a
// loss), so that the media bytes it holds stay constant however long the media streamed. Text,
// transcript deltas included, still accumulates: what it holds grows with the text, not the audio.
func bounded(e neutral.Event, hasData bool) neutral.Event {
	switch {
	case e.Part != nil && (e.Part.Media != nil && len(e.Part.Media.Data) > 0 || e.Part.Audio != nil && e.Part.Audio.Transcript != ""):
		p := withoutPayload(*e.Part)
		e.Part = &p
	case e.Delta != nil && e.Delta.Media != nil:
		d := *e.Delta
		m := *d.Media
		m.Data = nil
		if len(d.Media.Data) > 0 && !hasData {
			m.Data = payloadMark
		}
		d.Media = &m
		e.Delta = &d
	}
	return e
}

// mergedDelta is a part with what a delta adds: its first text (the part's, its reasoning's, an audio
// part's transcript), a signature, encrypted reasoning, a citation, media bytes and a media type.
func mergedDelta(sp seenPart, d *neutral.Delta) seenPart {
	if d.Text != "" {
		switch sp.typ {
		case neutral.PartReasoning:
			sp.rtext = true
		case neutral.PartAudio:
			a := neutral.SpokenAudio{}
			if sp.audio != nil {
				a = *sp.audio
			}
			a.Transcript = "-"
			sp.audio = &a
		default:
			sp.text = true
		}
	}
	if m := d.Media; m != nil {
		sp.data = sp.data || len(m.Data) > 0
		if m.MIMEType != "" && (sp.whole == nil || sp.whole.Media == nil || sp.whole.Media.MIMEType == "") {
			w := neutral.Part{}
			if sp.whole != nil {
				w = *sp.whole
			}
			mm := neutral.Media{}
			if w.Media != nil {
				mm = *w.Media
			}
			mm.MIMEType, mm.Data = m.MIMEType, nil
			w.Media = &mm
			sp.whole, sp.media = &w, true
		}
	}
	if d.Signature != "" {
		sp.signature = d.Signature
	}
	if d.Encrypted != "" || d.Text != "" && sp.typ == neutral.PartReasoning && sp.reasoning == nil {
		r := neutral.Reasoning{}
		if sp.reasoning != nil {
			r = *sp.reasoning
		}
		if d.Encrypted != "" {
			r.Encrypted = d.Encrypted
		}
		sp.reasoning = &r
	}
	if d.Citation != nil {
		sp.citations = append(append([]neutral.Citation(nil), sp.citations...), *d.Citation)
	}
	return sp
}

// mergedEnd is a part with what its end event says: every field the end sets over the start's, its text
// and its reasoning's text where the end has them.
func mergedEnd(start seenPart, end neutral.Part) seenPart {
	e := seen(end)
	if e.origin == "" {
		e.origin = start.origin
	}
	if e.signature == "" {
		e.signature = start.signature
	}
	if e.id == "" {
		e.id = start.id
	}
	if e.group == "" {
		e.group = start.group
	}
	e.text = e.text || start.text
	e.rtext = e.rtext || start.rtext
	if e.reasoning == nil {
		e.reasoning = start.reasoning
	}
	if len(e.citations) < len(start.citations) {
		e.citations = start.citations
	}
	if e.extra == nil {
		e.extra = start.extra
	}
	if e.cache == nil {
		e.cache = start.cache
	}
	if e.call == nil {
		e.call = start.call
	}
	if e.whole == nil && start.whole != nil {
		e.whole, e.media, e.raw, e.server, e.result = start.whole, start.media, start.raw, start.server, start.result
	}
	if e.audio == nil {
		e.audio = start.audio
	}
	e.data = e.data || start.data
	return e
}

// changed reports whether what decides a part's losses changed: its loss signature, or, for a part not
// signed (cacheable), its media, raw block or tool records.
func (l *lossReporter) changed(a, b seenPart) bool {
	if a.whole != b.whole || a.cacheable() != b.cacheable() || a.data != b.data || a.audio != b.audio {
		return true
	}
	if a.typ != b.typ || a.origin != b.origin || a.open != b.open || a.text != b.text || a.rtext != b.rtext ||
		(a.signature != "") != (b.signature != "") || (a.id != "") != (b.id != "") || (a.group != "") != (b.group != "") ||
		(a.reasoning == nil) != (b.reasoning == nil) || (a.cache == nil) != (b.cache == nil) || (a.call == nil) != (b.call == nil) ||
		len(a.citations) != len(b.citations) || len(a.extra) != len(b.extra) {
		return true
	}
	if a.reasoning != nil && (a.reasoning.Text != "") != (b.reasoning.Text != "") || a.reasoning != nil && (a.reasoning.Encrypted != "") != (b.reasoning.Encrypted != "") ||
		a.reasoning != nil && a.reasoning.Summary != b.reasoning.Summary || a.cache != nil && a.cache.TTL != b.cache.TTL {
		return true
	}
	if a.call != nil && (a.call != b.call || len(a.call.Arguments) != len(b.call.Arguments)) ||
		!sameCitations(a.citations, b.citations) {
		// what a call or citations decide is the signature's to compare
		l.cmp = l.lossSig(l.cmp[:0], a)
		n := len(l.cmp)
		l.cmp = l.lossSig(l.cmp, b)
		return string(l.cmp[:n]) != string(l.cmp[n:])
	}
	for d, fs := range b.extra {
		old, ok := a.extra[d]
		if !ok || len(old) != len(fs) {
			return true
		}
		for k, v := range fs {
			w, ok := old[k]
			if !ok || isMarker(k) && string(w) != string(v) {
				return true
			}
		}
	}
	return false
}

// sameCitations reports whether two parts' citations are the same ones (the same slice: none added).
func sameCitations(a, b []neutral.Citation) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// part takes what part i says now and checks the parts so far: it returns the losses not allowed.
func (l *lossReporter) part(i int, p seenPart) []Issue {
	if l.parts == nil {
		l.parts = l.first[:0]
	}
	for len(l.parts) <= i {
		l.parts = append(l.parts, seenPart{})
	}
	l.parts[i] = p
	var found []Issue
	if n := l.walk(i); n != nil {
		shapesMu.RLock()
		v, done := n.found, n.done
		shapesMu.RUnlock()
		if done {
			found = v
		} else {
			found = l.check()
			shapesMu.Lock()
			n.found, n.done = found, true
			shapesMu.Unlock()
		}
	} else {
		found = l.check()
	}
	var refused []Issue
	for _, is := range found {
		if !l.allowed(is.Code) {
			refused = append(refused, is)
		}
	}
	for _, is := range refused {
		l.opt.Diag.Add(is)
	}
	return refused
}

// lossSig appends the loss signature of a part: every value of it an encoder reads to decide what it
// loses of the part, exactly (its type, origin, cache, tool call name and kind, its citations' kinds, the
// values of its Extra's private markers, which steer encoders) or as whether it is set where only that
// decides (its text, signature, encrypted reasoning, ids, a call's arguments and whether they are JSON,
// the other Extra fields, which encoders write as they are or report as lost by name). A part whose losses
// depend on more (media, a raw block, a tool record) is not signed (cacheable).
func (l *lossReporter) lossSig(b []byte, p seenPart) []byte {
	// an unambiguous encoding: every string length-prefixed, every list counted, every optional section
	// marked present or not, flags packed in bytes of a fixed meaning
	b = appendStr(b, string(p.typ))
	b = appendStr(b, p.origin)
	b = append(b, bits(p.open, p.text, p.signature != "", p.id != "", p.group != ""))
	if r := p.reasoning; r != nil {
		b = append(b, 1, bits(r.Text != "" || p.rtext, r.Encrypted != "", r.Summary))
	} else {
		b = append(b, 0)
	}
	if c := p.cache; c != nil {
		b = appendStr(append(b, 1), c.TTL)
	} else {
		b = append(b, 0)
	}
	if c := p.call; c != nil {
		args := len(c.Arguments) > 0
		b = append(b, 1, bits(c.ID != "", c.Freeform, c.Input != "", args, args && json.Valid(c.Arguments)))
		b = appendStr(b, c.Name)
	} else {
		b = append(b, 0)
	}
	b = binary.AppendUvarint(b, uint64(len(p.citations)))
	for _, c := range p.citations {
		b = appendStr(b, c.Type)
		b = append(b, bits(c.Raw != nil, c.Document != nil, c.FileID != "", c.URL != "", c.Title != "", c.CitedText != "", c.Start != nil, c.End != nil))
	}
	b = binary.AppendUvarint(b, uint64(len(p.extra)))
	if len(p.extra) > 0 {
		l.names = l.names[:0]
		for d := range p.extra {
			l.names = append(l.names, d)
		}
		slices.Sort(l.names)
		for _, d := range l.names {
			fs := p.extra[d]
			b = appendStr(b, d)
			b = binary.AppendUvarint(b, uint64(len(fs)))
			start := len(l.names)
			for k := range fs {
				l.names = append(l.names, k)
			}
			ks := l.names[start:]
			slices.Sort(ks)
			for _, k := range ks {
				b = appendStr(b, k)
				if isMarker(k) {
					b = appendStr(append(b, 1), string(fs[k]))
				} else {
					b = append(b, 0)
				}
			}
			l.names = l.names[:start]
		}
	}
	return b
}

// appendStr appends a string with its length before it.
func appendStr(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

// bits packs up to 8 flags into a byte, the first the lowest bit.
func bits(fs ...bool) byte {
	var x byte
	for i, f := range fs {
		if f {
			x |= 1 << i
		}
	}
	return x
}

// LossKey makes the key a codec gives ReportLost of its name and the values of the options its encoder
// reads to decide a loss, each length-prefixed: no two lists of values make one key.
func LossKey(values ...string) string {
	var b []byte
	b = binary.AppendUvarint(b, uint64(len(values)))
	for _, v := range values {
		b = appendStr(b, v)
	}
	return string(b)
}

// check is what encoding the parts so far as a whole response loses of them.
func (l *lossReporter) check() []Issue {
	l.resp = l.resp[:0]
	for _, sp := range l.parts {
		if sp.open {
			l.resp = append(l.resp, sp.part())
		} else {
			l.resp = append(l.resp, neutral.Part{Type: neutral.PartText}) // an index the stream skipped
		}
	}
	tmp := &Diagnosis{}
	o := l.opt
	o.Diag = tmp
	r := &neutral.Response{Parts: l.resp}
	_, _ = l.encode(r, o)
	for _, f := range l.more {
		f(r, o)
	}
	var found []Issue
	for _, is := range tmp.Issues {
		if strings.HasPrefix(is.Path, "parts[") { // the response's own fields are the end's to check
			is.Actions = nil
			found = append(found, is)
		}
	}
	return found
}

// whole reports what the whole response loses, and returns the losses not allowed.
func (l *lossReporter) whole(r *neutral.Response) []Issue {
	n := len(l.opt.Diag.Issues)
	_, _ = l.encode(r, l.opt)
	for _, f := range l.more {
		f(r, l.opt)
	}
	shapesMu.Lock()
	if _, ok := lossHints[string(l.key)]; ok || len(lossHints) < maxShapes {
		lossHints[string(l.key)] = len(l.opt.Diag.Issues)
	}
	shapesMu.Unlock()
	var refused []Issue
	for _, is := range l.opt.Diag.Issues[n:] {
		if !l.allowed(is.Code) {
			refused = append(refused, is)
		}
	}
	return refused
}

func (l *lossReporter) allowed(code string) bool {
	if l.opt.ListLoss {
		return true
	}
	_, ok := slices.BinarySearch(l.opt.AllowLoss, code)
	return ok
}

func (l *lossReporter) Close() error {
	if l.err != nil {
		return l.err
	}
	return l.enc.Close()
}

// walk finds the cache's node for the parts so far, part i having changed: the node of its prefix, then
// a child per part by its exact loss signature. nil: a part is not signed (cacheable), or the cache is
// full.
func (l *lossReporter) walk(i int) *sigNode {
	if l.path == nil {
		shapesMu.Lock()
		root := roots[string(l.key)]
		if root == nil && nodes < maxShapes {
			root = &sigNode{}
			roots[string(l.key)] = root
			nodes++
		}
		shapesMu.Unlock()
		if root == nil {
			return nil
		}
		l.path = append(l.pathBuf[:0], root)
	}
	if i+1 < len(l.path) {
		l.path = l.path[:i+1] // the nodes past part i stood for its former signature
	}
	for j := len(l.path) - 1; j < len(l.parts); j++ {
		p := l.parts[j]
		if !p.cacheable() {
			return nil
		}
		l.sig = l.sig[:0]
		if p.open {
			l.sig = l.lossSig(l.sig, p)
		}
		parent := l.path[j]
		shapesMu.RLock()
		n := parent.next[string(l.sig)]
		shapesMu.RUnlock()
		if n == nil {
			shapesMu.Lock()
			if n = parent.next[string(l.sig)]; n == nil {
				if nodes >= maxShapes {
					shapesMu.Unlock()
					return nil
				}
				if parent.next == nil {
					parent.next = map[string]*sigNode{}
				}
				n = &sigNode{}
				parent.next[string(l.sig)] = n
				nodes++
			}
			shapesMu.Unlock()
		}
		l.path = append(l.path, n)
	}
	return l.path[len(l.parts)]
}

// sigNode is a node of the cache of what the parts so far lose: a root per key, and a child per part by
// its exact loss signature, so a node stands for the parts of its path; found is what they lose, where
// done.
type sigNode struct {
	found []Issue
	done  bool
	next  map[string]*sigNode
}

// roots are the cache's nodes per key: at most maxShapes nodes, past which parts are checked each time.
var (
	shapesMu sync.RWMutex
	roots    = map[string]*sigNode{}
	nodes    int
	// lossHints are how many losses the last stream to a key reported, to size the next one's list
	lossHints = map[string]int{}
)

const maxShapes = 1 << 14

// isMarker reports whether an Extra field is a codec's private marker ("@...", "$..."), whose value steers
// how an encoder writes a part.
func isMarker(k string) bool { return k != "" && (k[0] == '@' || k[0] == '$') }
