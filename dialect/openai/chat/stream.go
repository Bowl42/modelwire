package chat

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/streamq"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- decode

// A stream is a series of chat.completion.chunk objects, each a data: event, ended by data: [DONE].
// Only the first choice (index 0) is read. Content, refusal, reasoning and each tool call (by its
// index) are parts of their own; all are closed when the finish_reason arrives. The usage chunk
// (include_usage) comes after it, so the end event is sent at [DONE]. Some compatible APIs end without
// [DONE]: input that ends after a finish_reason (or an error chunk) ends cleanly too, and anything
// else is a truncated stream.

type streamDecoder struct {
	r       *sse.Reader
	q       streamq.Queue
	started bool
	done    bool
	clean   bool // a finish_reason or an error chunk came: the input may end
	ended   bool
	err     error
	next    int
	text    int // part index of the content, -1 when none
	refusal int
	audio   int         // the audio part's index; -1 before one
	calls   map[int]int // tool call index -> part index
	open    map[int]bool
	// reasoning: the parts of reasoning_content and reasoning, and of reasoning_details by key
	rc, rs     int
	details    map[string]int
	lastDetail string // key of the last detail, and its type, for details with neither index nor id
	lastType   string
	ndetails   int
	stop       *neutral.Response
	usage      *neutral.Usage
	mode       string
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *streamDecoder) Close() { d.r.Close() }

func newStreamDecoder(r io.Reader, b wire.Buffers) *streamDecoder {
	return &streamDecoder{r: sse.NewReader(r, b), text: -1, refusal: -1, audio: -1, rc: -1, rs: -1, calls: map[int]int{},
		open: map[int]bool{}, details: map[string]int{}}
}

func (d *streamDecoder) Next() (neutral.Event, error) {
	for d.q.Len() == 0 {
		if err := d.step(); err != nil {
			return neutral.Event{}, err
		}
	}
	return d.q.Pop(), nil
}

// step reads the next wire event (or the end of input) and queues the events it decodes; an error is the
// one Next returns.
func (d *streamDecoder) step() error {
	if d.err != nil {
		return d.err
	}
	if d.done {
		return io.EOF
	}
	ev, err := d.r.Next()
	if err == io.EOF {
		if !d.clean {
			d.err = wire.Truncated(Name, "[DONE] or a finish_reason")
			return nil
		}
		d.done = true
		d.q.Cur = wire.RawEvent{}
		if d.started && !d.ended {
			d.finish()
		}
		return nil
	}
	if err != nil {
		return err
	}
	d.q.Cur = ev.Raw()
	if err := d.handle(ev); err != nil {
		if d.r.Partial() {
			err = wire.Truncated(Name, "[DONE] or a finish_reason")
		}
		d.err = err
	}
	return nil
}

// Ready reports whether Next returns without reading: an event is queued, or the reader has a complete
// wire event buffered (decoded here, so that one yielding no event is not mistaken for one that does).
func (d *streamDecoder) Ready() bool {
	for d.q.Len() == 0 {
		if !d.r.Ready() {
			return false
		}
		if d.step() != nil {
			return true
		}
	}
	return true
}

// Raw is the server-sent event that produced the event Next returned last.
func (d *streamDecoder) Raw() wire.RawEvent { return d.q.Raw() }

func (d *streamDecoder) emit(e neutral.Event) { d.q.Emit(e) }

