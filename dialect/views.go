package dialect

import (
	"fmt"
	"io"
	"net/http"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- sibling views

// Interpretation is one view a caller's request can be read as, and whether the whole body fits it.
type Interpretation struct {
	// Dialect is the view: the API the request was read with, or one of its siblings (the registry's
	// siblings_of: google.speech of google.generate_content).
	Dialect string
	// Representable reports that the view reads every member of the body into its neutral form or its own
	// Extra, with no issue of the dialect's scope. For the API the request was read with, it is whether
	// the request decodes (Decode).
	Representable bool
	// Issues are what keeps the view from being representable: the members it has no place for (a
	// conversation history, tools, other generation settings make a speech view not representable), or
	// why the body does not decode.
	Issues []Issue
}

// Interpretations reads the request under the API it came in on and under each sibling view given, and
// lists them all, the API's own first, in the order given. It declares none invalid and never fails
// because several fit: which view a gateway serves is the caller's choice (by route, by the model's catalog
// views, or by picking a representable one). A sibling must be registered, with this API's dialect as its
// registry base (catalog.Vocabulary's siblings_of); anything else is an error, as is an Inbound that names
// no request.
//
// A view does not claim a body by spotting one field: a sibling's strict reading must place every member
// of the body (a body with a speechConfig, a conversation history and tools is a chat request, and not
// representable as speech).
func (in *Inbound[Req]) Interpretations(siblings ...string) ([]Interpretation, error) {
	if in.op != OpRequest {
		return nil, fmt.Errorf("%s: a %s names no request to interpret", in.info.name, in.op)
	}
	out := make([]Interpretation, 0, 1+len(siblings))
	base := Interpretation{Dialect: in.info.name, Representable: true}
	if _, err := in.Decode(); err != nil {
		base.Representable = false
		base.Issues = []Issue{{Code: "request_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Message: err.Error()}}
	}
	out = append(out, base)
	reg := catalog.Vocabulary()
	for _, name := range siblings {
		d, ok := reg.Dialects[name]
		if !ok || d.SiblingsOf != in.info.name {
			return nil, fmt.Errorf("%s: %s is not a sibling view of it", in.info.name, name)
		}
		s, err := wire.CodecOf[wire.StrictDecoder](name)
		if err != nil {
			return nil, fmt.Errorf("%s: sibling %s: %w", in.info.name, name, err)
		}
		v := Interpretation{Dialect: name}
		w, err := in.wireWithQuery()
		if err != nil {
			return nil, err
		}
		issues, err := s.DecodeStrict(w)
		switch {
		case err != nil:
			v.Issues = []Issue{{Code: "request_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Message: err.Error()}}
		default:
			v.Issues = issues
			v.Representable = true
			for _, is := range issues {
				if is.Scope == wire.ScopeDialect {
					v.Representable = false
					break
				}
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// ---------------------------------------------------------------- whole audio answers

// AudioBody is a whole (not streamed) speech answer read as it arrives: the audio's bytes come out
// decoded (from base64 or hex, where the dialect's body carries them so) while the body is read, so an
// answer of tens of megabytes is never held whole, neither as the body nor as the audio. Read it as an
// io.Reader, then Response for the rest:
//
//	b, err := speech.ReadAudio(resp, dialect.ForRequest(req))
//	if err != nil { ... }
//	defer b.Close()
//	f, err := b.Format() // what the answer says the audio is, before its first byte
//	if _, err := io.Copy(w, b); err != nil { ... }
//	rest, err := b.Response() // model, seconds, timings, usage; Audio.Data nil
type AudioBody struct {
	r    wire.AudioBodyReader
	body io.Closer
}

// ReadAudio starts reading a whole speech answer as it arrives. An error status (not 2xx) is read whole
// (WithMaxBody bounds it) and returned as a *neutral.Error, as ReadError reads it; a dialect that cannot
// read its answer so returns an error wrapping errors.ErrUnsupported. ForRequest gives the request the
// answer is for, whose asked format fixes what a raw body's headers leave unstated (OpenAI's pcm: 24 kHz
// 16-bit mono); WithMaxBody bounds what is kept besides the audio (the members of a JSON envelope).
func (a *API[Req, Resp, E]) ReadAudio(resp *http.Response, opts ...ReadOption) (*AudioBody, error) {
	if !ok2xx(resp.StatusCode) {
		return nil, a.ReadError(resp, opts...)
	}
	if a.audio == nil {
		resp.Body.Close()
		return nil, unsupported(a.info.name, "reading audio answers as they arrive")
	}
	c := readOptions(opts)
	r := a.audio.NewAudioBodyReader(resp.Body, c.streamContext(resp.Header), wire.BodyLimits{Rest: c.maxBody})
	return &AudioBody{r: r, body: resp.Body}, nil
}

// Read reads the audio's bytes, decoded; io.EOF after the last. A body cut short is an error wrapping
// ErrTruncated.
func (b *AudioBody) Read(p []byte) (int, error) { return b.r.Read(p) }

// Format is the audio's format as far as the answer, its headers and the asked format state it before
// the first byte; a field none of them states is empty (unknown, never guessed).
func (b *AudioBody) Format() (neutral.AudioFormat, error) { return b.r.Format() }

// Response is the rest of the answer, read to its end (audio not yet read is passed over): the model,
// format, seconds, timings, usage (with Raw) and the members the codec does not know, as ReadResponse
// gives them, with Audio.Data nil.
func (b *AudioBody) Response() (*neutral.SpeechResponse, error) { return b.r.Response() }

// Close closes the body.
func (b *AudioBody) Close() error { return b.body.Close() }

// ---------------------------------------------------------------- result files

// ReadResultFile reads the file a finished job left its result in (DashScope's transcription_url, an
// asynchronous embedding job's result file), fetched by the caller from the link the job's answer gives,
// into the whole answer: a *neutral.TranscriptionResponse, *neutral.EmbeddingResponse, ... (the API's
// response type). It closes the body. An error status is read as ReadError reads it; a dialect whose jobs
// leave no result file returns an error wrapping errors.ErrUnsupported. WithMaxEvent bounds one record,
// WithMaxBody what is kept besides the records.
func (a *API[Req, Resp, E]) ReadResultFile(resp *http.Response, opts ...ReadOption) (*Resp, error) {
	if !ok2xx(resp.StatusCode) {
		return nil, a.ReadError(resp, opts...)
	}
	defer resp.Body.Close()
	if a.files == nil {
		return nil, unsupported(a.info.name, "reading result files")
	}
	c := readOptions(opts)
	r, err := a.files.ReadResultFile(resp.Body, resp.Header, wire.BodyLimits{Record: c.maxEvent, Rest: c.maxBody})
	if err != nil {
		return nil, fmt.Errorf("%s: reading the result file: %w", a.info.name, err)
	}
	return r, nil
}
