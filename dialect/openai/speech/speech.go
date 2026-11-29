// Package speech is the codec of the OpenAI speech API, openai.audio_speech: POST audio/speech relative
// to https://api.openai.com/v1, a JSON request answered with the audio's bytes, whole or streamed as they
// are made (stream_format audio), with the variations OpenRouter's speech endpoint states for the same
// wire. Sources, read 2026-11-20:
//
//   - https://developers.openai.com/api/reference/resources/audio/subresources/speech/methods/create
//     (fields: model, input ≤4096 characters, voice as a built-in name or {"id"} of a custom voice,
//     instructions, response_format mp3|opus|aac|flac|wav|pcm, default mp3, speed 0.25–4.0, default 1,
//     stream_format sse|audio, default audio; the answer is the file, application/octet-stream);
//   - https://developers.openai.com/api/docs/guides/text-to-speech (what the formats are: pcm is raw 24 kHz
//     16-bit signed little-endian samples without a header, WAV uncompressed; the audio streams with
//     chunked transfer encoding);
//   - https://openrouter.ai/openapi.json, POST /audio/speech (input as a text or a list of turns, each
//     {text, voice?, instructions?}; input_references for stateless voice cloning; voice a string;
//     response_format mp3|pcm, default pcm; provider, session_id, trace and user; no stream_format; the
//     answer audio/mpeg for mp3, audio/pcm for 16-bit little-endian pcm).
//
// What the request carries: Text as input, or Turns as OpenRouter's list of turns: a turn's voice is the
// Ref of the Voices entry its Speaker names (a turn has no speaker member: decoding names a turn's speaker
// by its voice, and CheckRequest reports a speaker named otherwise, or sharing its voice with another, with
// the action naming it by its voice), a turn's instructions are its Style. Voice is the voice (a preset by name, a Custom voice as {"id"}), or a
// Reference recording written as OpenRouter's input_references (one input_audio part, with its transcript
// ReferenceText as a text part; its format word in Voice.Extra); input_references of any other shape, or
// given with a voice, stay in Extra as they came. Output is response_format through the dialect's table
// below (a catalog model's audio.output_formats entries first); a response_format the table does not hold
// stays in Extra. Members the codec does not know (provider, session_id, trace) stay in Extra.
//
// Formats (the reference's enum, described by the guide): mp3 an MP3 file; opus and aac by codec only (the
// page states no container); flac FLAC; wav an uncompressed (PCM) WAV file, its sample layout unstated;
// pcm headerless 24 kHz signed 16-bit little-endian samples (the channel count is not stated). OpenRouter's
// audio/pcm Content-Type is read as headerless signed 16-bit little-endian samples, as its spec says.
//
// Streams: the raw framing only. stream_format sse: event shapes not documented on a readable official
// page; needs a live sample. The codec writes and reads only the raw framing (wire.Framings lists raw);
// CheckRequest refuses a request asking for events (stream_unsupported, with set to raw), and a decoder
// given an events stream fails. A raw stream's start event states what the response's Content-Type says,
// then the asked response_format's description (the catalog model's entry, else the table); an omitted
// response_format fixes nothing (its default differs by endpoint: mp3 on OpenAI, pcm on OpenRouter).
//
// Not documented: a request id header for this endpoint beyond the API reference's x-request-id (the one
// the OpenAI codecs read), the response's Content-Type per format on OpenAI, usage of a speech answer
// (none is in the body).
package speech

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/openai/internal/audiowire"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/rawbytes"
	"github.com/Bowl42/modelwire/internal/speechwire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Name is the catalog dialect name.
const Name = "openai.audio_speech"

// Path is the request path, relative to https://api.openai.com/v1.
const Path = "audio/speech"

// Speech is the OpenAI speech API (openai.audio_speech).
var Speech = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

// the codec's contracts, checked
var (
	_ wire.SpeechCodec   = codec{}
	_ wire.SpeechStreams = codec{}
	_ wire.Patcher       = codec{}
	_ wire.Framings      = codec{}
	_ wire.FieldPaths    = codec{}
	_ wire.AudioBodies   = codec{}
)