type chunk struct {
	ID                string          `json:"id"`
	Model             string          `json:"model"`
	Created           json.RawMessage `json:"created"`
	SystemFingerprint json.RawMessage `json:"system_fingerprint"`
	ServiceTier       string          `json:"service_tier"`
	Choices           []struct {
		Index int `json:"index"`
		Delta struct {
			Content *string `json:"content"`
			Refusal *string `json:"refusal"`
			Audio   *struct {
				ID         string `json:"id"`
				Data       string `json:"data"`
				Transcript string `json:"transcript"`
				ExpiresAt  int64  `json:"expires_at"`
			} `json:"audio"`
			ReasoningContent *string           `json:"reasoning_content"`
			Reasoning        *string           `json:"reasoning"`
			ReasoningDetails []json.RawMessage `json:"reasoning_details"`
			ToolCalls        []struct {
				Index  int    `json:"index"`
				ID     string `json:"id"`
				Type   string `json:"type"`
				Custom *struct {
					Name  string `json:"name"`
					Input string `json:"input"`
				} `json:"custom"`
				Function *struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	Error json.RawMessage `json:"error"`
}

func (d *streamDecoder) handle(ev sse.Event) error {
	if ev.Comment {
		d.emit(neutral.Event{Type: neutral.EventHeartbeat})
		return nil
	}
	data := bytes.TrimSpace(ev.Data)
	if string(data) == "[DONE]" {
		if !d.ended {
			d.finish()
		}
		d.done, d.clean = true, true
		return nil
	}
	var c chunk
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("chunk: %w", err)
	}
	if len(c.Error) > 0 && string(c.Error) != "null" {
		// an error chunk (OpenRouter's mid-stream error carries the HTTP status as the code)
		e := apierror.Object(Name, 0, c.Error)
		if n, err := strconv.Atoi(e.Code); err == nil && n >= 400 {
			e.Status = n
			apierror.Classify(e)
		}
		d.emit(neutral.Event{Type: neutral.EventError, Error: e})
		d.clean = true
		return nil
	}
	if m := modeOfTier(c.ServiceTier); m != "" {
		d.mode = m
	}
	if !d.started {
		d.started = true
		r := &neutral.Response{ID: c.ID, Model: c.Model, Origin: Name, ServiceMode: d.mode}
		// what an encoder needs to write chunks like these again
		if c.Created != nil {
			r.Extra.Set(Name, "created", c.Created)
		}
		if c.SystemFingerprint != nil && string(c.SystemFingerprint) != "null" {
			r.Extra.Set(Name, "system_fingerprint", c.SystemFingerprint)
		}
		if c.ServiceTier != "" {
			r.Extra.Set(Name, "service_tier", mustJSON(c.ServiceTier))
		}
		d.emit(neutral.Event{Type: neutral.EventStart, Response: r})
	}
	for _, ch := range c.Choices {
		if ch.Index != 0 {
			continue
		}
		dl := ch.Delta
		switch {
		case len(dl.ReasoningDetails) > 0:
			// reasoning repeats the details' text
			for _, raw := range dl.ReasoningDetails {
				d.detail(raw)
			}
		case dl.ReasoningContent != nil && *dl.ReasoningContent != "":
			d.rc = d.reasoning(d.rc, fieldReasoningContent, *dl.ReasoningContent)
		case dl.Reasoning != nil && *dl.Reasoning != "":
			d.rs = d.reasoning(d.rs, fieldReasoning, *dl.Reasoning)
		}
		if dl.Content != nil && *dl.Content != "" {
			d.text = d.part(d.text, neutral.Part{Type: neutral.PartText})
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: d.text, Delta: &neutral.Delta{Text: *dl.Content}})
		}
		if dl.Refusal != nil && *dl.Refusal != "" {
			d.refusal = d.part(d.refusal, neutral.Part{Type: neutral.PartRefusal})
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: d.refusal, Delta: &neutral.Delta{Text: *dl.Refusal}})
		}
		if a := dl.Audio; a != nil {
			if d.audio < 0 {
				start := neutral.Part{Type: neutral.PartAudio, ID: a.ID, Origin: Name}
				if a.ExpiresAt != 0 {
					start.Audio = &neutral.SpokenAudio{ExpiresAt: a.ExpiresAt}
				}
				d.audio = d.part(-1, start)
			}
			if a.Data != "" {
				b, err := base64.StdEncoding.DecodeString(a.Data)
				if err != nil {
					return fmt.Errorf("delta.audio.data: %w", err)
				}
				d.emit(neutral.Event{Type: neutral.EventDelta, Index: d.audio, Delta: &neutral.Delta{Media: &neutral.Media{Data: b}}})
			}
			if a.Transcript != "" {
				d.emit(neutral.Event{Type: neutral.EventDelta, Index: d.audio, Delta: &neutral.Delta{Text: a.Transcript}})
			}
		}
		for _, tc := range dl.ToolCalls {
			i, ok := d.calls[tc.Index]
			if !ok {
				call := &neutral.ToolCall{ID: tc.ID, Freeform: tc.Type == "custom" || tc.Custom != nil}
				if tc.Function != nil {
					call.Name = tc.Function.Name
				}
				if tc.Custom != nil {
					call.Name = tc.Custom.Name
				}
				i = d.part(-1, neutral.Part{Type: neutral.PartToolCall, ToolCall: call})
				d.calls[tc.Index] = i
			}
			if tc.Function != nil && tc.Function.Arguments != "" {
				d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Text: tc.Function.Arguments}})
			}
			if tc.Custom != nil && tc.Custom.Input != "" {
				d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Text: tc.Custom.Input}})
			}
		}
		if ch.FinishReason != nil {
			d.stop = &neutral.Response{StopReason: stopReason(*ch.FinishReason), StopDetail: *ch.FinishReason}
			d.closeAll()
			d.clean = true
		}
	}
	if c.Usage != nil && string(c.Usage) != "null" {
		u, err := decodeUsage(c.Usage)
		if err != nil {
			return err
		}
		u.Raw = c.Usage
		d.usage = u
		d.emit(neutral.Event{Type: neutral.EventUsage, Usage: u})
	}
	return nil
}

