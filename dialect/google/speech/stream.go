package speech

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/speechwire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- chunks

// audioPart is one inlineData part of a chunk: its media type and its data, as written (the JSON
// strings' content), and where the data is in the chunk.
type audioPart struct {
	mime, data []byte
	at         wire.Span
}

// chunk is what a scan of one GenerateContentResponse finds.
type chunk struct {
	failed  bool
	finish  bool
	blocked bool // the last promptFeedback names a blockReason
	modelAt wire.Span
	model   []byte
	usage   []byte // usageMetadata as written
	id      []byte // responseId as written
	reason  []byte // finishReason as written
	audio   []audioPart
}

// is reports whether a member name is name, in its lowerCamelCase or snake_case spelling.
func is(key []byte, camel, snake string) bool { return string(key) == camel || string(key) == snake }

// scanChunk reads a chunk into c (its audio slice reused), in one pass.
func scanChunk(d []byte, c *chunk) error {
	audio := c.audio[:0]
	*c = chunk{}
	var top, cands, cand, content, parts, part, media jsonscan.Cursor
	top.Reset(d, 0)
	for {
		key, at, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case is(key, "error", "error"):
			c.failed = !jsonscan.IsNull(d[at:top.Skip()]) // of one named twice the last

		case is(key, "modelVersion", "model_version"):
			end := top.Skip()
			c.modelAt, c.model = wire.StringSpan(d, at, end), nil // of one named twice the last
			if c.modelAt.End > 0 {
				c.model = d[at:end]
			}
		case is(key, "usageMetadata", "usage_metadata"):
			end := top.Skip()
			c.usage = d[at:end] // of one named twice the last, as a decoder reads it
			if jsonscan.IsNull(c.usage) {
				c.usage = nil
			}
		case is(key, "responseId", "response_id"):
			c.id = d[at:top.Skip()]
		case is(key, "promptFeedback", "prompt_feedback"):
			end := top.Skip()
			v, ok := jsonscan.Find(d[at:end], "blockReason")
			c.blocked = ok && !jsonscan.IsNull(v) // of a promptFeedback named twice, the last
		case is(key, "candidates", "candidates") && d[at] == '[':
			cands.Reset(d, at)
			for first := true; ; first = false {
				_, cs, ok := cands.Next()
				if !ok {
					break
				}
				if !first || d[cs] != '{' {
					cands.Skip()
					continue
				}
				cand.Reset(d, cs)
				for {
					k, vs, ok := cand.Next()
					if !ok {
						break
					}
					switch {
					case is(k, "finishReason", "finish_reason"):
						end := cand.Skip()
						c.finish, c.reason = false, nil // of a finishReason named twice, the last
						if !jsonscan.IsNull(d[vs:end]) {
							c.finish, c.reason = true, d[vs:end]
						}
					case is(k, "content", "content") && d[vs] == '{':
						content.Reset(d, vs)
						for {
							ck, ps, ok := content.Next()
							if !ok {
								break
							}
							if !is(ck, "parts", "parts") || d[ps] != '[' {
								content.Skip()
								continue
							}
							parts.Reset(d, ps)
							for {
								_, pp, ok := parts.Next()
								if !ok {
									break
								}
								if d[pp] != '{' {
									parts.Skip()
									continue
								}
								part.Reset(d, pp)
								for {
									pk, pv, ok := part.Next()
									if !ok {
										break
									}
									if !is(pk, "inlineData", "inline_data") || d[pv] != '{' {
										part.Skip()
										continue
									}
									var a audioPart
									media.Reset(d, pv)
									for {
										mk, mv, ok := media.Next()
										if !ok {
											break
										}
										end := media.Skip()
										sp := wire.StringSpan(d, mv, end)
										switch {
										case is(mk, "mimeType", "mime_type") && sp.End > 0:
											a.mime = d[sp.Start:sp.End]
										case is(mk, "data", "data") && sp.End > 0:
											a.data, a.at = d[sp.Start:sp.End], sp
										}
									}
									part.Past(media.End())
									if a.data != nil {
										audio = append(audio, a)
									}
								}
								parts.Past(part.End())
							}
							content.Past(parts.End())
						}
						cand.Past(content.End())
					default:
						cand.Skip()
					}
				}
				cands.Past(cand.End())
			}
			top.Past(cands.End())
		default:
			top.Skip()
		}
	}
	c.audio = audio
	for _, x := range [...]*jsonscan.Cursor{&top, &cands, &cand, &content, &parts, &part, &media} {
		if err := x.Err(); err != nil {
			return fmt.Errorf("%s: a chunk: %w", Name, err)
		}
	}
	c.finish = c.finish || c.blocked
	return nil
}