func ptr[T any](v T) *T { return &v }

// Formats are the response_format values and what each is, in the reference's order.
var Formats = []wire.AudioFormatValue{
	{Value: "mp3", Format: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}},
	{Value: "opus", Format: neutral.AudioFormat{Codec: "opus"}},
	{Value: "aac", Format: neutral.AudioFormat{Codec: "aac"}},
	{Value: "flac", Format: neutral.AudioFormat{Container: "flac", Codec: "flac"}},
	{Value: "wav", Format: neutral.AudioFormat{Container: "wav", Codec: "pcm"}},
	{Value: "pcm", Format: neutral.AudioFormat{Container: "none", Codec: "pcm",
		PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}, SampleRate: ptr(24000)}},
}

// DefaultFormat is the response_format OpenAI's reference gives as the default.
const DefaultFormat = "mp3"

// FormatOf is what a response_format value is by the dialect's table; ok false for a value it does not
// hold.
func FormatOf(v string) (neutral.AudioFormat, bool) { return wire.AudioFormatValueOf(v, Formats) }

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return "x-request-id" }

// FieldPaths are the request fields whose defaults the reference states: response_format as the format
// it describes, and speed.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "response_format", Format: true, Value: wire.OutputFormatValue(FormatOf)},
	{Path: "speed", Field: "speed"},
}

// ---------------------------------------------------------------- requests

// takes are the request fields the dialect has a member for; the others are unrepresentable (deliver is
// checked apart: a whole answer is the data asked for).
var takes = []string{"model", "text", "turns", "voice", "voices", "instructions", "speed", "output", "stream", "user", "extra"}

// CheckRequest states the dialect's rules: a text or turns (not both), a voice unless the request is a
// list of turns, the voice a preset or custom id or one reference recording, turns whose speakers name a
// voice by id, a format a response_format describes, the raw framing only; what the request has no
// member for is unrepresentable. With d.Check, also what the catalog says (wire.CheckSpeech).
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	switch {
	case r.Text == "" && len(r.Turns) == 0:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text", Message: "the input text is required"})
	case r.Text != "" && len(r.Turns) > 0:
		d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "turns",
			Message: "input is a text or a list of turns, not both", Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, "turns")}})
	}
	checkTurns(r, d)
	switch v := r.Voice; {
	case v == nil:
		if len(r.Turns) == 0 {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "voice", Message: "a voice is required"})
		}
	case len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable("voice.mix", len(r.Turns) > 0, "the dialect has no voice mix"))
	case v.Ref != nil && v.Reference != nil:
		d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "voice",
			Message: "a voice is a voice by id or a reference recording, not both"})
	case v.Ref != nil:
		if v.Ref.ID == "" {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "voice.ref.id", Message: "a voice by id names it"})
		}
	case v.Reference != nil:
		m := v.Reference
		if m.Data == nil && m.URL == "" {
			d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "voice.reference",
				Message: "a reference recording goes inline or by URL (input_references)"})
		}
		wire.UnsentMedia(d, func() string { return "voice.reference" }, "a reference recording", m, "data", "url", "mime_type")
	default:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "voice", Message: "a voice is required"})
	}
	if !r.Output.IsZero() {
		vals := wire.OutputAudioFormats(opt.Model, Formats)
		switch v, fit, ambiguous := wire.PickAudioFormat(r.Output, vals); {
		case fit == wire.AudioFitNone:
			d.Add(wire.OutputFormatUnrepresentable("output", "no response_format is the format asked for"))
		case fit == wire.AudioFitPartial:
			d.Note("output_format_partial", "output", "response_format %s may be the format asked for (it leaves a part of it unstated)", v.Value)
		case ambiguous:
			d.Note("output_format_ambiguous", "output", "several response_format values are the format asked for; %s is sent", v.Value)
		}
	}
	if opt.Model != nil {
		for _, v := range wire.CatalogAudioFormatsOutside(opt.Model, Formats) {
			d.Note("catalog_format_unknown", "output", "%s's catalog entry lists the format value %q, which the speech API does not define: it is never sent", opt.Model.ID, v)
		}
	}
	if r.Stream != neutral.FramingNone && r.Stream != neutral.FramingRaw {
		a := wire.Set("set", wire.ImpactChangesRepresentation, "stream", neutral.FramingRaw)
		a.Reason = "the audio as it is made; a gateway can reframe it into the caller's events"
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: "the codec streams raw audio only: the speech API's sse events are not documented", Actions: []wire.Action{a}})
	}
	switch r.Deliver {
	case neutral.DeliverURL:
		d.Add(wire.Unrep("field_unrepresentable", "deliver", wire.ImpactRemovesSetting, "the speech API answers with the audio itself, never a URL"))
	case neutral.DeliverData:
		wire.AsAsked(d, "deliver", "the speech API answers with the audio itself")
	}
	wire.UnsentFields(d, "the speech API", r, takes, "deliver")
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// checkTurns checks a list of turns: each speaker names a voice by id in Voices, and every Voices entry
// is a turn's.
func checkTurns(r *neutral.SpeechRequest, d *wire.Diagnosis) {
	if len(r.Voices) > 0 && len(r.Turns) == 0 {
		d.Add(wire.Unrep("field_unrepresentable", "voices", wire.ImpactRemovesSetting, "voices name the voices of turns; the request has none"))
		return
	}
	for i := range r.Turns {
		t := &r.Turns[i]
		if t.Text == "" {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "turns[" + strconv.Itoa(i) + "].text",
				Message: "a turn has a text"})
		}
		if t.Speaker != "" && voiceOf(r, t.Speaker) < 0 {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "turns[" + strconv.Itoa(i) + "].speaker",
				Message: "a turn's voice is its speaker's entry in voices; " + strconv.Quote(t.Speaker) + " has none"})
		}
	}
	for i := range r.Voices {
		v := &r.Voices[i]
		p := "voices[" + strconv.Itoa(i) + "]"
		if v.Voice.Ref == nil || v.Voice.Reference != nil || len(v.Voice.Mix) > 0 || v.Voice.Ref.Custom {
			d.Add(wire.VoiceUnrepresentable(p+".voice", false, "a turn's voice is a voice name"))
			continue
		}
		used := false
		for j := range r.Turns {
			used = used || r.Turns[j].Speaker == v.Speaker
		}
		if !used {
			d.Add(wire.Unrep("field_unrepresentable", p, wire.ImpactRemovesSetting, "no turn is spoken by %q", v.Speaker))
			continue
		}
		speakerByVoice(r, i, d)
	}
}

