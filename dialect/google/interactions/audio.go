package interactions

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Audio output (Request.OutputModalities, Request.Speech), from the create-interaction reference
// (ResponseFormat: AudioResponseFormat, ImageResponseFormat, TextResponseFormat; GenerationConfig's
// speech configuration) and the speech generation guide
// (https://aistudio.google.com/docs/speech-generation.md), checked 2026-11-20.
//
// The request has no modalities field: what the answer carries is said by response_format, one format
// or a list of them, one per modality: {"type": "text", ...}, {"type": "audio", ...}, {"type": "image",
// ...}. A list (or a single audio or image format, or a bare {"type": "text"}) is read as
// OutputModalities, the types in order; a single text format with a MIME type is Output alone, as
// before. A list of one format carries the private marker "@response_format_list" in Extra so it is
// written as a list again. In it:
//
//   - a text format is Output (at most one; a bare {"type": "text"} asks for text without one);
//   - an audio format is Speech.Format: mime_type (audio/mp3 mp3; audio/ogg_opus ogg_opus; audio/l16
//     headerless 16-bit signed little-endian PCM, pcm_s16le; audio/wav a WAV file of 16-bit signed
//     little-endian PCM, wav_s16le; audio/alaw and audio/mulaw G.711), sample_rate (Hz) and bit_rate
//     (bits per second); its other members (delivery) are kept in Speech.Extra as "response_format";
//   - an image format is kept whole in Extra as "response_format", as an image format alone was before.
//
// A list holding anything else (a video format, two formats of one modality) is kept whole in Extra.
//
// The voice is set in generation_config.speech_config, which the guide's examples use (the reference
// names it structured_speech_config, read too and written back under that name: the private marker
// "@structured" in Speech.Extra): a list of one {voice, language, speaker} is Voice (a stored voice's id,
// voice_..., or a replication key, voicekey_..., read as custom), its other members kept in Voice.Extra;
// another shape (several speakers) is kept whole in Speech.Extra as "speech_config".

// formatTable is AudioResponseFormat.mime_type's documented values, in the reference's order.
var formatTable = sync.OnceValue(func() []wire.AudioFormatValue {
	return wire.RegistryAudioFormats([2]string{"audio/mp3", "mp3"}, [2]string{"audio/ogg_opus", "ogg_opus"},
		[2]string{"audio/l16", "pcm_s16le"}, [2]string{"audio/wav", "wav_s16le"}, [2]string{"audio/alaw", "g711_alaw"},
		[2]string{"audio/mulaw", "g711_ulaw"})
})

const (
	listMarker       = "@response_format_list"
	structuredMarker = "@structured"
)

func audioRules() wire.ChatAudio {
	return wire.ChatAudio{Title: "Interactions", Modalities: []string{"text", "audio", "image"}, Speech: true,
		Formats: formatTable(), SampleRate: true, Bitrate: true}
}

// checkAudio reports what the request's audio output cannot be on this API, beyond CheckChatAudio's
// rules: a format or an output format without the response format of its modality.
func checkAudio(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.CheckChatAudio(audioRules(), r, opt, d, Name, opt.Dialect)
	if s := r.Speech; s != nil && !s.Format.IsZero() && !has(r.OutputModalities, "audio") {
		d.Add(wire.Unrep("field_unrepresentable", "speech.format", wire.ImpactChangesOutputFormat,
			"the Interactions API states an audio format only in an audio response format, which asks for audio"))
	}
	if s := r.Speech; s != nil && s.Extra.Of(Name)["response_format"] != nil && !has(r.OutputModalities, "audio") {
		p := "speech.extra[" + Name + "][response_format]"
		d.Add(wire.Unrep("field_unrepresentable", p, wire.ImpactChangesOutputFormat,
			"the audio response format's settings go in an audio response format, which asks for audio"))
	}
	if r.Output != nil && r.OutputModalities != nil && !has(r.OutputModalities, "text") {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactChangesGenerationControl,
			"the Interactions API states a text format only in a text response format, which asks for text"))
	}
}

func has(l []string, x string) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}

// responseFormat renders response_format: the output modalities' formats, or the text format alone
// (nil: none).
func responseFormat(r *neutral.Request, m *catalog.Model, extra map[string]json.RawMessage) any {
	if r.OutputModalities == nil {
		if r.Output == nil {
			return nil
		}
		return textFormat(r.Output)
	}
	var items []any
	for _, x := range r.OutputModalities {
		switch x {
		case "text":
			if r.Output != nil {
				items = append(items, textFormat(r.Output))
			} else {
				items = append(items, map[string]string{"type": "text"})
			}
		case "audio":
			items = append(items, audioFormat(r.Speech, m))
		case "image":
			if kept, ok := extra["response_format"]; ok && typeOf(kept) == "image" {
				items = append(items, kept)
			} else {
				items = append(items, map[string]string{"type": "image"})
			}
		}
	}
	if _, list := extra[listMarker]; len(items) == 1 && !list {
		return items[0]
	}
	return items
}

// textFormat renders a text output format.
func textFormat(o *neutral.OutputFormat) any {
	switch o.Type {
	case "json_schema":
		f := map[string]any{"type": "text", "mime_type": "application/json"}
		if len(o.Schema) > 0 {
			f["schema"] = o.Schema
		}
		return f
	case "json":
		return map[string]any{"type": "text", "mime_type": "application/json"}
	case "text":
		return map[string]any{"type": "text", "mime_type": "text/plain"}
	}
	return map[string]string{"type": "text"}
}

