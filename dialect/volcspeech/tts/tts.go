// Package tts is the codec of Doubao Speech's speech synthesis v3 over HTTP, volcspeech.tts (Volcano
// Engine, openspeech.bytedance.com): POST api/v3/tts/unidirectional answers with JSON objects, one after
// another in a chunked body, and POST api/v3/tts/unidirectional/sse with the same objects as server-sent
// events. The request body is the same on both.
//
// # Model and headers
//
// The model is the X-Api-Resource-Id header ("chooses the model version, and decides the billing":
// seed-tts-2.0, seed-tts-1.0, seed-tts-1.0-concurr, seed-icl-2.0, seed-icl-1.0, seed-icl-1.0-concurr):
// the neutral Model, required. req_params.model (seed-tts-2.0-standard or seed-tts-2.0-expressive, for
// voice cloning 2.0 only) is a member of the body, kept in Extra with the other members the neutral form
// does not model. X-Api-Request-Id, the client's id of the request, is kept in Extra (a private marker,
// vsapi.SetRequestID) and written back (the V3 page lists it optional, the newer unidirectional page
// required: the codec requires nothing it would have to make up). X-Control-Require-Usage-Tokens-Return asks the last object to
// report usage: written as the request carried it (kept), else "*" ("return the usage data supported")
// where the caller asks for usage (wire.EncodeOptions.StreamUsage, or the catalog model's request_fields
// naming the header). The credentials (X-Api-Key, or X-Api-App-Id and X-Api-Access-Key) are the
// signer's: auth.Header, auth.HeaderPair.
//
// # Request
//
//   - req_params.text is the neutral Text; req_params.ssml the Text of an SSML request (SSML true; the
//     page: ssml takes precedence over text, and a text sent beside it is kept in Extra).
//   - req_params.speaker ("required") is the voice by id (Voice.Ref). A voice mix is req_params.mix_speaker
//     with a speaker of custom_mix_bigtts: its mix_factor values are fractions summing to 1, which the
//     neutral whole-number weights do not state, so mix_speaker stays in Extra and Voice.Mix is not
//     representable; nor is a reference recording.
//   - req_params.audio_params.format is the neutral Output's container and codec through the table of
//     Formats (mp3, ogg_opus, pcm; and wav, which "the API takes without an error, but a stream then
//     repeats the WAV header", per the page); sample_rate and bit_rate are the Output's own; the request
//     has no channel count. Defaults: 24000 Hz (the format's default is disputed between the publisher's pages: mp3, pcm).
//   - audio_params.speech_rate is the neutral Speed: "range [-50, 100]; 100 is 2.0x speed, -50 is 0.5x",
//     default 0: rate = (speed - 1) * 100, computed exactly in decimal.
//   - audio_params.enable_timestamp (the page: TTS 1.0 voices; its §2.4 table: TTS 1.0 and ICL 1.0) and
//     audio_params.enable_subtitle (TTS 2.0 and ICL 2.0) both give each sentence's text with its words'
//     times: the neutral Timestamps (["sentence", "word"]; any subset of the two asks for them). The
//     field written is the one the request was read with, else the one the page gives the resource:
//     enable_timestamp for seed-tts-1.0, seed-tts-1.0-concurr, seed-icl-1.0 and seed-icl-1.0-concurr,
//     enable_subtitle for seed-tts-2.0 and seed-icl-2.0; for another resource Timestamps is not
//     representable.
//   - req_params.additions is "a JSON string" of further settings: its explicit_language ("read only text
//     of this language": zh-cn, en, ja, ...) is the neutral Language where it is one language tag (not
//     "crosslingual" or a comma list), its context_texts ("voice instructions, ... only the first value
//     of the list takes effect") the neutral Instructions where it holds one string; its other members
//     are kept and written back into the string. An additions that is not a string holding a JSON object
//     is kept as it came.
//   - user.uid is the neutral User.
//   - Stream: json_objects is the unidirectional path, events the .../sse path; a whole answer
//     (FramingNone) is the unidirectional path's body read whole. Raw audio and a JSON array do not exist.
//   - emotion, emotion_scale, loudness_rate, the additions' other settings, namespace, mix_speaker and any
//     member the codec does not know stay in Extra under the dialect's name (nested members under the
//     private markers "@user", "@req_params", "@audio_params" and "@additions"). Turns, Voices, a seed, a
//     URL delivery and a deferred answer have no place.
//
// # Answer and stream
//
// Every object is {code, message, data, ...}: code 0 with data a base64 string is audio; code 0 with a
// sentence object {text, words [{word, startTime, endTime, confidence}], phonemes} is a sentence's timing
// (the page: a sentence starts at its first word's startTime and ends at its last word's endTime; times in
// seconds, relative to the whole session); code 20000000 ends the synthesis, with usage {text_words} where
// the header asked for it ("text_words: the number of billed characters": Units["text_in_characters"],
// from the literal; Raw the usage object); any other code is an error (45000000 a voice not permitted or
// "quota exceeded for types: concurrency", 40402003 text over the limit, 55000000 a server error). The
// server-sent events name the object: 352 TTSResponse (audio), 351 TTSSentenceEnd (a sentence), 152
// SessionFinish (the end), 153 SessionFailed, 151 SessionCancel (both errors).
//
// Decoding: the start event's format is the asked format through the table (wire.StreamContext.Request,
// a *neutral.SpeechRequest), with the documented rate where the request leaves it open (24000 Hz; a format
// the request leaves open stays unknown: the publisher's pages disagree on its default); without the
// request it states nothing (nothing in the answer states the format; the response
// headers name none). Each audio object's base64 is decoded once into a buffer reused for every event. A
// sentence is a timing event: a Segment (ID s0, s1, ... in order; its phonemes kept in Extra) and its
// words (confidence kept in Extra). The input ending before the object of code 20000000 (or an error) is
// truncated. Without the request's framing, the framing is the Content-Type's (text/event-stream), else
// the first byte's ('{': JSON objects).
//
// A whole answer (DecodeResponse, AudioBodies) is the unidirectional body read to its end: the audio
// joined, the sentences, the usage; an error object in it is returned as the error. Members of the
// objects the codec does not know are kept in the answer's Extra (the first value of a name).
//
// Encoding: audio objects (base64), sentence objects (a segment's start and end must be its words' for
// the wire to carry them), the end object with usage {text_words}; an error object (code and message);
// a heartbeat is a comment in server-sent events and an empty line between JSON objects. What the wire has
// no place for is a loss, refused unless allowed.
//
// Passthrough (wire.Patcher): each object is scanned once; an audio object's data is Facts.Media
// (base64); the object of code 20000000 is terminal and carries the final usage, where patch members are
// added; a whole body's objects are scanned and patched one by one. The raw writer writes each event in
// the framing it came in (a server-sent event's frame, else an object and a line end). Nothing in an
// answer names the model.
//
// Not documented: the Content-Type of the unidirectional answer (the encoder writes application/json);
// the HTTP status and body of an error answer before the stream starts (read as the status headers or a
// code/message object, written as a code/message object with the status of its kind); the shape of the
// 151 SessionCancel event (read as an error with the object's code and message); whether a
// sentence object comes for SSML input on 2.0 voices ("no subtitles, no error").
//
// Sources (read 2026-11-20): https://www.volcengine.com/docs/6561/1598757 (its markdown
// https://docs.volcengine.com/docs/zh/doubao-voice/http-chunked-sse-unidirectional-streaming-v3.md and
// the page's two Python samples); https://www.volcengine.com/docs/6561/2528925 (the newer page of the
// same unidirectional API, https://docs.volcengine.com/docs/zh/doubao-voice/unidirectional-streaming-text-to-speech-http.md:
// the same wire; its usage header "with * returns the billed characters"); https://www.volcengine.com/docs/6561/2534847
// (the former console's headers).
package tts

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vstts"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "volcspeech.tts"
	// Path (the JSON objects, and a whole answer) and SSEPath (server-sent events) are relative to
	// https://openspeech.bytedance.com.
	Path    = "api/v3/tts/unidirectional"
	SSEPath = Path + "/sse"
	// DefaultSampleRate is the rate the API makes where the request names none. The format's default is
	// disputed (mp3 on the V3 page, pcm on another of the publisher's pages): an omitted format is unknown.
	DefaultSampleRate = 24000
)

