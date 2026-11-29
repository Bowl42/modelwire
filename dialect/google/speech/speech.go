// Package speech is the codec of the Gemini API's generateContent and streamGenerateContent methods read
// as speech synthesis (google.speech): a view of google.generate_content requests whose whole body is a
// text-to-speech request.
//
// Wire format, from the publisher's pages (read 2026-11-20):
//   - https://aistudio.google.com/docs/speech-generation.md?generate-content=true (the guide: single and
//     multi-speaker requests, parts[].speech_metadata {speaker, style}, speechConfig.voiceConfig.voice,
//     streaming, the audio output formats and their defaults, limitations)
//   - https://aistudio.google.com/api-reference/generate-content/generate-content.md (GenerateContentRequest,
//     GenerationConfig.responseModalities, speechConfig (voiceConfig {prebuiltVoiceConfig {voiceName} |
//     voice}, multiSpeakerVoiceConfig {speakerVoiceConfigs [{speaker, voiceConfig}]}, languageCode),
//     responseFormat.audio {mimeType, delivery, sampleRate, bitRate}, seed, Part.speechMetadata,
//     GenerateContentResponse, Candidate, UsageMetadata)
//   - https://aistudio.google.com/api-reference/generate-content/stream-generate-content.md (the stream:
//     server-sent events with alt=sse, else one JSON array of GenerateContentResponse objects)
//   - https://aistudio.google.com/docs/api-errors.md?generate-content=true (the error body)
//
// # Request
//
// The neutral request maps to the body so:
//   - Text is one user content of one part {text, speechMetadata {style: Instructions}}; Turns are one
//     part per turn {text, speechMetadata {speaker, style}} (the guide's structured dialogue). A body of
//     one part that names no speaker reads as Text (its style as Instructions), any other as Turns.
//     Instructions on Turns have no place (each turn has its own style).
//   - Voice is speechConfig.voiceConfig: a stored voice (voice_...) or a replication key (voicekey_...)
//     goes in voice and reads as a custom voice; a preset name in prebuiltVoiceConfig.voiceName, which
//     every model the guide lists takes (a preset read from voice carries the private marker "@voice" in
//     Voice.Extra, so it is written there again). Voices are multiSpeakerVoiceConfig.speakerVoiceConfigs
//     (the reference: "mutually exclusive with the voice_config field"). A voice given as a recording or a
//     mix has no place.
//   - Language is speechConfig.languageCode (the reference lists its valid values; the API checks them).
//   - Output picks responseFormat.audio.mimeType by the format's description (the catalog model's
//     audio.output_formats entries first, else the dialect's table, gc.FormatTable); its sample rate and
//     bitrate are sampleRate and bitRate. The request has no channel count: a channel count only a picked
//     value's description states is carried, any other is unrepresentable.
//   - Deliver is responseFormat.audio.delivery (INLINE, URI); Seed is generationConfig.seed.
//   - responseModalities is always ["AUDIO"].
//   - Stream: events is streamGenerateContent?alt=sse, json_array streamGenerateContent without alt; the
//     raw framing does not exist.
//   - Speed, SSML, timestamps, a deferred answer and a user have no place.
//
// The body's member names are read in either spelling (the guide writes speech_metadata, the reference
// speechMetadata: the API's JSON mapping takes both); a member named twice, in either spelling, is an
// error. The codec writes the reference's lowerCamelCase names. Members the neutral form does not model
// are kept in Extra under the dialect name: top-level members by name, generationConfig's as one object
// "generationConfig" (with speechConfig's, responseFormat's and responseFormat.audio's own leftovers
// nested in it), a voiceConfig's in Voice.Extra, a turn's part and speech metadata members in
// SpeechTurn.Extra (the metadata's under "speechMetadata"); the members of the one part and content of a
// Text request under the private markers "@part", "@metadata" and "@content".
//
// # Strict reading
//
// DecodeStrict (wire.StrictDecoder) reads a body as this view: an issue (field_unrepresentable,
// Unrepresentable, dialect scope) for every member the view does not model: a conversation of several
// contents or another role than user, a part that is not text, systemInstruction, tools, toolConfig,
// safetySettings, cachedContent, a generation setting other than responseModalities ["AUDIO"],
// speechConfig, responseFormat.audio and seed (temperature, thinkingConfig, maxOutputTokens, ...), a text
// or image responseFormat, and unknown members of the request or of generationConfig. The view's own
// members it keeps in Extra without an issue: model, serviceTier, store and labels at the top, and unknown
// members of speechConfig, voiceConfig, speechMetadata and responseFormat.audio. A body that does not ask
// for audio only (responseModalities absent or other than ["AUDIO"]) is an issue at
// generationConfig.responseModalities.
//
// # Answer and stream
//
// An answer's audio is candidates[0].content.parts[].inlineData {mimeType, data} (base64), read into
// SpeechResponse.Audio; a fileData {mimeType, fileUri} part (the reference's Part for a URI, which a
// delivery of URI is read as: not documented beyond the delivery enum) into Audio.URL. Not documented: an
// answer of several audio parts (a decode error). The format is read from the inlineData's media type:
// audio/l16 (and its rate and channels parameters) is 16-bit signed little-endian PCM, as the guide states
// of AUDIO_L16 (unlike RFC 2586's big-endian L16); audio/wav a WAV file of the same samples;
// audio/basic and audio/mulaw G.711 mu-law; audio/alaw G.711 A-law (the guide's table); audio/mpeg and
// audio/ogg, the registered types of the reference's AUDIO_MP3 and AUDIO_OGG_OPUS (not shown on a page),
// an MP3 stream and an Ogg container. What the media type leaves open is filled from the asked format
// (StreamContext.Request) through the table; nothing else is assumed (the default format is the model's:
// WAV for unary requests on the 3.8 models, raw L16 for gemini-3.1-flash-tts-preview, per the guide).
//
// A stream's chunks are GenerateContentResponse objects carrying the audio as it is made. The decoder's
// start event takes its format from the first chunk's inlineData.mimeType, filled from the asked format,
// and its model from modelVersion; each inlineData part is an audio event (base64 decoded into a buffer
// reused across chunks); usageMetadata, the last one reported, goes in the end event, which comes at the
// end of input after a chunk with a finishReason (the stream has no closing event): input that ends before
// one is truncated. An error chunk is an error event. Parts other than inlineData are not read.
//
// Usage is usageMetadata (gc.ReadUsage): promptTokenCount input, candidatesTokenCount output (by modality
// in candidatesTokensDetails: AUDIO), with Raw the object as it came.
//
// Not documented: a request id header (RequestIDHeader is empty).
package speech