// speakerByVoice reports a speaker the wire cannot name: a turn carries its voice, not its speaker, so a
// speaker reads back as the voice it speaks in, and speakers sharing a voice read back as one. The action
// names the speaker by its voice (the first of the speakers of a voice keeps the Voices entry, the others'
// entries go), which is what the wire says.
func speakerByVoice(r *neutral.SpeechRequest, i int, d *wire.Diagnosis) {
	v := &r.Voices[i]
	id := v.Voice.Ref.ID
	first := i
	for k := 0; k < i; k++ {
		if o := r.Voices[k].Voice.Ref; o != nil && o.ID == id && r.Voices[k].Voice.Reference == nil && len(r.Voices[k].Voice.Mix) == 0 && !o.Custom {
			first = k
			break
		}
	}
	if v.Speaker == id && first == i {
		return
	}
	p := "voices[" + strconv.Itoa(i) + "]"
	var edits []wire.Edit
	after, _ := json.Marshal(id)
	if first == i {
		edits = append(edits, wire.Edit{Path: p + ".speaker", Op: wire.OpSet, After: after})
	} else {
		edits = append(edits, wire.Edit{Path: p, Op: wire.OpRemove})
	}
	if v.Speaker != id {
		for j := range r.Turns {
			if r.Turns[j].Speaker == v.Speaker {
				edits = append(edits, wire.Edit{Path: "turns[" + strconv.Itoa(j) + "].speaker", Op: wire.OpSet, After: after})
			}
		}
	}
	msg := fmt.Sprintf("a turn names its voice, not its speaker: %q reads back as %q", v.Speaker, id)
	if first != i {
		msg = fmt.Sprintf("a turn names its voice, not its speaker: %q reads back as %q, the speaker of voices[%d] too", v.Speaker, id, first)
	}
	d.Add(wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: p + ".speaker", Message: msg,
		Actions: []wire.Action{{Key: "speaker_as_voice", Impact: wire.ImpactChangesRepresentation, Edits: edits,
			Reason: "the speaker is named by the voice it speaks in, as the wire names it"}}})
}

