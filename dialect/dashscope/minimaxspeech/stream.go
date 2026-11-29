package minimaxspeech

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/speechwire"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

// ---------------------------------------------------------------- events

// chunk is what one scan of an event's data tells.
type chunk struct {
	audio   []byte    // the hex text of output.data.audio; nil where absent or empty
	audioAt wire.Span // its span in the data
	status  int
	info    []byte // output.extra_info; nil where absent or null
	usage   []byte // usage; nil where absent or null
	errCode int    // output.base_resp.status_code
	errMsg  string
	code    string // a DashScope error body's code (no output)
	output  bool
}

// parseChunk reads an event's members in one pass: the audio's hex is skipped over, never decoded here.
func parseChunk(d []byte) (chunk, error) {
	var c chunk
	var inner error
	value := func(start, end int) []byte {
		if v := d[start:end]; !jsonscan.IsNull(v) {
			return v
		}
		return nil
	}
	_, err := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		switch {
		case m.Is("output"):
			// of an output named twice the last holds, as a decoder reads it
			c.status, c.info, c.errCode, c.errMsg = 0, nil, 0, ""
			c.output = value(m.Start, m.End) != nil
			if !c.output {
				return true
			}
			_, inner = jsonscan.Each(d, m.Start, func(n jsonscan.Member) bool {
				switch {
				case n.Is("data"):
					c.status = 0 // of a data named twice, the last
					if value(n.Start, n.End) == nil {
						return true
					}
					_, err := jsonscan.Each(d, n.Start, func(k jsonscan.Member) bool {
						switch {
						case k.Is("audio"):
							if k.End-k.Start > 2 && d[k.Start] == '"' {
								c.audioAt = wire.Span{Start: k.Start + 1, End: k.End - 1}
								c.audio = d[k.Start+1 : k.End-1]
							}
						case k.Is("status"):
							c.status, _ = jsonscan.Int(d[k.Start:k.End])
						}
						return true
					})
					if err != nil {
						inner = err
						return false
					}
				case n.Is("extra_info"):
					c.info = value(n.Start, n.End)
				case n.Is("base_resp"):
					b := d[n.Start:n.End]
					c.errCode, c.errMsg = 0, "" // of a base_resp named twice, the last
					if v, ok := jsonscan.Find(b, "status_code"); ok {
						c.errCode, _ = jsonscan.Int(v)
					}
					if c.errCode != 0 {
						if v, ok := jsonscan.Find(b, "status_msg"); ok {
							c.errMsg, _ = jsonscan.String(v)
						}
					}
				}
				return true
			})
		case m.Is("usage"):
			c.usage = value(m.Start, m.End)
		case m.Is("code"):
			c.code, _ = jsonscan.String(d[m.Start:m.End])
		}
		return true
	})
	if err == nil {
		err = inner
	}
	if err != nil {
		return chunk{}, fmt.Errorf("%s: an event that is not a JSON object: %w", Name, err)
	}
	return c, nil
}

// failed is the error an event reports (an error event, a DashScope error body, a base_resp with a code);
// nil for none.
func failed(ev sse.Event, c *chunk) *neutral.Error {
	switch {
	case ev.Name == dsapi.ErrorEvent:
		return dsaudio.StreamError(Name, ev.Data)
	case c.code != "" && !c.output:
		return dsapi.StreamError(Name, ev.Data)
	case c.errCode != 0:
		return fromCode(0, c.errCode, c.errMsg)
	}
	return nil
}

// ---------------------------------------------------------------- decode

func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

// NewEventDecoder reads the stream. The first event gives the start event (its extra_info's format, else
// the asked audio_setting through the table with the documented defaults) and the events of its own
// content, kept for the next Next: Start reads no more than that one event.
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.SpeechEvent] {
	d := &decoder{r: sse.NewFrameReader(r, sc.Buffers())}
	d.asked = wire.AudioFormatOf(sc.Header)
	if req, ok := sc.Request.(*neutral.SpeechRequest); ok && req != nil {
		d.asked = d.asked.Fill(asked(req, sc.Model))
	}
	return d
}

type decoder struct {
	r       *sse.Reader
	asked   neutral.AudioFormat
	started bool
	ended   bool
	sent    bool // audio was sent
	audio   []byte
	q       [5]neutral.SpeechEvent
	qraw    [5]wire.RawEvent
	head, n int
	raw     wire.RawEvent
	cur     wire.RawEvent // the event being read, given to the first event it produces
}

func (d *decoder) push(e neutral.SpeechEvent) {
	d.q[d.n], d.qraw[d.n] = e, d.cur
	d.cur = wire.RawEvent{}
	d.n++
}

