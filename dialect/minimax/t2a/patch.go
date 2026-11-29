package t2a

import (
	"io"

	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

// The shapes of the answer and of a chunk (the same object), for patches: extra_info is the usage object,
// where members are added.
var spec = func() *patch.Spec {
	info := patch.Obj("", []string{"audio_length", "audio_sample_rate", "audio_size", "bitrate", "audio_format", "audio_channel",
		"invisible_character_ratio", "usage_characters", "usage_voice_count", "word_count", "norm_text_char_count"}, nil)
	info.Role = patch.Usage
	data := patch.Obj("", []string{"audio", "status", "subtitle_file", "subtitle", "subtitles"}, nil)
	body := patch.Obj(patch.KindResponse, []string{"trace_id", "base_resp"}, map[string]*patch.Shape{"data": data, "extra_info": info})
	return &patch.Spec{
		Body:        body,
		Event:       func(wire.RawEvent) *patch.Shape { return body },
		UsageAt:     "extra_info",
		DecodeUsage: decodeUsage,
		// data and base_resp, which every answer carries (the reference in t2a.go); an error inside a 200
		// answer, whose data is null, is not an answer
		Identity: []patch.Ident{patch.Is("data"), patch.Is("base_resp")},
	}
}()

// DecodeUsage reads a usage object as the response and stream decoders do: extra_info (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// decodeUsage reads extra_info's usage; nil where it states none.
func decodeUsage(raw []byte) (*neutral.Usage, error) {
	in, err := readInfo(raw)
	return in.usage, err
}

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, nil)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

// ScanEvent scans a chunk of a stream whose audio was sent before (the chunk of status 2's audio is the
// aggregate); a stream is scanned with NewStreamScanner, which knows.
func (codec) ScanEvent(ev wire.RawEvent, u *neutral.Usage, sc *wire.Scan) error {
	s := scanner{sent: true}
	return s.ScanEvent(ev, u, sc)
}

// NewStreamScanner scans one stream: whether audio came before the chunk of status 2 decides whether its
// audio is the aggregate (not spanned) or the whole audio of a stream of one chunk (the next bytes).
func (codec) NewStreamScanner() wire.StreamScanner { return &scanner{} }

var _ wire.StreamScanners = codec{}

type scanner struct{ sent, wasSent bool }

// Unscan forgets that the last event sent audio.
func (s *scanner) Unscan() { s.sent = s.wasSent }

// ScanEvent: an audio chunk is content with its hex spanned as Media; a subtitle is content; the chunk of
// status 2 ends the stream and carries the final usage (extra_info); a base_resp with a code is an error.
func (s *scanner) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	s.wasSent = s.sent
	if ev.Comment {
		sc.Heartbeat = true
		return nil
	}
	c, err := parseChunk(ev.Data)
	if err != nil {
		return err
	}
	if c.errCode != 0 {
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
	if c.subtitle != nil || c.subtitles != nil {
		sc.Content = true
	}
	if final {
		sc.Terminal, sc.Stateful = true, true
		if c.info != nil {
			u, err := decodeUsage(c.info)
			if u != nil || err != nil {
				sc.TakeUsage(ev.Data, c.info, u, err) // unreadable, it is the event's UsageErr
				sc.FinalUsage = true
			}
		}
	}
	if !sc.Content && !sc.Terminal {
		sc.Heartbeat = true
	}
	return nil
}
