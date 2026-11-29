package gc

import (
	"strings"
	"sync"

	"github.com/Bowl42/modelwire/internal/wire"
)

// Audio output of generateContent, from the reference (GenerationConfig.responseFormat.audio,
// https://aistudio.google.com/api-reference/generate-content/generate-content.md) and the speech
// generation guide (https://aistudio.google.com/docs/speech-generation.md?generate-content=true, audio
// output formats), checked 2026-11-20. The mimeType values, as the two describe them: AUDIO_MP3 mp3;
// AUDIO_OGG_OPUS ogg_opus; AUDIO_L16 headerless 16-bit signed little-endian PCM (pcm_s16le); AUDIO_WAV a
// WAV file of 16-bit signed little-endian PCM (wav_s16le); AUDIO_ALAW and AUDIO_MULAW G.711 (g711_alaw,
// g711_ulaw).

// FormatTable is responseFormat.audio.mimeType's documented values, in the reference's order.
var FormatTable = sync.OnceValue(func() []wire.AudioFormatValue {
	return wire.RegistryAudioFormats([2]string{"AUDIO_MP3", "mp3"}, [2]string{"AUDIO_OGG_OPUS", "ogg_opus"},
		[2]string{"AUDIO_L16", "pcm_s16le"}, [2]string{"AUDIO_WAV", "wav_s16le"}, [2]string{"AUDIO_ALAW", "g711_alaw"},
		[2]string{"AUDIO_MULAW", "g711_ulaw"})
})

// CustomVoice reports whether a voiceConfig.voice id is a stored voice's (voice_...) or a replication
// key (voicekey_...), as the reference's VoiceConfig.voice lists them; any other id is a preset's name.
func CustomVoice(id string) bool {
	return strings.HasPrefix(id, "voice_") || strings.HasPrefix(id, "voicekey_")
}
