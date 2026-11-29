package chat

import (
	"encoding/json"
	"sync"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Audio output (Request.OutputModalities, Request.Speech): the request's modalities (["text"] by default,
// "audio" for spoken answers) and audio {voice, format}, both required when audio is asked for. The voice
// is a built-in voice's name or a custom voice object {"id": ...}; the format one of wav, aac, mp3, flac,
// opus, pcm16
// (https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create,
// checked 2026-11-20). The page describes the values by name only; each is read as the registry word of
// the same name (pcm16 as pcm: bare samples, their layout unstated). Compatible APIs take the same fields
// (DashScope's Qwen-Omni, OpenRouter); what a model writes is its catalog entry's audio.output_formats.
// Other dialects that render their bodies through this codec (opt.Dialect) carry neither field.

// formatTable is the format field's documented values, in the reference's order.
var formatTable = sync.OnceValue(func() []wire.AudioFormatValue {
	return wire.RegistryAudioFormats([2]string{"wav", "wav"}, [2]string{"aac", "aac"}, [2]string{"mp3", "mp3"},
		[2]string{"flac", "flac"}, [2]string{"opus", "opus"}, [2]string{"pcm16", "pcm"})
})

// outputModalities are the modalities the request can name.
var outputModalities = []string{"text", "audio"}

// audioRules is what the body carries of audio output: everything on this dialect, nothing on another
// that renders its body through this codec.
func audioRules(opt wire.EncodeOptions) wire.ChatAudio {
	if d := opt.Dialect; d != "" && d != Name {
		return wire.ChatAudio{Title: d}
	}
	return wire.ChatAudio{Title: "Chat Completions", Modalities: outputModalities, Speech: true, Formats: formatTable(),
		RequireFormat: true, RequireVoice: true}
}

// encodeAudio writes modalities and audio, as far as the body carries them (CheckRequest reports the rest).
func encodeAudio(b *wirejson.Builder, r *neutral.Request, opt wire.EncodeOptions) {
	rules := audioRules(opt)
	if rules.Modalities == nil {
		return
	}
	if len(r.OutputModalities) > 0 {
		var ms []string
		for _, m := range r.OutputModalities {
			if m == "text" || m == "audio" {
				ms = append(ms, m)
			}
		}
		if len(ms) > 0 {
			b.Set("modalities", ms)
		}
	}
	s := r.Speech
	if s == nil {
		return
	}
	var a wirejson.Builder
	if v := s.Voice; v != nil && v.Ref != nil {
		if x := ownExtra(v.Extra); v.Ref.Custom || x != nil {
			var vb wirejson.Builder
			vb.Set("id", v.Ref.ID)
			vb.Merge(x)
			a.Set("voice", &vb)
		} else {
			a.Set("voice", v.Ref.ID)
		}
	}
	if f := s.Format; !f.IsZero() {
		if got, fit, _ := wire.PickAudioFormat(f, wire.OutputAudioFormats(opt.Model, rules.Formats)); fit != wire.AudioFitNone {
			a.Set("format", got.Value)
		}
	}
	a.Merge(ownExtra(s.Extra))
	b.Set("audio", &a)
}

// decodeAudio takes modalities and audio into the request; what it does not model stays in o.
func decodeAudio(o wirejson.Object, r *neutral.Request) {
	if raw, ok := o["modalities"]; ok {
		var ms []string
		if json.Unmarshal(raw, &ms) == nil && len(ms) > 0 && known(ms) {
			r.OutputModalities = ms
			delete(o, "modalities")
		}
	}
	raw, ok := o["audio"]
	if !ok {
		return
	}
	a, err := wirejson.Parse(raw)
	if err != nil {
		return // not an object: kept as it came
	}
	delete(o, "audio")
	s := &neutral.ChatSpeech{}
	if v, ok := a["voice"]; ok {
		var id string
		if json.Unmarshal(v, &id) == nil && id != "" {
			s.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: id, Origin: Name}}
			delete(a, "voice")
		} else if vo, err := wirejson.Parse(v); err == nil {
			// a custom voice: {"id": ...}, its other members kept in Voice.Extra
			if ok, err := vo.Take("id", &id); ok && err == nil && id != "" {
				s.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: id, Custom: true, Origin: Name}}
				if rest := vo.Rest(); rest != nil {
					s.Voice.Extra = neutral.Extra{Name: rest}
				}
				delete(a, "voice")
			}
		}
	}
	if v, ok := a["format"]; ok {
		var f string
		if json.Unmarshal(v, &f) == nil {
			if desc, ok := wire.AudioFormatValueOf(f, formatTable()); ok && !desc.IsZero() {
				s.Format = desc
				delete(a, "format")
			}
		}
	}
	if rest := a.Rest(); rest != nil {
		s.Extra = neutral.Extra{Name: rest}
	}
	r.Speech = s
}

// known reports whether every modality is one the request names.
func known(ms []string) bool {
	for _, m := range ms {
		if m != "text" && m != "audio" {
			return false
		}
	}
	return true
}