// voiceOf is the index of the Voices entry of a speaker, -1 where there is none.
func voiceOf(r *neutral.SpeechRequest, speaker string) int {
	for i := range r.Voices {
		if r.Voices[i].Speaker == speaker {
			return i
		}
	}
	return -1
}

// formatValue is the response_format the request asks for: the value whose description fits Output (the
// catalog model's entries first), else a value kept in Extra; "" where it names none.
func formatValue(r *neutral.SpeechRequest, m *catalog.Model) string {
	if !r.Output.IsZero() {
		if v, fit, _ := wire.PickAudioFormat(r.Output, wire.OutputAudioFormats(m, Formats)); fit != wire.AudioFitNone {
			return v.Value
		}
		return ""
	}
	var s string
	if raw, ok := r.Extra.Of(Name)["response_format"]; ok && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// EncodeRequest writes the request: model, input, voice, input_references, instructions, response_format,
// speed, stream_format (audio for a raw stream), user, then the dialect's Extra in name order.
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	var lazy audiowire.Lazy
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	if len(r.Turns) > 0 {
		turns := make([]json.RawMessage, len(r.Turns))
		for i := range r.Turns {
			t := &r.Turns[i]
			var tb wirejson.Builder
			tb.Set("text", t.Text)
			if t.Speaker != "" {
				k := voiceOf(r, t.Speaker)
				if k < 0 || r.Voices[k].Voice.Ref == nil {
					return nil, fmt.Errorf("%s: turns[%d]: speaker %q has no voice", Name, i, t.Speaker)
				}
				tb.Set("voice", r.Voices[k].Voice.Ref.ID)
			}
			if t.Style != "" {
				tb.Set("instructions", t.Style)
			}
			tb.Merge(mediawire.Wire(t.Extra, Name))
			turns[i] = tb.Bytes()
		}
		b.Set("input", turns)
	} else {
		b.Set("input", r.Text)
	}
	if v := r.Voice; v != nil {
		switch {
		case v.Ref != nil && v.Ref.Custom:
			b.Set("voice", map[string]string{"id": v.Ref.ID})
		case v.Ref != nil:
			b.Set("voice", v.Ref.ID)
		case v.Reference != nil:
			b.Set("input_references", references(v, &lazy))
		}
	}
	if r.Instructions != "" {
		b.Set("instructions", r.Instructions)
	}
	if f := formatValue(r, opt.Model); f != "" {
		b.Set("response_format", f)
	}
	if r.Speed != nil {
		b.Set("speed", *r.Speed)
	}
	if r.Stream == neutral.FramingRaw {
		b.Set("stream_format", "audio")
	}
	if r.User != "" {
		b.Set("user", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	body, err := lazy.Body(b.Bytes())
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body}, nil
}

// references writes a reference recording as input_references: its input_audio part (data as a data: URL
// where the media has a type, else bare base64, written lazily; or url; with the format word kept in
// Voice.Extra), and its transcript as a text part, after it unless decoded before it.
func references(v *neutral.Voice, lazy *audiowire.Lazy) json.RawMessage {
	m := v.Reference
	var ia wirejson.Builder
	switch {
	case m.Data != nil && m.MIMEType != "":
		ia.Set("data", lazy.Media("data:"+m.MIMEType+";base64,", m.Data))
	case m.Data != nil:
		ia.Set("data", lazy.Media("", m.Data))
	default:
		ia.Set("url", m.URL)
	}
	x := v.Extra.Of(Name)
	if f, ok := x["format"]; ok {
		ia.Set("format", f)
	}
	audio := json.RawMessage(`{"type":"input_audio","input_audio":` + string(ia.Bytes()) + `}`)
	if v.ReferenceText == "" {
		return json.RawMessage("[" + string(audio) + "]")
	}
	text := json.RawMessage(`{"type":"text","text":` + string(mediawire.JSON(v.ReferenceText)) + `}`)
	if mediawire.Mark(v.Extra, Name, "text_first") == "true" {
		return json.RawMessage("[" + string(text) + "," + string(audio) + "]")
	}
	return json.RawMessage("[" + string(audio) + "," + string(text) + "]")
}

// DecodeRequest reads a request strictly (a member named twice is an error). Without stream_format the
// answer is whole; stream_format audio streams it raw, sse as events.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	o, err := audiowire.Parse(Name+" request", w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.SpeechRequest{Model: o.String("model"), Instructions: o.String("instructions"), User: o.String("user")}
	if raw, ok := o.TakeRaw("input"); ok {
		if err := decodeInput(raw, r); err != nil {
			return nil, fmt.Errorf("%s request: input: %w", Name, err)
		}
	}
	if raw, ok := o.TakeRaw("voice"); ok && !jsonscan.IsNull(raw) {
		ref, err := decodeVoice(raw)
		if err != nil {
			return nil, fmt.Errorf("%s request: voice: %w", Name, err)
		}
		r.Voice = &neutral.Voice{Ref: ref}
	}
	if raw, ok := o["input_references"]; ok && r.Voice == nil {
		if v, ok := decodeReferences(raw); ok {
			delete(o, "input_references")
			r.Voice = v
		}
	}
	if raw, ok := o["response_format"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("%s request: response_format: %w", Name, err)
		}
		if f, ok := FormatOf(s); ok {
			r.Output = f
			delete(o, "response_format")
		}
	}
	var speed float64
	if ok, err := o.Take("speed", &speed); err != nil {
		return nil, fmt.Errorf("%s request: speed: %w", Name, err)
	} else if ok {
		r.Speed = &speed
	}
	switch s := o.String("stream_format"); s {
	case "":
	case "audio":
		r.Stream = neutral.FramingRaw
	case "sse":
		r.Stream = neutral.FramingEvents
	default:
		return nil, fmt.Errorf("%s request: stream_format %q", Name, s)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// decodeInput reads input: a text, or OpenRouter's list of turns.
func decodeInput(raw json.RawMessage, r *neutral.SpeechRequest) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		return json.Unmarshal(raw, &r.Text)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	for i, it := range items {
		o, err := audiowire.Parse("turn", it)
		if err != nil {
			return fmt.Errorf("[%d]: %w", i, err)
		}
		t := neutral.SpeechTurn{}
		if ok, err := o.Take("text", &t.Text); err != nil || !ok {
			return fmt.Errorf("[%d]: a turn without a text", i)
		}
		if _, err := o.Take("instructions", &t.Style); err != nil {
			return fmt.Errorf("[%d]: instructions: %w", i, err)
		}
		var voice string
		if ok, err := o.Take("voice", &voice); err != nil {
			return fmt.Errorf("[%d]: voice: %w", i, err)
		} else if ok {
			t.Speaker = voice
			if voiceOf(r, voice) < 0 {
				r.Voices = append(r.Voices, neutral.SpeakerVoice{Speaker: voice, Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: voice, Origin: Name}}})
			}
		}
		mediawire.Keep(&t.Extra, Name, o.Rest())
		r.Turns = append(r.Turns, t)
	}
	return nil
}