// decodeAudio appends the bytes a part's data (base64, as written in JSON) stands for to dst.
func decodeAudio(dst, data []byte) ([]byte, error) {
	if bytes.IndexByte(data, '\\') >= 0 {
		s, ok := jsonscan.String(append(append([]byte{'"'}, data...), '"'))
		if !ok {
			return dst, fmt.Errorf("%s: inlineData.data is not a JSON string", Name)
		}
		data = []byte(s)
	}
	out, err := base64.StdEncoding.AppendDecode(dst, data)
	if err != nil {
		return dst, fmt.Errorf("%s: inlineData.data: %w", Name, err)
	}
	return out, nil
}

// ---------------------------------------------------------------- decoding

// NewEventDecoder reads a stream in either framing (server-sent events or one JSON array, told by its
// first byte). ctx.Request, a *neutral.SpeechRequest, gives the asked format, which fills what the first
// chunk's media type leaves open; ctx.Model the catalog entries it is picked among.
func (codec) NewEventDecoder(r io.Reader, ctx wire.StreamContext) wire.EventDecoder[neutral.SpeechEvent] {
	return &decoder{f: gc.NewRawFrames(r, ctx.Buffers()), asked: askedFormat(ctx)}
}

type queued struct {
	e   neutral.SpeechEvent
	raw wire.RawEvent
}

type decoder struct {
	f        *gc.Frames
	asked    neutral.AudioFormat
	c        chunk
	q        []queued
	qi       int
	last     wire.RawEvent
	audio    []byte
	usage    []byte // the last usageMetadata, copied
	id       []byte
	reason   []byte
	model    string
	format   neutral.AudioFormat
	started  bool
	finished bool
	errored  bool
	err      error
}

func (d *decoder) emit(e neutral.SpeechEvent, raw wire.RawEvent) { d.q = append(d.q, queued{e, raw}) }

// Next returns the next event: start before any audio, an audio event per inlineData part, the end at
// the end of input after a chunk with a finishReason (or an error event, after which the stream ends).
func (d *decoder) Next() (neutral.SpeechEvent, error) {
	for d.qi >= len(d.q) {
		d.q, d.qi = d.q[:0], 0
		if err := d.step(); err != nil {
			return neutral.SpeechEvent{}, err
		}
	}
	x := d.q[d.qi]
	d.qi++
	d.last = x.raw
	return x.e, nil
}

func (d *decoder) Raw() wire.RawEvent { return d.last }

// step reads the next chunk (or the end of input) and queues the events it makes; an error is the one
// Next returns.
func (d *decoder) step() error {
	if d.err != nil {
		return d.err
	}
	if d.errored {
		d.err = io.EOF
		return d.err
	}
	ev, err := d.f.Next()
	switch {
	case err == io.EOF && d.finished:
		d.f.Close()
		d.end()
		d.err = io.EOF
		return nil
	case err == io.EOF:
		d.f.Close()
		d.err = wire.Truncated(Name, "a chunk with a finishReason")
		return d.err
	case err != nil:
		d.f.Close()
		d.err = err
		return err
	}
	raw := ev.Raw()
	if ev.Comment {
		d.emit(neutral.SpeechEvent{Type: neutral.SpeechHeartbeat}, raw)
		return nil
	}
	if err := d.chunk(ev.Data, raw); err != nil {
		if d.f.Partial() {
			err = wire.Truncated(Name, "a chunk with a finishReason")
		}
		d.f.Close()
		d.err = err
		return err
	}
	return nil
}