// audioFormat renders an audio response format from the speech settings.
func audioFormat(s *neutral.ChatSpeech, m *catalog.Model) json.RawMessage {
	var b wirejson.Builder
	b.Set("type", "audio")
	if s != nil {
		f := s.Format
		if v := audioRules().SeparateParts(f); !v.IsZero() {
			if got, fit, _ := wire.PickAudioFormat(v, wire.OutputAudioFormats(m, formatTable())); fit != wire.AudioFitNone {
				b.Set("mime_type", got.Value)
			}
		}
		if f.SampleRate != nil {
			b.Set("sample_rate", *f.SampleRate)
		}
		if f.Bitrate != nil {
			b.Set("bit_rate", *f.Bitrate)
		}
		if kept, err := wirejson.Parse(s.Extra.Of(Name)["response_format"]); err == nil {
			b.Merge(kept)
		}
	}
	return b.Bytes()
}

// speechConfig renders generation_config's speech configuration: its name and value (nil: none).
func speechConfig(s *neutral.ChatSpeech) (string, any) {
	if s == nil {
		return "", nil
	}
	x := s.Extra.Of(Name)
	name := "speech_config"
	if _, ok := x[structuredMarker]; ok {
		name = "structured_speech_config"
	}
	if s.Voice == nil || s.Voice.Ref == nil {
		if kept, ok := x["speech_config"]; ok {
			return name, kept
		}
		return "", nil
	}
	var item wirejson.Builder
	item.Set("voice", s.Voice.Ref.ID)
	item.Merge(s.Voice.Extra.Of(Name))
	return name, []any{&item}
}

// typeOf is a format object's type; "" where it is not an object with one.
func typeOf(raw json.RawMessage) string {
	var t struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &t) != nil {
		return ""
	}
	return t.Type
}

// decodeResponseFormat reads response_format into the request (Output, OutputModalities, Speech.Format);
// what it does not model is kept in o.
func decodeResponseFormat(o wirejson.Object, r *neutral.Request) {
	raw, ok := o["response_format"]
	if !ok {
		return
	}
	trimmed := strings.TrimSpace(string(raw))
	list := strings.HasPrefix(trimmed, "[")
	var items []json.RawMessage
	if list {
		if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
			return
		}
	} else {
		items = []json.RawMessage{raw}
		if typeOf(raw) == "text" {
			if r.Output = decodeOutput(raw); r.Output != nil {
				delete(o, "response_format")
				return
			}
		}
	}
	var (
		mods   []string
		out    *neutral.OutputFormat
		format neutral.AudioFormat
		rest   json.RawMessage
		image  json.RawMessage
	)
	for _, it := range items {
		t := typeOf(it)
		if has(mods, t) {
			return // two formats of one modality: kept whole
		}
		switch t {
		case "text":
			if f := decodeOutput(it); f != nil {
				out = f
			} else if !wirejson.Equal(it, json.RawMessage(`{"type":"text"}`)) {
				return
			}
		case "audio":
			var ok bool
			if format, rest, ok = decodeAudioFormat(it); !ok {
				return
			}
		case "image":
			image = it
		default:
			return
		}
		mods = append(mods, t)
	}
	delete(o, "response_format")
	r.OutputModalities, r.Output = mods, out
	if list && len(items) == 1 {
		r.Extra.Set(Name, listMarker, json.RawMessage("true"))
	}
	if image != nil {
		r.Extra.Set(Name, "response_format", image)
	}
	if !format.IsZero() || rest != nil {
		if r.Speech == nil {
			r.Speech = &neutral.ChatSpeech{}
		}
		r.Speech.Format = format
		if rest != nil {
			r.Speech.Extra.Set(Name, "response_format", rest)
		}
	}
}

// decodeAudioFormat reads an audio response format: the format, and its other members as an object
// (nil: none); false for a value that is not an object.
func decodeAudioFormat(raw json.RawMessage) (neutral.AudioFormat, json.RawMessage, bool) {
	a, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.AudioFormat{}, nil, false
	}
	delete(a, "type")
	var f neutral.AudioFormat
	if mr, ok := a["mime_type"]; ok {
		var mime string
		if json.Unmarshal(mr, &mime) == nil {
			if desc, ok := wire.AudioFormatValueOf(mime, formatTable()); ok {
				f = desc
				delete(a, "mime_type")
			}
		}
	}
	var n int
	if ok, err := a.Take("sample_rate", &n); ok && err == nil {
		v := n
		f.SampleRate = &v
	}
	if ok, err := a.Take("bit_rate", &n); ok && err == nil {
		v := n
		f.Bitrate = &v
	}
	if len(a) == 0 {
		return f, nil, true
	}
	b, _ := json.Marshal(map[string]json.RawMessage(a))
	return f, b, true
}

// decodeSpeechConfig takes generation_config's speech configuration into the request.
func decodeSpeechConfig(gc wirejson.Object, r *neutral.Request) {
	name := "speech_config"
	raw, ok := gc[name]
	if !ok {
		name = "structured_speech_config"
		if raw, ok = gc[name]; !ok {
			return
		}
	}
	delete(gc, name)
	if r.Speech == nil {
		r.Speech = &neutral.ChatSpeech{}
	}
	s := r.Speech
	if name == "structured_speech_config" {
		s.Extra.Set(Name, structuredMarker, json.RawMessage("true"))
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil && len(items) == 1 {
		if it, err := wirejson.Parse(items[0]); err == nil {
			var id string
			if ok, err := it.Take("voice", &id); ok && err == nil && id != "" {
				s.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: id, Origin: Name,
					Custom: strings.HasPrefix(id, "voice_") || strings.HasPrefix(id, "voicekey_")}}
				if rest := it.Rest(); rest != nil {
					s.Voice.Extra = neutral.Extra{Name: rest}
				}
				return
			}
		}
	}
	s.Extra.Set(Name, "speech_config", raw)
}