// decodeVoice reads a voice: a name, or {"id"} of a custom voice.
func decodeVoice(raw json.RawMessage) (*neutral.VoiceRef, error) {
	raw = bytes.TrimSpace(raw)
	ref := &neutral.VoiceRef{Origin: Name}
	if len(raw) > 0 && raw[0] == '"' {
		return ref, json.Unmarshal(raw, &ref.ID)
	}
	o, err := audiowire.Parse("voice", raw)
	if err != nil {
		return nil, err
	}
	if ok, err := o.Take("id", &ref.ID); err != nil || !ok {
		return nil, fmt.Errorf("a voice object without an id")
	}
	if len(o) > 0 {
		return nil, fmt.Errorf("a voice object with members other than id")
	}
	ref.Custom = true
	return ref, nil
}

// decodeReferences reads input_references of one input_audio part (data or url, and a format word) and at
// most one text part as a reference recording; false for any other shape (kept in Extra as it came).
func decodeReferences(raw json.RawMessage) (*neutral.Voice, bool) {
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 || len(parts) > 2 {
		return nil, false
	}
	v := &neutral.Voice{}
	textFirst, haveText := false, false
	for _, p := range parts {
		o, err := audiowire.Parse("part", p)
		if err != nil {
			return nil, false
		}
		switch o.String("type") {
		case "input_audio":
			if v.Reference != nil {
				return nil, false
			}
			ia, err := audiowire.Parse("input_audio", o["input_audio"])
			if err != nil || len(o) != 1 {
				return nil, false
			}
			m := &neutral.Media{}
			if raw, ok := ia["data"]; ok {
				var s string
				if json.Unmarshal(raw, &s) != nil {
					return nil, false
				}
				if strings.HasPrefix(s, "data:") {
					if *m = dataurl.Parse(s); m.Data == nil {
						return nil, false
					}
				} else if m.Data, err = base64.StdEncoding.DecodeString(s); err != nil {
					return nil, false
				}
				delete(ia, "data")
			} else if raw, ok := ia["url"]; ok {
				if json.Unmarshal(raw, &m.URL) != nil {
					return nil, false
				}
				delete(ia, "url")
			} else {
				return nil, false
			}
			if f, ok := ia["format"]; ok {
				v.Extra.Set(Name, "format", f)
				delete(ia, "format")
			}
			if len(ia) > 0 {
				return nil, false
			}
			v.Reference = m
		case "text":
			if haveText || len(o) != 1 {
				return nil, false
			}
			if ok, err := o.Take("text", &v.ReferenceText); err != nil || !ok {
				return nil, false
			}
			haveText, textFirst = true, v.Reference == nil
		default:
			return nil, false
		}
	}
	if v.Reference == nil {
		return nil, false
	}
	if textFirst {
		mediawire.SetMark(&v.Extra, Name, "text_first", "true")
	}
	return v, true
}