import (
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Name is the catalog dialect name.
const Name = "google.speech"

// APIVersion is the API version the encoder puts in the path.
const APIVersion = "v1beta"

type codec struct{}

// Speech is the Gemini generateContent API read as speech synthesis (google.speech).
// DecodeUsage reads a usageMetadata object as the response and stream decoders do (gc.ReadUsage,
// wire.UsageDecoder); mode is what its serviceTier says.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) { return gc.ReadUsage(Name, raw) }

var Speech = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return "" }

// path is the request path for a model: v1beta/models/{model}:generateContent, or :streamGenerateContent
// (with ?alt=sse for server-sent events). A model naming its own collection (tunedModels/x) keeps it.
func path(model string, stream neutral.StreamFraming) string {
	res := model
	if !strings.Contains(res, "/") {
		res = "models/" + res
	}
	switch stream {
	case neutral.FramingNone:
		return APIVersion + "/" + res + ":generateContent"
	case neutral.FramingJSONArray:
		return APIVersion + "/" + res + ":streamGenerateContent"
	}
	return APIVersion + "/" + res + ":streamGenerateContent?alt=sse"
}

// parsePath reads the model and the framing from a request path.
func parsePath(p string) (model string, stream neutral.StreamFraming) {
	model, method := gc.ParsePath(p)
	if method != "streamGenerateContent" {
		return model, neutral.FramingNone
	}
	if gc.Query(p, "alt") == "sse" {
		return model, neutral.FramingEvents
	}
	return model, neutral.FramingJSONArray
}