// reasoning adds text to the reasoning part of a string field, opening it unless index names it.
func (d *streamDecoder) reasoning(index int, field, text string) int {
	i := d.part(index, reasoningPart(field))
	d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Text: text}})
	return i
}

// detail reads one reasoning_details block of a delta. Blocks with the same index (else the same id)
// continue one part; a block with neither continues the last one of its type.
func (d *streamDecoder) detail(raw json.RawMessage) {
	p := decodeDetail(raw)
	var h struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Index json.RawMessage `json:"index"`
	}
	_ = json.Unmarshal(raw, &h)
	if mark(p.Extra, "@raw") != nil {
		d.closePart(d.part(-1, p)) // a block this package does not know: one part, whole
		d.lastDetail = ""
		return
	}
	var key string
	switch {
	case h.Index != nil && string(h.Index) != "null":
		key = "index:" + string(h.Index)
	case h.ID != "":
		key = "id:" + h.ID
	case d.lastDetail != "" && d.lastType == h.Type:
		key = d.lastDetail
	default:
		d.ndetails++
		key = fmt.Sprintf("#%d", d.ndetails)
	}
	d.lastDetail, d.lastType = key, h.Type
	i, ok := d.details[key]
	if !ok || !d.open[i] {
		start := p
		start.Reasoning = &neutral.Reasoning{Summary: p.Reasoning.Summary}
		start.Signature = ""
		i = d.part(-1, start)
		d.details[key] = i
	}
	dl := &neutral.Delta{Text: p.Reasoning.Text, Signature: p.Signature, Encrypted: p.Reasoning.Encrypted}
	if dl.Text != "" || dl.Signature != "" || dl.Encrypted != "" {
		d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: dl})
	}
}

func (d *streamDecoder) closePart(i int) {
	d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: i})
	delete(d.open, i)
}

// part opens a part unless index already names one, and returns its index.
func (d *streamDecoder) part(index int, p neutral.Part) int {
	if index >= 0 {
		return index
	}
	i := d.next
	d.next++
	d.open[i] = true
	d.emit(neutral.Event{Type: neutral.EventPartStart, Index: i, Part: &p})
	return i
}

func (d *streamDecoder) closeAll() {
	var idx []int
	for i := range d.open {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		d.closePart(i)
	}
}