// Peek reads the model and stream_format (the framing it asks for); either named twice is an error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var p wire.Peek
	var model, stream bool
	it := jsonscan.Open(w.Body)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		switch {
		case m.Is("model"):
			if model {
				return p, fmt.Errorf("%s request: model named twice", Name)
			}
			model = true
			p.Model, _ = jsonscan.String(w.Body[m.Start:m.End])
		case m.Is("stream_format"):
			if stream {
				return p, fmt.Errorf("%s request: stream_format named twice", Name)
			}
			stream = true
			switch s, _ := jsonscan.String(w.Body[m.Start:m.End]); s {
			case "audio":
				p.Stream, p.Framing = true, neutral.FramingRaw
			case "sse":
				p.Stream, p.Framing = true, neutral.FramingEvents
			}
		}
	}
	if err := it.Err(); err != nil {
		return p, fmt.Errorf("%s request: %w", Name, err)
	}
	return p, nil
}

// ---------------------------------------------------------------- responses

// headerFormat is what a response's Content-Type says of its audio: wire.AudioFormatOf, and audio/pcm as
// OpenRouter's spec describes it (headerless signed 16-bit little-endian samples).
func headerFormat(h http.Header) neutral.AudioFormat {
	if mt, _, err := mime.ParseMediaType(h.Get(wire.HeaderContentType)); err == nil && mt == "audio/pcm" {
		return neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}}
	}
	return wire.AudioFormatOf(h)
}

// askedFormat is what the response_format a request names is: the catalog model's entry for it where the
// model lists the value, else the dialect's table; false where the request names none (or one neither
// knows).
func askedFormat(r *neutral.SpeechRequest, m *catalog.Model) (neutral.AudioFormat, bool) {
	v := formatValue(r, m)
	if v == "" {
		return neutral.AudioFormat{}, false
	}
	if m != nil {
		if e, ok := m.Audio.OutputFormat(v); ok {
			return e.Describe(nil), true
		}
	}
	return FormatOf(v)
}