// TTS is the Doubao Speech text to speech API (volcspeech.tts).
var TTS = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := readUsage(raw)
	return u, "", err
}

var (
	_ wire.SpeechCodec   = codec{}
	_ wire.SpeechStreams = codec{}
	_ wire.Framings      = codec{}
	_ wire.Patcher       = codec{}
	_ wire.AudioBodies   = codec{}
	_ wire.FieldPaths    = codec{}
)

// Formats are the audio_params.format values and what each is: the page's mp3, ogg_opus and pcm (the
// sample layout of pcm is not stated), and wav, which it says the API takes.
var Formats = []wire.AudioFormatValue{
	{Value: "mp3", Format: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}},
	{Value: "ogg_opus", Format: neutral.AudioFormat{Container: "ogg", Codec: "opus"}},
	{Value: "pcm", Format: neutral.AudioFormat{Container: "none", Codec: "pcm"}},
	{Value: "wav", Format: neutral.AudioFormat{Container: "wav"}},
}

// params is the dialect's form of the body: the timestamp field of each resource the page names.
var params = vstts.Params{Name: Name, Title: "Doubao Speech TTS", Formats: Formats, Deliver: neutral.DeliverData,
	TimestampFields: map[string]string{
		"seed-tts-1.0": vstts.FieldTimestamp, "seed-tts-1.0-concurr": vstts.FieldTimestamp, "seed-icl-1.0": vstts.FieldTimestamp,
		"seed-icl-1.0-concurr": vstts.FieldTimestamp, "seed-tts-2.0": vstts.FieldSubtitle, "seed-icl-2.0": vstts.FieldSubtitle,
	},
	Takes: []string{"model", "text", "ssml", "voice", "instructions", "language", "speed", "output", "timestamps", "deliver", "stream", "user", "extra"},
}

