package generatecontent

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// responseModalities, speechConfig and responseFormat.audio are Request.OutputModalities and
// Request.Speech, and come back as they were: a preset by prebuiltVoiceConfig or by voice, a stored voice,
// the language and a multi-speaker configuration kept, the format by mimeType with its rate apart.
func TestAudioOutputRoundTrip(t *testing.T) {
	user := `"contents":[{"role":"user","parts":[{"text":"Say cheerfully: Have a wonderful day!"}]}]`
	for _, c := range []struct {
		gc     string
		voice  string
		custom bool
		format neutral.AudioFormat
	}{
		{`{"responseModalities":["AUDIO"],"speechConfig":{"voiceConfig":{"prebuiltVoiceConfig":{"voiceName":"Kore"}},"languageCode":"en-US"}}`,
			"Kore", false, neutral.AudioFormat{}},
		{`{"responseModalities":["AUDIO"],"speechConfig":{"voiceConfig":{"voice":"Orus"}}}`, "Orus", false, neutral.AudioFormat{}},
		{`{"responseModalities":["TEXT","AUDIO"],"speechConfig":{"voiceConfig":{"voice":"voice_abc"}},
			"responseFormat":{"audio":{"mimeType":"AUDIO_L16","sampleRate":16000,"delivery":"INLINE"},"text":{"mimeType":"TEXT_PLAIN"}}}`,
			"voice_abc", true, neutral.AudioFormat{Container: "none", Codec: "pcm", SampleRate: ptrInt(16000)}},
		{`{"responseModalities":["AUDIO"],"speechConfig":{"multiSpeakerVoiceConfig":{"speakerVoiceConfigs":[
			{"speaker":"Joe","voiceConfig":{"prebuiltVoiceConfig":{"voiceName":"Kore"}}},
			{"speaker":"Jane","voiceConfig":{"prebuiltVoiceConfig":{"voiceName":"Puck"}}}]}},
			"responseFormat":{"audio":{"mimeType":"AUDIO_MP3","bitRate":64000}}}`, "", false, neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}},
	} {
		body := `{` + user + `,"generationConfig":` + c.gc + `}`
		r := dialecttest.RequestRoundTrip(t, codec{}, &wire.Inbound{Method: "POST", Path: path("gemini-3.8-flash-tts", false), Body: []byte(body)}, normalize)
		if len(r.OutputModalities) == 0 || r.OutputModalities[len(r.OutputModalities)-1] != "audio" || r.Speech == nil {
			t.Fatalf("%s: %v %+v", c.gc, r.OutputModalities, r.Speech)
		}
		s := r.Speech
		switch {
		case c.voice == "" && (s.Voice != nil || s.Extra.Of(Name)["multiSpeakerVoiceConfig"] == nil):
			t.Errorf("%s: multi-speaker %+v", c.gc, s)
		case c.voice != "" && (s.Voice == nil || s.Voice.Ref.ID != c.voice || s.Voice.Ref.Custom != c.custom):
			t.Errorf("%s: voice %+v", c.gc, s.Voice)
		}
		if f := s.Format; f.Container != c.format.Container || f.Codec != c.format.Codec ||
			(c.format.SampleRate != nil) != (f.SampleRate != nil) {
			t.Errorf("%s: format %+v", c.gc, f)
		}
	}
}

// The encoder writes the mimeType whose description fits, the rate and bitrate apart; a channel count
// has no field.
func TestAudioOutputEncode(t *testing.T) {
	r := &neutral.Request{Model: "gemini-3.8-flash-tts", Messages: []neutral.Message{{Role: neutral.RoleUser,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}, OutputModalities: []string{"audio"},
		Speech: &neutral.ChatSpeech{Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "Kore"}},
			Format: neutral.AudioFormat{Container: "wav", SampleRate: ptrInt(24000), Channels: ptrInt(1)}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Path != "speech.format.channels" || d.Issues[0].Code != "output_format_unrepresentable" {
		t.Errorf("issues %v", d.Issues)
	}
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	for _, s := range []string{`"responseModalities":["AUDIO"]`, `"voiceConfig":{"prebuiltVoiceConfig":{"voiceName":"Kore"}}`,
		`"responseFormat":{"audio":{"mimeType":"AUDIO_WAV","sampleRate":24000}}`} {
		if err != nil || !strings.Contains(string(w.Body.Flat()), s) {
			t.Errorf("no %s in %s (%v)", s, w.Body.Flat(), err)
		}
	}
}

func ptrInt(n int) *int { return &n }