// formatIn is the audio's format in a stream or body context: the headers, then the asked format.
func formatIn(sc wire.StreamContext) neutral.AudioFormat {
	f := headerFormat(sc.Header)
	if r, ok := sc.Request.(*neutral.SpeechRequest); ok && r != nil {
		if asked, ok := askedFormat(r, sc.Model); ok {
			f = f.Fill(asked)
		}
	}
	return f
}

// EncodeResponse writes the audio as the body, typed by its format's registered media type, else
// application/octet-stream (as the reference types the answer); what the body cannot carry (usage,
// timings, a model) is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	ct := wire.AudioMediaType(r.Format)
	if ct == "" {
		ct = "application/octet-stream"
	}
	if r.Job != nil {
		return nil, fmt.Errorf("%s: the speech API answers with audio, not a job", Name)
	}
	if r.Audio.Data == nil && r.Audio.URL != "" {
		return nil, fmt.Errorf("%s: the speech API answers with the audio's bytes, not a URL", Name)
	}
	w := &wire.Response{Status: http.StatusOK, Headers: http.Header{wire.HeaderContentType: {ct}}, Body: r.Audio.Data}
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

// DecodeResponse reads a whole answer: the body is the audio, its format what the Content-Type says.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	r := &neutral.SpeechResponse{Format: headerFormat(w.Headers), Origin: Name}
	r.Audio = neutral.Media{MIMEType: wire.MediaType(w.Headers), Data: w.Body}
	return r, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return apierror.DecodeResponse(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}

// NewAudioBodyReader reads a whole answer as it arrives: the body is the audio, passed through.
func (codec) NewAudioBodyReader(r io.Reader, sc wire.StreamContext, _ wire.BodyLimits) wire.AudioBodyReader {
	return &bodyReader{r: r, sc: sc}
}

type bodyReader struct {
	r  io.Reader
	sc wire.StreamContext
}

func (b *bodyReader) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *bodyReader) Format() (neutral.AudioFormat, error) { return formatIn(b.sc), nil }

func (b *bodyReader) Response() (*neutral.SpeechResponse, error) {
	if _, err := io.Copy(io.Discard, b.r); err != nil {
		return nil, err
	}
	return &neutral.SpeechResponse{Audio: neutral.Media{MIMEType: wire.MediaType(b.sc.Header)}, Format: formatIn(b.sc), Origin: Name}, nil
}

// ---------------------------------------------------------------- streams

// ErrEventsUndocumented is what a decoder of a stream_format sse stream returns: its events are not
// documented on a readable official page.
var ErrEventsUndocumented = fmt.Errorf("%s: stream_format sse: event shapes not documented on a readable official page: %w", Name, errors.ErrUnsupported)

// Framings: the raw framing only.
func (codec) Framings() []neutral.StreamFraming { return []neutral.StreamFraming{neutral.FramingRaw} }

// StreamContentType is the registered media type of the raw audio; "" where none names it (DescribeStream
// then refuses the raw stream as output_format_unknown unless the caller names the type) and for events.
func (codec) StreamContentType(d wire.StreamDescriptor) string {
	if d.Resolved != neutral.FramingRaw || d.Format == nil {
		return ""
	}
	return wire.AudioMediaType(*d.Format)
}

// framing is the request's framing, else the one the Content-Type says.
func framing(sc wire.StreamContext) neutral.StreamFraming {
	if sc.Framing != neutral.FramingNone {
		return sc.Framing
	}
	return wire.FramingOf(sc.Header)
}

// NewEventDecoder reads a raw stream: the start event (the format the headers and the asked
// response_format state), an audio event per piece read, the end at the end of input. An events stream
// fails (ErrEventsUndocumented).
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.SpeechEvent] {
	if framing(sc) == neutral.FramingEvents {
		return failing{}
	}
	return &rawDecoder{r: rawbytes.NewReader(r, sc.Buffers()), start: formatIn(sc)}
}

type failing struct{}

func (failing) Next() (neutral.SpeechEvent, error) {
	return neutral.SpeechEvent{}, ErrEventsUndocumented
}
func (failing) Raw() wire.RawEvent { return wire.RawEvent{} }

