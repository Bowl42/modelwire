package wire

import (
	"io"
	"net/http"

	"github.com/Bowl42/modelwire/neutral"
)

// StrictDecoder is implemented by the codec of a sibling dialect (registry siblings_of: a view of its base
// dialect's wire, as google.speech of google.generate_content): its strict reading of a body of the base's
// wire, for dialect.Interpretations. A view does not claim a body by spotting one field: the whole body
// must fit it.
type StrictDecoder interface {
	// DecodeStrict reads w as this view. Every member of the body the view neither reads into its neutral
	// form nor keeps in its own Extra (a conversation history, tools, a system instruction, generation
	// settings it does not model) is an issue: Kind Unrepresentable, ScopeDialect, Path the member's path
	// in the body, in the body's order. No issue: the whole body fits the view. An error is a body that is
	// not readable as the view's wire at all (not JSON, a member of the wrong type).
	DecodeStrict(w *Inbound) ([]Issue, error)
}

// AudioBodies is implemented by speech codecs whose whole (not streamed) answer can be read as it
// arrives: the audio's bytes come out decoded (from base64 or hex where the body carries them so) while
// the body is read, so an answer of tens of megabytes is never held whole, neither as the body nor as the
// audio.
type AudioBodies interface {
	// NewAudioBodyReader reads one successful answer; ctx carries the response headers and, where given,
	// the request it answers (whose asked format may fix what the body leaves unstated). limits.Rest
	// bounds what is kept besides the audio (the members of a JSON envelope); limits.Record is unused.
	NewAudioBodyReader(r io.Reader, ctx StreamContext, limits BodyLimits) AudioBodyReader
}

// AudioBodyReader reads one speech answer's audio.
type AudioBodyReader interface {
	// Read reads the audio's bytes, decoded, as io.Reader does; io.EOF after the last. A body cut short is
	// an error wrapping ErrTruncated and io.ErrUnexpectedEOF.
	Read(p []byte) (int, error)
	// Format is the audio's format as far as known before its first byte: what the body states ahead of
	// the audio, else the headers, else the asked format through the dialect's documented table; fields
	// left unknown stay empty. It may read the start of the body.
	Format() (neutral.AudioFormat, error)
	// Response is the rest of the answer, read to its end (audio not yet read is passed over): model,
	// format, seconds, timings, usage (with Raw) and the members the codec does not know, as DecodeResponse
	// gives them, with Audio.Data nil (Audio.URL set where the answer gives a link).
	Response() (*neutral.SpeechResponse, error)
}

// ResultFiles is implemented by codecs whose finished job leaves its result in a file the job's answer
// links to (DashScope's transcription_url, an asynchronous embedding job's result URL): the caller fetches
// the link (Resp.Result's URL, or where the codec's doc says) and the file decodes with ReadResultFile.
type ResultFiles[Resp any] interface {
	// ReadResultFile reads a result file as it arrives (decompressed where the file is compressed, as
	// h's Content-Encoding or the codec's doc says): the whole answer the job produced. limits bound one
	// record (Record) and what is kept besides the records (Rest).
	ReadResultFile(r io.Reader, h http.Header, limits BodyLimits) (*Resp, error)
}