// ---------------------------------------------------------------- formats

// mediaTypes are the media types of inlineData in answers, each with the mimeType value whose description
// it is (the guide's table for WAV, L16, mu-law and A-law; the registered types for MP3 and Ogg Opus).
var mediaTypes = [...][2]string{
	{"audio/wav", "AUDIO_WAV"}, {"audio/x-wav", "AUDIO_WAV"}, {"audio/wave", "AUDIO_WAV"}, {"audio/vnd.wave", "AUDIO_WAV"},
	{"audio/l16", "AUDIO_L16"}, {"audio/basic", "AUDIO_MULAW"}, {"audio/mulaw", "AUDIO_MULAW"},
	{"audio/alaw", "AUDIO_ALAW"}, {"audio/mpeg", "AUDIO_MP3"}, {"audio/mp3", "AUDIO_MP3"}, {"audio/ogg", "AUDIO_OGG_OPUS"},
}

// mediaTypeOf is the media type written for a mimeType value.
var mediaTypeOf = map[string]string{"AUDIO_WAV": "audio/wav", "AUDIO_L16": "audio/l16", "AUDIO_MULAW": "audio/mulaw",
	"AUDIO_ALAW": "audio/alaw", "AUDIO_MP3": "audio/mpeg", "AUDIO_OGG_OPUS": "audio/ogg"}

// formatOfMediaType is what an inlineData media type says of its audio: the description of its mimeType
// value (an Ogg container only: the codec of audio/ogg is not stated by the type), with the rate and
// channels its parameters give; ok false for a type the table does not hold.
func formatOfMediaType(mt string) (neutral.AudioFormat, bool) {
	t, params, _ := strings.Cut(mt, ";")
	t = strings.ToLower(strings.TrimSpace(t))
	var f neutral.AudioFormat
	found := false
	for _, x := range mediaTypes {
		if x[0] == t {
			if x[1] == "AUDIO_OGG_OPUS" {
				f = neutral.AudioFormat{Container: "ogg"}
			} else {
				f, _ = wire.AudioFormatValueOf(x[1], gc.FormatTable())
				if f.PCM != nil {
					p := *f.PCM
					f.PCM = &p
				}
			}
			found = true
			break
		}
	}
	if !found {
		return neutral.AudioFormat{}, false
	}
	for params != "" {
		var kv string
		kv, params, _ = strings.Cut(params, ";")
		k, v, _ := strings.Cut(kv, "=")
		n, err := strconv.Atoi(strings.Trim(strings.TrimSpace(v), `"`))
		if err != nil || n <= 0 {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "rate":
			f.SampleRate = &n
		case "channels":
			f.Channels = &n
		}
	}
	return f, true
}

// mediaTypeFor is the inlineData media type of audio in a format: the type of the mimeType value whose
// description states exactly what the format states (its container, codec and samples), with the rate
// and channels for L16; "" where none does.
func mediaTypeFor(f neutral.AudioFormat) string {
	core := f
	core.SampleRate, core.Channels, core.Bitrate = nil, nil, nil
	if core.IsZero() {
		return ""
	}
	for _, v := range gc.FormatTable() {
		if wire.FitAudioFormat(core, v.Format) != wire.AudioFitExact || wire.FitAudioFormat(v.Format, core) != wire.AudioFitExact {
			continue
		}
		t := mediaTypeOf[v.Value]
		if v.Value == "AUDIO_L16" {
			if f.SampleRate != nil {
				t += ";rate=" + strconv.Itoa(*f.SampleRate)
			}
			if f.Channels != nil {
				t += ";channels=" + strconv.Itoa(*f.Channels)
			}
		}
		return t
	}
	return ""
}