func (d *streamDecoder) finish() {
	d.closeAll()
	r := d.stop
	if r == nil {
		r = &neutral.Response{}
	}
	r.Usage, r.ServiceMode = d.usage, d.mode
	d.emit(neutral.Event{Type: neutral.EventEnd, Response: r})
	d.ended = true
}

// ---------------------------------------------------------------- encode

type streamEncoder struct {
	w        *sse.Writer
	id       string
	model    string
	created  json.RawMessage
	clock    int64 // ResponseOptions.Created
	fp       json.RawMessage
	tier     string
	started  bool
	parts    map[int]*openPart
	calls    int
	usage    *neutral.Usage
	finished bool
	closed   bool
	field    string // the field another API's reasoning goes in; empty: it is not sent
	force    string // the field every reasoning part goes in (ResponseOptions.ReasoningField); empty: none
	err      error  // the options' error, returned by every Write
}

type openPart struct {
	typ      neutral.PartType
	freeform bool
	bytes    int // an audio part's bytes already sent
	call     int // the tool call's index among the calls
	written  int // bytes of text or arguments already sent
	skip     bool
	// a reasoning part: the field it goes in, and for a detail its type and kept fields
	field string
	dtype string
	meta  map[string]json.RawMessage
	sig   string
	enc   string
	// foreign: reasoning of another API, sent as text only
	foreign bool
}

func newStreamEncoder(w io.Writer, field, force string) *streamEncoder {
	return &streamEncoder{w: sse.NewWriter(w), parts: map[int]*openPart{}, field: field, force: force}
}