// FormatOf is what a format value is (the default where v is empty); ok false for a value the table does
// not list.
func FormatOf(v string) (neutral.AudioFormat, bool) { return params.FormatOf(v, "") }

func pick(o neutral.AudioFormat, m *catalog.Model) (string, wire.AudioFit, bool) {
	return params.Pick(o, m)
}

func (codec) Name() string { return Name }

// RequestIDHeader is X-Tt-Logid, the server's log id of the request ("print it to locate problems").
func (codec) RequestIDHeader() string { return vsapi.LogIDHeader }

// FieldPaths are the request fields whose defaults the page states: the format (as the format it
// describes), the sample rate and the speech rate (as the speed it is).
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = params.FieldPaths("")

// CheckRequest states the dialect's rules (vstts.Params.Check), and that the stream is JSON objects or
// events.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	params.Check(r, opt, d)
	switch r.Stream {
	case neutral.FramingRaw, neutral.FramingJSONArray:
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " streams JSON objects or server-sent events only",
			Actions: []wire.Action{wire.Set("set", wire.ImpactChangesRepresentation, "stream", neutral.FramingJSONObjects)}})
	}
}

// path is the request path of a framing.
func path(f neutral.StreamFraming) string {
	if f == neutral.FramingEvents {
		return SSEPath
	}
	return Path
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	h := vsapi.Header(r.Model, r.Extra, Name)
	if v := params.UsageReturn(r, opt); v != "" {
		h.Set(vsapi.UsageReturnHeader, v)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: path(r.Stream), Headers: h, Body: body.Bytes(params.Body(r, opt))}, nil
}

// framingOf is the framing a request path asks for; ok false for a path that is not the dialect's.
func framingOf(p string) (neutral.StreamFraming, bool) {
	p, _, _ = strings.Cut(strings.Trim(p, "/"), "?")
	switch p {
	case "", Path:
		return neutral.FramingJSONObjects, true
	case SSEPath:
		return neutral.FramingEvents, true
	}
	return "", false
}

// DecodeRequest reads a request: the path chooses the framing, the headers carry the model and the
// request id; a member named twice is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	f, ok := framingOf(w.Path)
	if !ok {
		return nil, fmt.Errorf("%s request: %s is not a path of the dialect", Name, w.Path)
	}
	r := &neutral.SpeechRequest{}
	if f == neutral.FramingEvents {
		// the unidirectional request asks for nothing of its own: read whole or as it comes, its answer is
		// the same objects (Stream left none; FramingJSONObjects is a reader's choice)
		r.Stream = f
	}
	if err := params.Decode(w, r); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	return r, nil
}

// Peek reads the model (the resource id header) and the framing (the path); the body must be an object
// that names no member twice.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	f, ok := framingOf(w.Path)
	if !ok {
		return wire.Peek{}, fmt.Errorf("%s request: %s is not a path of the dialect", Name, w.Path)
	}
	if _, err := vsapi.Parse(w.Body); err != nil {
		return wire.Peek{}, fmt.Errorf("%s request: %w", Name, err)
	}
	// the unidirectional request is the same whether its answer is read whole or as it comes: only the
	// server-sent-event path asks for a stream of its own
	var p wire.Peek
	if f == neutral.FramingEvents {
		p = wire.Peek{Stream: true, Framing: f}
	}
	if w.Headers != nil {
		p.Model = w.Headers.Get(vsapi.ResourceHeader)
	}
	return p, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return vsapi.DecodeError(Name, w) }

// EncodeError writes a code/message object with the status of the error's kind.
func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(vsapi.HTTPStatus(Name, e), vsapi.AppendObject(nil, Name, e))
}