// unstated are the parts of a format (sample_rate, channels, bitrate) a media type does not carry: what
// writing the audio under it loses.
func unstated(f neutral.AudioFormat, mt string) []string {
	g, _ := formatOfMediaType(mt)
	var out []string
	if f.SampleRate != nil && g.SampleRate == nil {
		out = append(out, "sample_rate")
	}
	if f.Channels != nil && g.Channels == nil {
		out = append(out, "channels")
	}
	if f.Bitrate != nil && g.Bitrate == nil {
		out = append(out, "bitrate")
	}
	return out
}

// pickValue is the mimeType value a request's output format asks for, among the model's entries (else the
// dialect's table): its rate and bitrate aside, which have fields of their own.
func pickValue(out neutral.AudioFormat, m *catalog.Model) (wire.AudioFormatValue, wire.AudioFit, bool) {
	core := out
	core.SampleRate, core.Bitrate = nil, nil
	if core.IsZero() {
		return wire.AudioFormatValue{}, wire.AudioFitNone, false
	}
	return wire.PickAudioFormat(core, wire.OutputAudioFormats(m, gc.FormatTable()))
}

// askedFormat is what the request fixes of the answer's format: the picked value's description with the
// asked sample rate and bitrate; zero where it asks for none.
func askedFormat(ctx wire.StreamContext) neutral.AudioFormat {
	r, ok := ctx.Request.(*neutral.SpeechRequest)
	if !ok || r == nil {
		return neutral.AudioFormat{}
	}
	var f neutral.AudioFormat
	if v, fit, _ := pickValue(r.Output, ctx.Model); fit != wire.AudioFitNone {
		f = v.Format
	}
	f.SampleRate, f.Bitrate = r.Output.SampleRate, r.Output.Bitrate
	return f
}

// ---------------------------------------------------------------- defaults

// FieldPaths are the request fields whose defaults the catalog states for the dialect (by the names its
// request_field_defaults give them): response_format (responseFormat.audio.mimeType) as the format it
// describes, and sample_rate (responseFormat.audio.sampleRate).
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "response_format", Format: true, Value: wire.OutputFormatValue(func(v string) (neutral.AudioFormat, bool) {
		return wire.AudioFormatValueOf(v, gc.FormatTable())
	})},
	{Path: "output.sample_rate", Field: "sample_rate", Format: true, Value: intValue},
}

// intValue reads a positive integer given as a JSON number or a string of digits.
func intValue(v any, _ *catalog.Model) (any, bool) {
	switch x := v.(type) {
	case float64:
		if n := int(x); float64(n) == x && n > 0 {
			return n, true
		}
	case string:
		if n, err := strconv.Atoi(x); err == nil && n > 0 {
			return n, true
		}
	}
	return nil, false
}

// ---------------------------------------------------------------- checks

// takes are the request fields the dialect has a member for, or checks apart (ssml, stream).
var takes = []string{"model", "text", "ssml", "turns", "voice", "voices", "instructions", "language", "output", "seed", "deliver",
	"stream", "extra"}