// send writes one chunk with the given choices (nil: none) and usage (nil: left out).
func (s *streamEncoder) send(choices []any, usage json.RawMessage) error {
	m := map[string]any{"id": s.id, "object": "chat.completion.chunk", "model": s.model}
	if s.created != nil {
		m["created"] = s.created
	}
	if s.fp != nil {
		m["system_fingerprint"] = s.fp
	}
	if s.tier != "" {
		m["service_tier"] = s.tier
	}
	if choices == nil {
		choices = []any{}
	}
	m["choices"] = choices
	if usage != nil {
		m["usage"] = usage
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.w.Write("", b)
}

func (s *streamEncoder) delta(delta map[string]any, finish any) error {
	return s.send([]any{map[string]any{"index": 0, "delta": delta, "logprobs": nil, "finish_reason": finish}}, nil)
}

func (s *streamEncoder) start(r *neutral.Response) error {
	if s.started {
		return nil
	}
	s.started = true
	if r != nil {
		s.id, s.model = r.ID, r.Model
		x := r.Extra.Of(Name)
		s.created, s.fp = x["created"], x["system_fingerprint"]
		var kept string
		_ = json.Unmarshal(x["service_tier"], &kept)
		if kept != "" && modeOfTier(kept) == r.ServiceMode {
			s.tier = kept
		} else {
			s.tier = tierOfMode(r.ServiceMode, true)
		}
	}
	if s.created == nil && s.clock != 0 {
		s.created = mustJSON(s.clock) // the caller's clock (WithCreated); the encoder reads none
	}
	return s.delta(map[string]any{"role": "assistant", "content": ""}, nil)
}

func (s *streamEncoder) Write(e neutral.Event) error {
	if s.err != nil {
		return s.err
	}
	switch e.Type {
	case neutral.EventHeartbeat:
		return s.w.Comment("") // the API documents no heartbeat; a comment line is the format's own
	case neutral.EventStart:
		return s.start(e.Response)
	case neutral.EventPartStart:
		if err := s.start(nil); err != nil {
			return err
		}
		p := *e.Part
		op := &openPart{typ: p.Type}
		s.parts[e.Index] = op
		switch p.Type {
		case neutral.PartText, neutral.PartRefusal:
		case neutral.PartAudio:
			head := map[string]any{}
			if p.ID != "" && p.Origin == Name {
				head["id"] = p.ID
			}
			if p.Audio != nil && p.Audio.ExpiresAt != 0 {
				head["expires_at"] = p.Audio.ExpiresAt
			}
			if len(head) > 0 {
				if err := s.delta(map[string]any{"audio": head}, nil); err != nil {
					return err
				}
			}
		case neutral.PartToolCall:
			op.call = s.calls
			s.calls++
			call := map[string]any{"index": op.call, "id": p.ToolCall.ID,
				"type": "function", "function": map[string]any{"name": p.ToolCall.Name, "arguments": ""}}
			if p.ToolCall.Freeform {
				// the streaming reference shows function calls only; a custom call takes its message shape
				op.freeform = true
				call = map[string]any{"index": op.call, "id": p.ToolCall.ID,
					"type": "custom", "custom": map[string]any{"name": p.ToolCall.Name, "input": ""}}
			}
			if err := s.delta(map[string]any{"tool_calls": []any{call}}, nil); err != nil {
				return err
			}
		case neutral.PartReasoning:
			// reasoning that came in a compatible API's field goes back in that field; another API's, as
			// text, in the field the model carries reasoning in
			switch {
			case s.force != "":
				op.field, op.foreign = s.force, p.Origin != Name
			case p.Origin == Name:
				_ = json.Unmarshal(mark(p.Extra, "@field"), &op.field)
			default:
				op.field, op.foreign = s.field, true
			}
			if op.field == "" || op.foreign && p.Reasoning != nil && p.Reasoning.Encrypted != "" {
				op.skip = true
				return nil
			}
			if raw := mark(p.Extra, "@raw"); raw != nil && !op.foreign {
				op.skip = true
				if op.field != fieldDetails {
					return nil // a block of a type this package does not know has no text for a string field
				}
				return s.delta(map[string]any{fieldDetails: []json.RawMessage{raw}}, nil)
			}
			op.meta = detailMeta(p)
			op.dtype = detailType(p, op.meta)
		default:
			op.skip = true // other APIs' parts have no place in this stream
			return nil
		}
		return s.flushComplete(op, p)
	case neutral.EventDelta:
		op, ok := s.parts[e.Index]
		if !ok {
			return fmt.Errorf("delta for part %d before its start", e.Index)
		}
		if op.skip || e.Delta == nil {
			return nil
		}
		if op.field != "" {
			return s.reasoning(op, e.Delta.Text, e.Delta.Signature, e.Delta.Encrypted)
		}
		if op.typ == neutral.PartAudio {
			var data []byte
			if e.Delta.Media != nil {
				data = e.Delta.Media.Data
			}
			return s.audio(op, data, e.Delta.Text)
		}
		if e.Delta.Text == "" {
			return nil
		}
		return s.text(op, e.Delta.Text)
	case neutral.EventPartEnd:
		op, ok := s.parts[e.Index]
		if !ok {
			return fmt.Errorf("end of part %d before its start", e.Index)
		}
		if op.skip || e.Part == nil {
			return nil
		}
		return s.flushComplete(op, *e.Part)
	case neutral.EventUsage:
		s.usage = e.Usage
	case neutral.EventEnd:
		if err := s.start(nil); err != nil {
			return err
		}
		r := e.Response
		if r == nil {
			r = &neutral.Response{}
		}
		if r.Usage != nil {
			s.usage = r.Usage
		}
		var finish any
		if r.StopReason != "" {
			finish = wireStop(r.StopReason, r.StopDetail)
		} else {
			finish = "stop"
		}
		if err := s.delta(map[string]any{}, finish); err != nil {
			return err
		}
		s.finished = true
		if s.usage != nil {
			// a required member the usage does not state: the end's check (wire.ReportLost, the whole
			// response encoded) reports it, and refuses the event where the caller does not allow it
			u, _ := encodeUsage(s.usage, wire.ResponseOptions{})
			return s.send([]any{}, u)
		}
	case neutral.EventError:
		return s.w.Write("", errorBody(e.Error))
	}
	return nil
}

// reasoning sends reasoning text, a signature or encrypted reasoning, in the part's field.
func (s *streamEncoder) reasoning(op *openPart, text, sig, enc string) error {
	op.written += len(text)
	if op.foreign {
		sig, enc = "", "" // valid only for the API that made them
	}
	if op.field != fieldDetails {
		if text == "" {
			return nil
		}
		return s.delta(map[string]any{op.field: text}, nil)
	}
	send := func(k, v string) error {
		var b wirejson.Builder
		b.Set("type", op.dtype)
		b.Set(k, v)
		b.Merge(op.meta)
		return s.delta(map[string]any{fieldDetails: []json.RawMessage{b.Bytes()}}, nil)
	}
	if text != "" {
		k := "text"
		if op.dtype == detailSummary {
			k = "summary"
		}
		if err := send(k, text); err != nil {
			return err
		}
	}
	if sig != "" && sig != op.sig {
		op.sig = sig
		if err := send("signature", sig); err != nil {
			return err
		}
	}
	if enc != "" && enc != op.enc {
		op.enc = enc
		return send("data", enc)
	}
	return nil
}

// flushComplete sends content a part carries whole beyond what deltas already sent.
func (s *streamEncoder) flushComplete(op *openPart, p neutral.Part) error {
	if op.field != "" {
		r := p.Reasoning
		if r == nil {
			r = &neutral.Reasoning{}
		}
		text := ""
		if len(r.Text) > op.written {
			text = r.Text[op.written:]
		}
		return s.reasoning(op, text, p.Signature, r.Encrypted)
	}
	if p.Type == neutral.PartAudio {
		var data []byte
		if p.Media != nil && len(p.Media.Data) > op.bytes {
			data = p.Media.Data[op.bytes:]
		}
		transcript := ""
		if p.Audio != nil && len(p.Audio.Transcript) > op.written {
			transcript = p.Audio.Transcript[op.written:]
		}
		return s.audio(op, data, transcript)
	}
	var text string
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal:
		text = p.Text
	case neutral.PartToolCall:
		if p.ToolCall != nil && p.ToolCall.Freeform && p.ToolCall.Input != "" {
			text = p.ToolCall.Input
		} else if p.ToolCall != nil && string(p.ToolCall.Arguments) != "null" {
			text = string(p.ToolCall.Arguments)
		}
	}
	if len(text) > op.written {
		return s.text(op, text[op.written:])
	}
	return nil
}