// rawDecoder reads raw audio. A raw body has no terminal marker: its end is the end of input.
type rawDecoder struct {
	r       *rawbytes.Reader
	start   neutral.AudioFormat
	started bool
	ended   bool
	raw     wire.RawEvent
}

func (d *rawDecoder) Next() (neutral.SpeechEvent, error) {
	d.raw = wire.RawEvent{}
	if !d.started {
		d.started = true
		f := d.start
		return neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &f}, nil
	}
	if d.ended {
		return neutral.SpeechEvent{}, io.EOF
	}
	ev, err := d.r.Next()
	if err == io.EOF {
		d.ended = true
		return neutral.SpeechEvent{Type: neutral.SpeechEnd}, nil
	}
	if err != nil {
		return neutral.SpeechEvent{}, err
	}
	d.raw = ev
	return neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: ev.Data}, nil
}

func (d *rawDecoder) Raw() wire.RawEvent { return d.raw }

// Close gives up the reader's buffer.
func (d *rawDecoder) Close() { d.r.Close() }

// NewEventEncoder writes the audio bytes as they come; anything else a raw body cannot carry is a loss,
// refused before writing unless allowed.
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.SpeechEvent] {
	return &rawEncoder{w: w, opt: opt, d: d}
}

type rawEncoder struct {
	w   io.Writer
	opt wire.ResponseOptions
	d   wire.StreamDescriptor
}

func (e *rawEncoder) Write(ev neutral.SpeechEvent) error {
	if e.d.Resolved != neutral.FramingRaw {
		return fmt.Errorf("%s: the codec writes raw audio only, not %q", Name, e.d.Resolved)
	}
	switch ev.Type {
	case neutral.SpeechStart:
		return speechwire.CheckStart(e.d, &ev)
	case neutral.SpeechAudio:
		_, err := e.w.Write(ev.Audio)
		return err
	case neutral.SpeechTiming:
		return speechwire.Lose(e.opt, "speech_timing", "words", "raw audio carries no timings")
	case neutral.SpeechUsage:
		return speechwire.Lose(e.opt, "usage_field", "usage", "raw audio carries no usage")
	case neutral.SpeechEnd:
		if ev.Usage != nil || ev.Response != nil && ev.Response.Usage != nil {
			return speechwire.Lose(e.opt, "usage_field", "usage", "raw audio carries no usage")
		}
	case neutral.SpeechError:
		return speechwire.Lose(e.opt, "stream_error", "error", "raw audio carries no error")
	}
	return nil
}

func (e *rawEncoder) Close() error { return nil }

// ---------------------------------------------------------------- passthrough

// The passthrough of an answer: the raw audio pieces of a stream (each content, its bytes the media), or a
// whole body as it came. Nothing in the answer names a model or carries usage: a patch changes nothing,
// and usage members cannot be added.

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	if framing(sc) == neutral.FramingEvents {
		return failingReader{}
	}
	return rawbytes.NewReader(r, buf)
}

type failingReader struct{}

func (failingReader) Next() (wire.RawEvent, error) { return wire.RawEvent{}, ErrEventsUndocumented }

func (codec) NewRawWriter(w io.Writer) wire.Writer { return rawbytes.Writer{W: w} }

// ScanEvent: a raw piece is content, complete, and its bytes are the media.
func (codec) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	sc.Content, sc.Complete = true, true
	sc.Media, sc.MediaEncoding = wire.Span{Start: 0, End: len(ev.Data)}, "raw"
	return nil
}

var errNoUsage = fmt.Errorf("%s: the answer is audio: it has no usage object to add members to", Name)

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	if len(add) > 0 {
		return wire.Patched{}, errNoUsage
	}
	return wire.Patched{}, nil
}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	return body, nil
}

// ScanBody takes any body: the answer is raw audio, with no shape to tell it by.
func (codec) ScanBody([]byte) (wire.BodyScan, error) { return wire.BodyScan{}, nil }

func (codec) ReportsModel() bool                      { return false }
func (codec) BodyReasoning(body []byte) (bool, error) { return false, nil }