// CheckRequest states the dialect's rules: a model; a text or turns (not both), each turn with its text;
// Instructions only with a text; a voice or voices (not both), each by id; a format a mimeType value
// describes; the events or json_array framing; what the request has no member for is unrepresentable.
// With d.Check, also what the catalog says (wire.CheckSpeech).
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "generateContent names the model in the path"})
	}
	switch {
	case r.Text == "" && len(r.Turns) == 0:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text", Message: "the text to speak is required"})
	case r.Text != "" && len(r.Turns) > 0:
		d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "turns",
			Message: "the input is a text or a list of turns, not both", Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, "turns")}})
	}
	for i := range r.Turns {
		if r.Turns[i].Text == "" {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "turns[" + strconv.Itoa(i) + "].text",
				Message: "a turn is a part with its text"})
		}
	}
	if r.Instructions != "" && len(r.Turns) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "instructions", wire.ImpactChangesGenerationControl,
			"a dialogue's delivery is each turn's style (speechMetadata.style); the request has no instructions for all of them"))
	}
	if r.SSML {
		d.Add(wire.Unrep("field_unrepresentable", "ssml", wire.ImpactChangesRepresentation, "generateContent reads the text as a verbatim transcript; SSML is not documented"))
	}
	if r.Voice != nil && len(r.Voices) > 0 {
		d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "voices",
			Message: "multiSpeakerVoiceConfig is mutually exclusive with voiceConfig", Actions: []wire.Action{wire.Remove(wire.ImpactChangesGenerationControl, "voices")}})
	}
	if v := r.Voice; v != nil {
		switch {
		case v.Reference != nil || len(v.Mix) > 0:
			d.Add(wire.VoiceUnrepresentable("voice", true, "generateContent names a voice by its name or id; it takes no recording or mix of voices"))
		case v.Ref != nil && v.Ref.ID == "":
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "voice.ref.id", Message: "a voice by id names it"})
		}
	}
	for i := range r.Voices {
		v := &r.Voices[i].Voice
		p := "voices[" + strconv.Itoa(i) + "]"
		switch {
		case v.Reference != nil || len(v.Mix) > 0:
			d.Add(wire.VoiceUnrepresentable(p+".voice", false, "a speaker's voice is a voice by its name or id"))
		case v.Ref == nil || v.Ref.ID == "":
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: p + ".voice",
				Message: "a speaker's voiceConfig names its voice"})
		}
		if r.Voices[i].Speaker == "" {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: p + ".speaker",
				Message: "a speakerVoiceConfig names its speaker"})
		}
	}
	checkOutput(r, opt, d)
	if r.Stream == neutral.FramingRaw {
		a := wire.Set("set", wire.ImpactChangesRepresentation, "stream", neutral.FramingEvents)
		a.Reason = "server-sent events of chunks carrying the audio; a gateway can reframe them into raw audio"
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: "streamGenerateContent answers in events (server-sent events or a JSON array), never raw audio", Actions: []wire.Action{a}})
	}
	wire.UnsentFields(d, "generateContent", r, takes)
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// checkOutput checks the output format: a mimeType value describes it, and every part it states is that
// value's or has a field of its own.
func checkOutput(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	f := r.Output
	if f.IsZero() {
		return
	}
	v, fit, ambiguous := pickValue(f, opt.Model)
	core := f
	core.SampleRate, core.Bitrate = nil, nil
	switch {
	case core.IsZero():
	case fit == wire.AudioFitNone:
		if f.Channels != nil && core == (neutral.AudioFormat{Channels: f.Channels}) {
			d.Add(wire.OutputFormatUnrepresentable("output.channels", "generateContent states no channel count of its audio"))
		} else {
			d.Add(wire.OutputFormatUnrepresentable("output", "no responseFormat.audio.mimeType is the format asked for"))
		}
		return
	case fit == wire.AudioFitPartial:
		d.Note("output_format_partial", "output", "mimeType %s is sent: its description leaves open a part of the format asked for", v.Value)
	case ambiguous:
		d.Note("output_format_ambiguous", "output", "mimeType %s is sent, the first of the values the format asked for fits", v.Value)
	}
	if opt.Model != nil {
		for _, x := range wire.CatalogAudioFormatsOutside(opt.Model, gc.FormatTable()) {
			d.Note("catalog_format_unknown", "output", "%s's catalog entry lists the format value %q, which generateContent does not define: it is never sent", opt.Model.ID, x)
		}
	}
}

var (
	_ wire.SpeechCodec   = codec{}
	_ wire.SpeechStreams = codec{}
	_ wire.Framings      = codec{}
	_ wire.Patcher       = codec{}
	_ wire.FieldPaths    = codec{}
	_ wire.StrictDecoder = codec{}
	_ wire.AudioBodies   = codec{}
)