// audio sends a piece of an audio part: its bytes, base64, and its transcript.
func (s *streamEncoder) audio(op *openPart, data []byte, transcript string) error {
	if len(data) == 0 && transcript == "" {
		return nil
	}
	a := map[string]any{}
	if len(data) > 0 {
		a["data"] = base64.StdEncoding.EncodeToString(data)
		op.bytes += len(data)
	}
	if transcript != "" {
		a["transcript"] = transcript
		op.written += len(transcript)
	}
	return s.delta(map[string]any{"audio": a}, nil)
}

func (s *streamEncoder) text(op *openPart, t string) error {
	op.written += len(t)
	switch op.typ {
	case neutral.PartToolCall:
		if op.freeform {
			return s.delta(map[string]any{"tool_calls": []any{map[string]any{"index": op.call,
				"custom": map[string]any{"input": t}}}}, nil)
		}
		return s.delta(map[string]any{"tool_calls": []any{map[string]any{"index": op.call,
			"function": map[string]any{"arguments": t}}}}, nil)
	case neutral.PartRefusal:
		return s.delta(map[string]any{"refusal": t}, nil)
	}
	return s.delta(map[string]any{"content": t}, nil)
}

// Close ends the stream with data: [DONE].
func (s *streamEncoder) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.w.Write("", []byte("[DONE]"))
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *streamDecoder) Buffered() int { return d.r.Buffered() + d.q.Len() }