func (d *decoder) Next() (neutral.SpeechEvent, error) {
	for d.head == d.n {
		d.head, d.n = 0, 0
		if d.ended {
			d.raw = wire.RawEvent{}
			return neutral.SpeechEvent{}, io.EOF
		}
		if err := d.step(); err != nil {
			return neutral.SpeechEvent{}, err
		}
	}
	e := d.q[d.head]
	d.raw = d.qraw[d.head]
	d.q[d.head], d.qraw[d.head] = neutral.SpeechEvent{}, wire.RawEvent{}
	d.head++
	return e, nil
}

func (d *decoder) step() error {
	ev, err := d.r.Next()
	if err == io.EOF {
		d.r.Close()
		return wire.Truncated(Name, "the event of status 2")
	}
	if err != nil {
		return err
	}
	d.cur = ev.Raw()
	if ev.Comment {
		d.push(neutral.SpeechEvent{Type: neutral.SpeechHeartbeat})
		return nil
	}
	var c chunk
	if ev.Name != dsapi.ErrorEvent {
		if c, err = parseChunk(ev.Data); err != nil {
			return err
		}
	}
	if e := failed(ev, &c); e != nil {
		d.ended = true
		d.push(neutral.SpeechEvent{Type: neutral.SpeechError, Error: e})
		d.r.Close()
		return nil
	}
	if !d.started {
		d.started = true
		f := d.asked
		if c.info != nil {
			f = infoFormat(c.info).Fill(d.asked)
		}
		raw := d.cur
		d.cur = wire.RawEvent{}
		d.push(neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &f})
		d.cur = raw
	}
	final := c.status == 2
	if len(c.audio) > 0 && (!final || !d.sent) {
		if d.audio, err = hex.AppendDecode(d.audio[:0], c.audio); err != nil {
			return fmt.Errorf("%s: data.audio: %w", Name, err)
		}
		d.sent = true
		d.push(neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: d.audio})
	}
	if !final {
		if d.cur.Frame != nil || d.cur.Data != nil {
			d.push(neutral.SpeechEvent{Type: neutral.SpeechHeartbeat}) // an event of nothing the stream carries
		}
		return nil
	}
	end := neutral.SpeechEvent{Type: neutral.SpeechEnd, Response: &neutral.SpeechResponse{Origin: Name}}
	var badLength json.RawMessage
	if c.info != nil {
		f, secs, bad, rest, err := readInfo(c.info)
		if err != nil {
			return fmt.Errorf("%s: extra_info: %w", Name, err)
		}
		end.Response.Format, end.Response.Seconds, badLength = f, secs, bad
		if rest != nil {
			b, _ := json.Marshal(rest)
			end.Response.Extra.Set(Name, keyInfo, b)
		}
	}
	if c.usage != nil {
		o, err := wirejson.Parse(c.usage)
		if err != nil {
			return fmt.Errorf("%s: usage: %w", Name, err)
		}
		end.Usage = readUsage(o, append([]byte(nil), c.usage...))
	}
	end.Usage = unreadLength(end.Usage, badLength)
	end.Response.Usage = end.Usage
	d.ended = true
	d.push(end)
	d.r.Close()
	return nil
}

func (d *decoder) Raw() wire.RawEvent { return d.raw }

// Close gives up the decoder's buffers.
func (d *decoder) Close() {
	d.r.Close()
	d.audio = nil
}

// ---------------------------------------------------------------- encode

// NewEventEncoder writes the stream as DashScope's server-sent events of the dialect's objects.
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.SpeechEvent] {
	return &encoder{w: dsaudio.NewWriter(w), opt: opt, d: d}
}

type encoder struct {
	w      *dsaudio.Writer
	opt    wire.ResponseOptions
	d      wire.StreamDescriptor
	buf    []byte
	format neutral.AudioFormat
	usage  *neutral.Usage
	audio  bool // audio was written
	done   bool
	err    error
}

const okBase = `"base_resp":{"status_code":0,"status_msg":"success"}`

func (e *encoder) Write(ev neutral.SpeechEvent) error {
	if e.err != nil {
		return e.err
	}
	if e.done {
		if ev.Type == neutral.SpeechHeartbeat {
			return nil
		}
		return fmt.Errorf("%s: a %s event after the end of the stream", Name, ev.Type)
	}
	if err := e.write(&ev); err != nil {
		e.err = err
		return err
	}
	return nil
}