func (d *decoder) chunk(data []byte, raw wire.RawEvent) error {
	if isError(data) {
		d.errored = true
		d.emit(neutral.SpeechEvent{Type: neutral.SpeechError, Error: gc.DecodeError(Name, 0, data)}, raw)
		return nil
	}
	c := &d.c
	if err := scanChunk(data, c); err != nil {
		return err
	}
	if c.model != nil && d.model == "" {
		d.model, _ = jsonscan.String(c.model)
	}
	if !d.started {
		d.started = true
		f := d.asked
		if len(c.audio) > 0 {
			if g, ok := formatOfMediaType(string(c.audio[0].mime)); ok {
				f = g.Fill(d.asked)
			}
		}
		d.format = f
		ff := f
		d.emit(neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &ff, Model: d.model}, raw)
	}
	d.audio = d.audio[:0]
	for _, a := range c.audio {
		n := len(d.audio)
		var err error
		if d.audio, err = decodeAudio(d.audio, a.data); err != nil {
			return err
		}
		d.emit(neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: d.audio[n:len(d.audio):len(d.audio)]}, raw)
	}
	if c.usage != nil {
		d.usage = append(d.usage[:0], c.usage...)
	}
	if c.id != nil && d.id == nil {
		d.id = append([]byte(nil), c.id...)
	}
	if c.finish {
		d.finished = true
		if c.reason != nil {
			d.reason = append(d.reason[:0], c.reason...)
		}
	}
	return nil
}

// end queues the end event: the model, the format, the last usage reported, the response id and finish
// reason (kept in Extra).
func (d *decoder) end() {
	resp := &neutral.SpeechResponse{Model: d.model, Format: d.format, Origin: Name}
	if d.usage != nil {
		u, _, err := gc.ReadUsage(Name, d.usage)
		if err == nil {
			u.Raw = json.RawMessage(d.usage)
			resp.Usage = u
		}
	}
	if d.id != nil {
		resp.Extra.Set(Name, "responseId", d.id)
	}
	if d.reason != nil {
		resp.Extra.Set(Name, markCandidate, append(append([]byte(`{"finishReason":`), d.reason...), '}'))
	}
	d.emit(neutral.SpeechEvent{Type: neutral.SpeechEnd, Usage: resp.Usage, Response: resp}, wire.RawEvent{})
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *decoder) Buffered() int { return d.f.Buffered() + len(d.q) - d.qi }

// Ready reports whether Next returns without reading: an event is queued, or a complete chunk is buffered
// (decoded here, so that one yielding no event is not taken for one that does).
func (d *decoder) Ready() bool {
	for d.qi >= len(d.q) {
		if d.err != nil || d.errored {
			return true
		}
		if !d.f.Ready() {
			return false
		}
		d.q, d.qi = d.q[:0], 0
		if d.step() != nil {
			return true
		}
	}
	return true
}

// Close gives up the reader's buffer.
func (d *decoder) Close() { d.f.Close() }

// ---------------------------------------------------------------- encoding

// framings are the framings a stream is written in: server-sent events (alt=sse), or one JSON array of
// the chunks (streamGenerateContent without alt).
var framings = []neutral.StreamFraming{neutral.FramingEvents, neutral.FramingJSONArray}

func (codec) Framings() []neutral.StreamFraming { return framings }

// StreamContentType is that of server-sent events, or of JSON for a stream written as one JSON array.
func (codec) StreamContentType(d wire.StreamDescriptor) string {
	if d.Resolved == neutral.FramingJSONArray {
		return "application/json"
	}
	return wire.ContentTypeSSE
}

// NewEventEncoder writes a stream as chunks: one per audio event (its bytes as the candidate's inlineData,
// with the media type of the stream's format), a last one with the finish reason and usageMetadata at the
// end event, an error object at an error event. Timings are a loss (speech_timing), as is audio whose
// format no media type describes (audio_format: the chunks then name none).
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.SpeechEvent] {
	e := &encoder{w: gc.NewChunkWriter(w, d.Resolved == neutral.FramingJSONArray), opt: opt, d: d}
	if d.Format != nil {
		e.format = *d.Format
	}
	return e
}

type encoder struct {
	w      gc.ChunkWriter
	opt    wire.ResponseOptions
	d      wire.StreamDescriptor
	format neutral.AudioFormat
	model  string
	mime   string
	mimeOK bool
	usage  *neutral.Usage
	b      []byte
	ended  bool
}

