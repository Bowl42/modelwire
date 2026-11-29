package wire

import (
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Streams depend on more than their bytes: the framing a request asked for (OpenAI speech's raw bytes or
// server-sent events), the response's headers (which coded format raw bytes are), the request itself (the
// format it asked for, which a start event states where the stream does not). A decoder is given that
// context; a writer is given the resolved descriptor its headers were written from, so that the headers
// and the bytes always agree.

// StreamContext is what a stream's framing and format depend on beyond its bytes.
type StreamContext struct {
	// Framing is the framing the upstream request asked for (requested, not resolved); "" when the request
	// does not say: a codec with several framings then reads it from Header (FramingOf), else from the
	// bytes.
	Framing neutral.StreamFraming
	// Header is the response's headers, nil when unknown.
	Header http.Header
	// Request is the neutral request the stream answers (*neutral.SpeechRequest, ...), nil when unknown;
	// codecs read only what their package doc says they use (the asked format, timestamps).
	Request any
	// Model is the catalog model the request was rendered for, viewed for the codec's dialect; nil when
	// unknown.
	Model *catalog.Model
	// MaxEvent bounds one event of the stream as its framing holds it (0: DefaultMaxEvent; Unbounded: no
	// bound): a reader fails on a larger one with an error wrapping ErrEventTooLarge, having never held it
	// all.
	MaxEvent int
}

// Unbounded is the MaxEvent of a decoder reading events another reader read under the caller's bound
// already (a stream's events rewritten, one event decoded again): the bound applies once, to the
// upstream's event, never again to bytes made from it.
const Unbounded = -1

// MaxEventOf is the largest event a reader given max (a MaxEvent) takes.
func MaxEventOf(max int) int {
	switch {
	case max == Unbounded:
		return math.MaxInt >> 1 // a reader adds its buffer sizes to it
	case max <= 0:
		return DefaultMaxEvent
	}
	return max
}

// Unbounded is the context for a decoder that reads events c's reader bounded already: c, with no bound
// of its own (Unbounded).
func (c StreamContext) Unbounded() StreamContext {
	c.MaxEvent = Unbounded
	return c
}

// Buffers are what an event decoder's reader reads events into: bounded by MaxEvent, lent by the
// library's pool.
func (c StreamContext) Buffers() Buffers { return Buffers{MaxEvent: c.MaxEvent} }

// FramingOf is the framing a stream's Content-Type says: events for text/event-stream and the AWS event
// stream, raw for audio and octet streams, json_array for application/json; "" for anything else.
func FramingOf(h http.Header) neutral.StreamFraming {
	ct := h.Get(HeaderContentType)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.TrimSpace(ct)
	switch {
	case ct == "":
		return ""
	case strings.EqualFold(ct, ContentTypeSSE) || strings.EqualFold(ct, ContentTypeEventStream):
		return neutral.FramingEvents
	case len(ct) > 6 && strings.EqualFold(ct[:6], "audio/") || strings.EqualFold(ct, "application/octet-stream"):
		return neutral.FramingRaw
	case strings.EqualFold(ct, "application/json"):
		return neutral.FramingJSONArray
	}
	return ""
}

// Framings is implemented by stream codecs that write more than server-sent events (or their dialect's one
// event framing): the framings their encoder writes (Gemini: events and json_array; OpenAI speech: raw and
// events). A codec that does not implement it writes FramingEvents only.
type Framings interface {
	Framings() []neutral.StreamFraming
}

// FormatBasis says where a descriptor's format came from.
type FormatBasis string

const (
	// FormatNone: the descriptor states no format (a stream that carries none, chat, images).
	FormatNone FormatBasis = ""
	// FormatRequested: from the caller's request alone (it fixed the format; no start event was read).
	FormatRequested FormatBasis = "requested"
	// FormatObserved: from the upstream stream's start event (which prefers the stream's own statement,
	// then the response headers, then what the upstream request fixed through a documented table).
	FormatObserved FormatBasis = "observed"
	// FormatAgreed: both state it, without contradicting each other.
	FormatAgreed FormatBasis = "agreed"
)

// StreamDescriptor is a resolved output stream: what the headers say and what the encoder writes. The
// same value goes to ResponseHeader and to NewStreamWriter.
type StreamDescriptor struct {
	// Requested is the framing the caller asked for; Resolved the one written (they differ where the
	// writer reframes: raw upstream audio written as the caller's events, which is resolved events).
	Requested, Resolved neutral.StreamFraming
	// ContentType is the Content-Type of what is written.
	ContentType string
	// Format is the format of the bytes written (raw) or of the audio inside events; nil where the answer
	// carries no audio. Basis says where it came from.
	Format *neutral.AudioFormat
	Basis  FormatBasis
}

// Events is the descriptor of a stream of a dialect's events, as written to a caller who asked for them:
// what a codec that renders its stream through another dialect's encoder gives that encoder, and what
// tests write streams with.
var Events = StreamDescriptor{Requested: neutral.FramingEvents, Resolved: neutral.FramingEvents}

// AudioMediaType is the media type of audio in a format, for a raw body's Content-Type: the registered
// type of its container (audio/mpeg, audio/ogg, audio/webm, audio/wav, audio/flac, audio/aac, audio/mp4,
// audio/aiff); for samples without a container, audio/L16 (RFC 2586) for 16-bit signed big-endian PCM
// with its rate and channels; "" where no registered type describes the format exactly (raw
// little-endian PCM, opus packets without a container, a format that states no container).
func AudioMediaType(f neutral.AudioFormat) string {
	switch f.Container {
	case "mpeg_audio":
		return "audio/mpeg"
	case "ogg":
		return "audio/ogg"
	case "webm":
		return "audio/webm"
	case "wav":
		return "audio/wav"
	case "flac":
		return "audio/flac"
	case "adts":
		return "audio/aac"
	case "mp4":
		return "audio/mp4"
	case "aiff":
		return "audio/aiff"
	case "none":
		if f.Codec == "pcm" && f.PCM != nil && *f.PCM == (neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "big"}) && f.SampleRate != nil {
			t := "audio/L16;rate=" + strconv.Itoa(*f.SampleRate)
			if f.Channels != nil {
				t += ";channels=" + strconv.Itoa(*f.Channels)
			}
			return t
		}
	}
	return ""
}

// AudioFormatOf is what a Content-Type says of the audio in a body: the inverse of AudioMediaType, with
// only what the media type fixes (audio/mpeg: an MP3 elementary stream; audio/L16: big-endian 16-bit
// signed samples at the rate and channels its parameters give); the zero format for any other type.
func AudioFormatOf(h http.Header) neutral.AudioFormat {
	ct := h.Get(HeaderContentType)
	if ct == "" {
		return neutral.AudioFormat{}
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return neutral.AudioFormat{}
	}
	switch mt {
	case "audio/mpeg", "audio/mp3":
		return neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}
	case "audio/ogg":
		return neutral.AudioFormat{Container: "ogg"}
	case "audio/webm":
		return neutral.AudioFormat{Container: "webm"}
	case "audio/wav", "audio/wave", "audio/x-wav", "audio/vnd.wave":
		return neutral.AudioFormat{Container: "wav"}
	case "audio/flac":
		return neutral.AudioFormat{Container: "flac", Codec: "flac"}
	case "audio/aac":
		return neutral.AudioFormat{Container: "adts", Codec: "aac"}
	case "audio/mp4":
		return neutral.AudioFormat{Container: "mp4"}
	case "audio/aiff", "audio/x-aiff":
		return neutral.AudioFormat{Container: "aiff"}
	case "audio/l16":
		f := neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "big"}}
		if r, err := strconv.Atoi(params["rate"]); err == nil && r > 0 {
			f.SampleRate = &r
		}
		if c, err := strconv.Atoi(params["channels"]); err == nil && c > 0 {
			f.Channels = &c
		}
		return f
	}
	return neutral.AudioFormat{}
}