func (e *encoder) write(ev *neutral.SpeechEvent) error {
	switch ev.Type {
	case neutral.SpeechStart:
		if err := speechwire.CheckStart(e.d, ev); err != nil {
			return err
		}
		if ev.Format != nil {
			e.format = *ev.Format
		}
	case neutral.SpeechAudio:
		b := append(e.buf[:0], `{"output":{`+okBase+`,"data":{"audio":"`...)
		b = hex.AppendEncode(b, ev.Audio)
		e.buf = append(b, `","status":1}}}`...)
		e.audio = true
		return e.w.Result(e.buf)
	case neutral.SpeechTiming:
		return speechwire.Lose(e.opt, "speech_timing", "timing", "the dialect's stream carries no timings")
	case neutral.SpeechUsage:
		if ev.Usage != nil {
			if err := usageLoss(e.opt, ev.Usage); err != nil {
				return err
			}
			e.usage = ev.Usage
		}
	case neutral.SpeechEnd:
		return e.end(ev)
	case neutral.SpeechHeartbeat:
		return e.w.Comment()
	case neutral.SpeechError:
		x := ev.Error
		if x == nil {
			x = &neutral.Error{Kind: neutral.ErrOther}
		}
		e.done = true
		return e.w.Error(Name, x)
	default:
		return fmt.Errorf("%s: unknown speech event %q", Name, ev.Type)
	}
	return nil
}

// end writes the event of status 2: data.audio "" (the aggregate is not repeated), extra_info from the
// end's response and the format, usage; what the dialect has no place for is checked first.
func (e *encoder) end(ev *neutral.SpeechEvent) error {
	u := e.usage
	r := ev.Response
	if r != nil && r.Usage != nil {
		u = r.Usage
	}
	if ev.Usage != nil {
		u = ev.Usage
	}
	if err := usageLoss(e.opt, u); err != nil {
		return err
	}
	if r != nil && (r.Subtitles != nil || len(r.Words) > 0 || len(r.Sentences) > 0 || r.Job != nil || r.Audio.URL != "") {
		if err := speechwire.Lose(e.opt, "response_field", "response", "the dialect's last event carries no link, timings or job"); err != nil {
			return err
		}
	}
	if e.audio {
		if err := speechwire.Lose(e.opt, "aggregated_audio", "audio",
			"the last event does not repeat the whole audio (the encoder keeps no copy of it): a client reading it from there gets none"); err != nil {
			return err
		}
	}
	f := e.format
	var secs *neutral.Decimal
	var rest map[string]json.RawMessage
	if r != nil {
		f = r.Format.Fill(f)
		secs = r.Seconds
		rest = object(r.Extra.Of(Name)[keyInfo])
	}
	b := append(e.buf[:0], `{"output":{`+okBase+`,"data":{"audio":"","status":2}`...)
	if rest != nil || !f.IsZero() || secs != nil {
		b = append(append(b, `,"extra_info":`...), infoObject(f, secs, rest)...)
	}
	b = append(b, '}')
	if u != nil {
		b = append(append(b, `,"usage":`...), usageObject(u)...)
	}
	e.buf = append(b, '}')
	e.done = true
	return e.w.Result(e.buf)
}