func (e *encoder) Write(ev neutral.SpeechEvent) error {
	switch ev.Type {
	case neutral.SpeechStart:
		if err := speechwire.CheckStart(e.d, &ev); err != nil {
			return err
		}
		if ev.Format != nil {
			e.format = e.format.Fill(*ev.Format)
		}
		e.model = ev.Model
	case neutral.SpeechAudio:
		if !e.mimeOK {
			e.mime = mediaTypeFor(e.format)
			if e.mime == "" {
				if err := speechwire.Lose(e.opt, "audio_format", "format", "no inlineData media type describes the stream's audio format: the chunks name none"); err != nil {
					return err
				}
			}
			for _, p := range unstated(e.format, e.mime) {
				if err := speechwire.Lose(e.opt, "audio_format", "format."+p, "the media type %s states no %s", e.mime, p); err != nil {
					return err
				}
			}
			e.mimeOK = true
		}
		b := append(e.b[:0], `{"candidates":[{"content":{"parts":[{"inlineData":{`...)
		if e.mime != "" {
			b = append(b, `"mimeType":`...)
			b = wire.AppendJSONString(b, []byte(e.mime))
			b = append(b, ',')
		}
		b = append(b, `"data":"`...)
		b = base64.StdEncoding.AppendEncode(b, ev.Audio)
		b = append(b, `"}}],"role":"model"}}]`...)
		b = e.appendModel(b)
		e.b = append(b, '}')
		return e.w.Write("", e.b)
	case neutral.SpeechTiming:
		return speechwire.Lose(e.opt, "speech_timing", "words", "a generateContent stream carries no timings")
	case neutral.SpeechUsage:
		if ev.Usage != nil {
			e.usage = ev.Usage
		}
	case neutral.SpeechEnd:
		return e.end(ev)
	case neutral.SpeechHeartbeat:
		return e.w.Comment("")
	case neutral.SpeechError:
		if ev.Error == nil {
			return nil
		}
		_, b := gc.EncodeError(Name, ev.Error)
		return e.w.Write("", b)
	}
	return nil
}

func (e *encoder) appendModel(b []byte) []byte {
	if e.model == "" {
		return b
	}
	b = append(b, `,"modelVersion":`...)
	return wire.AppendJSONString(b, []byte(e.model))
}

// end writes the last chunk: the finish reason (the end's own, else STOP), usageMetadata, modelVersion and
// the response's kept members.
func (e *encoder) end(ev neutral.SpeechEvent) error {
	if e.ended {
		return nil
	}
	e.ended = true
	u := e.usage
	var ex map[string]json.RawMessage
	lost := neutral.SpeechResponse{}
	if r := ev.Response; r != nil {
		if r.Usage != nil {
			u = r.Usage
		}
		if r.Model != "" && e.model == "" {
			e.model = r.Model
		}
		lost = neutral.SpeechResponse{Seconds: r.Seconds, Words: r.Words, Sentences: r.Sentences, Subtitles: r.Subtitles,
			Job: r.Job, Extra: r.Extra}
		ex = r.Extra.Of(Name)
	}
	if ev.Usage != nil {
		u = ev.Usage
	}
	lost.Usage = u
	var d wire.Diagnosis
	o := e.opt
	o.Diag = &d
	lostFields(&lost, o)
	for _, is := range d.Issues {
		if err := speechwire.Lose(e.opt, is.Code, is.Path, "%s", is.Message); err != nil {
			return err
		}
	}
	cand := members(ex[markCandidate])
	b := append(e.b[:0], `{"candidates":[{`...)
	if _, ok := cand["finishReason"]; !ok {
		b = append(b, `"finishReason":"STOP"`...)
	}
	w := gc.WriterOn(b)
	w.Merge(cand, "content")
	b = append(w.Bytes(), "}]"...)
	if u != nil {
		b = append(b, `,"usageMetadata":`...)
		b = gc.AppendUsage(b, Name, u, "")
	}
	b = e.appendModel(b)
	w = gc.WriterOn(b)
	w.Merge(ex, "candidates", "usageMetadata", "modelVersion")
	e.b = append(w.Bytes(), '}')
	return e.w.Write("", e.b)
}

// Close closes the framing (a JSON array's bracket).
func (e *encoder) Close() error { return gc.CloseChunks(e.w) }
