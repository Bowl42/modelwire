package generatecontent

import (
	"encoding/json"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Audio output (Request.OutputModalities, Request.Speech), from the generateContent reference
// (GenerationConfig.responseModalities, speechConfig, responseFormat.audio) and the speech generation
// guide (https://aistudio.google.com/docs/speech-generation.md, audio output formats), checked 2026-11-20:
//
//   - generationConfig.responseModalities: TEXT, IMAGE, AUDIO (OutputModalities in lower case);
//   - generationConfig.speechConfig: voiceConfig {prebuiltVoiceConfig {voiceName}} or voiceConfig
//     {voice}, which takes a preset's name, a stored voice's id (voice_...) or a replication key
//     (voicekey_...), the last two read as custom voices; voiceConfig's other members are kept in
//     Voice.Extra; languageCode and multiSpeakerVoiceConfig in Speech.Extra, as is a voiceConfig that
//     names no voice; a preset named in voice carries the private marker "@voice" in Voice.Extra so it
//     is written there again;
//   - generationConfig.responseFormat.audio: mimeType, sampleRate (Hz) and bitRate (bits per second);
//     its other members (delivery) stay in the kept generationConfig. The mimeType values, as the
//     reference and the guide describe them: AUDIO_MP3 mp3; AUDIO_OGG_OPUS ogg_opus; AUDIO_L16 headerless
//     16-bit signed little-endian PCM (pcm_s16le); AUDIO_WAV a WAV file of 16-bit signed little-endian PCM
//     (wav_s16le); AUDIO_ALAW and AUDIO_MULAW G.711 (g711_alaw, g711_ulaw). The request has no channel
//     count.

// modalityWords are the response modalities, by the wire's name.
var modalityWords = [][2]string{{"TEXT", "text"}, {"IMAGE", "image"}, {"AUDIO", "audio"}}

var audioRules = wire.ChatAudio{Title: "generateContent", Modalities: []string{"text", "image", "audio"}, Speech: true,
	SampleRate: true, Bitrate: true}

func rules() wire.ChatAudio {
	r := audioRules
	r.Formats = gc.FormatTable()
	return r
}

// encodeAudio sets responseModalities, speechConfig and responseFormat.audio in generationConfig (kept
// fields are merged into them after).
func encodeAudio(cfg *obj, r *neutral.Request, m *catalog.Model) {
	if len(r.OutputModalities) > 0 {
		var ms []string
		for _, x := range r.OutputModalities {
			for _, w := range modalityWords {
				if w[1] == x {
					ms = append(ms, w[0])
				}
			}
		}
		if len(ms) > 0 {
			cfg.set("responseModalities", ms)
		}
	}
	s := r.Speech
	if s == nil {
		return
	}
	var sc obj
	if v := s.Voice; v != nil && v.Ref != nil {
		var vc obj
		_, marked := v.Extra.Of(Name)["@voice"]
		if v.Ref.Custom || gc.CustomVoice(v.Ref.ID) || marked {
			vc.set("voice", v.Ref.ID)
		} else {
			vc.set("prebuiltVoiceConfig", map[string]string{"voiceName": v.Ref.ID})
		}
		vc.merge(rest(wirejson.Object(v.Extra.Of(Name))))
		sc.set("voiceConfig", &vc)
	}
	sc.merge(rest(wirejson.Object(s.Extra.Of(Name))))
	if !sc.empty() {
		cfg.set("speechConfig", &sc)
	}
	var au obj
	f := s.Format
	if v := audioRules.SeparateParts(f); !v.IsZero() {
		if got, fit, _ := wire.PickAudioFormat(v, wire.OutputAudioFormats(m, gc.FormatTable())); fit != wire.AudioFitNone {
			au.set("mimeType", got.Value)
		}
	}
	if f.SampleRate != nil {
		au.set("sampleRate", *f.SampleRate)
	}
	if f.Bitrate != nil {
		au.set("bitRate", *f.Bitrate)
	}
	if !au.empty() {
		cfg.set("responseFormat", map[string]any{"audio": &au})
	}
}

// decodeAudio takes responseModalities, speechConfig and responseFormat.audio from generationConfig into
// the request; what it does not model stays in cfg.
func decodeAudio(cfg wirejson.Object, r *neutral.Request) {
	if raw, ok := cfg["responseModalities"]; ok {
		var ws []string
		if json.Unmarshal(raw, &ws) == nil && len(ws) > 0 {
			ms := make([]string, 0, len(ws))
			for _, w := range ws {
				for _, x := range modalityWords {
					if x[0] == w {
						ms = append(ms, x[1])
					}
				}
			}
			if len(ms) == len(ws) {
				r.OutputModalities = ms
				delete(cfg, "responseModalities")
			}
		}
	}
	var s neutral.ChatSpeech
	if raw, ok := cfg["speechConfig"]; ok {
		if sc, err := parse(raw); err == nil {
			delete(cfg, "speechConfig")
			if vc, ok := sc["voiceConfig"]; ok {
				if v := decodeVoice(vc); v != nil {
					s.Voice = v
					delete(sc, "voiceConfig")
				}
			}
			for k, v := range sc {
				s.Extra.Set(Name, k, v)
			}
		}
	}
	if raw, ok := cfg["responseFormat"]; ok {
		if rf, err := parse(raw); err == nil {
			if ar, ok := rf["audio"]; ok {
				if au, err := parse(ar); err == nil {
					var mime string
					if mr, ok := au["mimeType"]; ok && json.Unmarshal(mr, &mime) == nil {
						if desc, ok := wire.AudioFormatValueOf(mime, gc.FormatTable()); ok {
							s.Format = desc
							delete(au, "mimeType")
						}
					}
					var n int
					if ok, err := au.Take("sampleRate", &n); ok && err == nil {
						v := n
						s.Format.SampleRate = &v
					}
					if ok, err := au.Take("bitRate", &n); ok && err == nil {
						v := n
						s.Format.Bitrate = &v
					}
					if len(au) == 0 {
						delete(rf, "audio")
					} else {
						rf["audio"] = rest(au)
					}
					if len(rf) == 0 {
						delete(cfg, "responseFormat")
					} else {
						cfg["responseFormat"] = rest(rf)
					}
				}
			}
		}
	}
	if s.Voice != nil || !s.Format.IsZero() || s.Extra != nil {
		r.Speech = &s
	}
}

// decodeVoice reads a voiceConfig that names its voice in one of the two documented ways (its other
// members kept in Voice.Extra); nil for another.
func decodeVoice(raw json.RawMessage) *neutral.Voice {
	vc, err := parse(raw)
	if err != nil {
		return nil
	}
	var v *neutral.Voice
	if pr, ok := vc["prebuiltVoiceConfig"]; ok {
		p, err := parse(pr)
		var name string
		if err != nil || len(p) != 1 || json.Unmarshal(p["voiceName"], &name) != nil || name == "" {
			return nil
		}
		delete(vc, "prebuiltVoiceConfig")
		v = &neutral.Voice{Ref: &neutral.VoiceRef{ID: name, Origin: Name}}
	} else {
		var id string
		if ok, err := vc.Take("voice", &id); !ok || err != nil || id == "" {
			return nil
		}
		v = &neutral.Voice{Ref: &neutral.VoiceRef{ID: id, Custom: gc.CustomVoice(id), Origin: Name}}
		if !v.Ref.Custom {
			v.Extra.Set(Name, "@voice", json.RawMessage("true"))
		}
	}
	for k, x := range vc {
		v.Extra.Set(Name, k, x)
	}
	return v
}