// usageLoss reports what of a usage the usage object has no place for: anything but whole characters and
// voices billed (and the object's own members).
func usageLoss(opt wire.ResponseOptions, u *neutral.Usage) error {
	if u == nil {
		return nil
	}
	if u.Reported != 0 || len(u.CacheWriteTokens) > 0 || len(u.InputByModality) > 0 || len(u.OutputByModality) > 0 ||
		len(u.CacheReadByModality) > 0 || len(u.ToolUses) > 0 || u.Cost != nil || u.Calls > 1 {
		if err := speechwire.Lose(opt, "usage_field", "usage", "the usage object counts billed characters and voices only"); err != nil {
			return err
		}
	}
	for _, k := range slices.Sorted(maps.Keys(u.Units)) {
		if _, whole := u.Units[k].Int(); k != "text_in_characters" && k != "voices_created" || !whole {
			if err := speechwire.Lose(opt, "usage_field", "usage.units."+k, "the usage object counts whole billed characters and voices only"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close ends the stream with the event of status 2, if the end event did not write it.
func (e *encoder) Close() error {
	if e.err != nil {
		return e.err
	}
	if e.done {
		return nil
	}
	return e.end(&neutral.SpeechEvent{Type: neutral.SpeechEnd})
}

// ---------------------------------------------------------------- passthrough

// spec is the shape of the answer and of an event (the same object), for patches: usage is the usage
// object, where members are added.
var spec = func() *patch.Spec {
	usage := patch.Obj("", []string{"characters", "count"}, nil)
	usage.Role = patch.Usage
	info := patch.Obj("", []string{"audio_length", "audio_sample_rate", "audio_size", "bitrate", "audio_format", "audio_channel",
		"invisible_character_ratio", "usage_characters", "word_count"}, nil)
	data := patch.Obj("", []string{"audio", "status", "ced"}, nil)
	output := patch.Obj("", []string{"trace_id", "base_resp"}, map[string]*patch.Shape{"data": data, "extra_info": info})
	body := patch.Obj(patch.KindResponse, []string{"request_id", "code", "message"}, map[string]*patch.Shape{"output": output, "usage": usage})
	return &patch.Spec{
		Body:        body,
		Event:       func(wire.RawEvent) *patch.Shape { return body },
		UsageAt:     "usage",
		DecodeUsage: decodeUsage,
		// output, which every DashScope answer carries ({request_id, output, usage}); an error body has none
		Identity: []patch.Ident{patch.Is("output")},
	}
}()

func decodeUsage(raw []byte) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s usage: %w", Name, err)
	}
	u := readUsage(o, raw)
	u.Extra = nil
	return u, nil
}

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

// ScanBody reads the answer's usage object, and its audio length (output.extra_info.audio_length), which
// the call is billed by as the decoder reads it: a length that is no count of milliseconds is left out
// and named in the usage's Unread (a usage holding only it where the answer carries none), the usage's
// counts read all the same.
func (codec) ScanBody(body []byte) (wire.BodyScan, error) {
	bs, err := spec.ScanBody(body)
	if err != nil || bs.UsageErr != nil {
		return bs, err
	}
	if info, ok := jsonscan.Path(body, "output", "extra_info"); ok {
		if v := badLength(info); v != nil {
			bs.AddUnread(lengthName, v, neutral.UsageCount{})
		}
	}
	return bs, nil
}

// badLength is an extra_info's audio_length where it is no count of milliseconds (readInfo's rule), as it
// came; nil where it is one, null or absent.
func badLength(info []byte) []byte {
	v, ok := jsonscan.Find(info, "audio_length")
	if !ok || jsonscan.IsNull(v) {
		return nil
	}
	if _, ok := millis(v); ok {
		return nil
	}
	return bytes.TrimSpace(v)
}

// ReportsModel: the answers name no model.
func (codec) ReportsModel() bool { return false }

// BodyReasoning: speech carries no reasoning.
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Name == dsapi.ErrorEvent || ev.Comment {
		return wire.Patched{}, nil
	}
	return spec.PatchEvent(dst, ev, p, add, spans)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return dsaudio.NewRawReader(r, buf)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return dsaudio.NewRawWriter(w) }

// ScanEvent scans an event of a stream whose audio was sent before (the event of status 2's audio is the
// aggregate); a stream is scanned with NewStreamScanner, which knows.
func (codec) ScanEvent(ev wire.RawEvent, u *neutral.Usage, sc *wire.Scan) error {
	s := scanner{sent: true}
	return s.ScanEvent(ev, u, sc)
}

// NewStreamScanner scans one stream: whether audio came before the event of status 2 decides whether its
// audio is the aggregate (not spanned) or the whole audio of a stream of one event (the next bytes).
func (codec) NewStreamScanner() wire.StreamScanner { return &scanner{} }

var _ wire.StreamScanners = codec{}

type scanner struct{ sent, wasSent bool }

// Unscan forgets that the last event sent audio.
func (s *scanner) Unscan() { s.sent = s.wasSent }

// ScanEvent: an audio chunk is content with its hex spanned as Media; the usage object is the usage (final
// on the event of status 2, which ends the stream); an error event, a DashScope error body or a base_resp
// with a code fails and ends it.
func (s *scanner) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	s.wasSent = s.sent
	switch {
	case ev.Comment:
		sc.Heartbeat = true
		return nil
	case ev.Name == dsapi.ErrorEvent:
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	c, err := parseChunk(ev.Data)
	if err != nil {
		return err
	}
	if c.code != "" && !c.output || c.errCode != 0 {
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	final := c.status == 2
	if len(c.audio) > 0 && (!final || !s.sent) {
		sc.Content = true
		sc.Media, sc.MediaEncoding = c.audioAt, "hex"
		if !s.sent {
			s.sent, sc.Stateful = true, true
		}
	}
	if final {
		sc.Terminal, sc.Complete, sc.Stateful = true, true, true
	}
	var bad []byte
	if final && c.info != nil {
		bad = badLength(c.info) // the audio's length, billed as the decoder reads the end's
	}
	if c.usage != nil || bad != nil {
		var u *neutral.Usage
		var err error
		if c.usage != nil {
			u, err = decodeUsage(c.usage)
		}
		if err == nil {
			u = unreadLength(u, bad)
		}
		sc.TakeUsage(ev.Data, c.usage, u, err) // unreadable, it is the event's UsageErr
		sc.FinalUsage = final
	}
	if !sc.Content && !sc.Terminal {
		sc.Heartbeat = true
	}
	return nil
}
