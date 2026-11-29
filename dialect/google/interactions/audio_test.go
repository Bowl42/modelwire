package interactions

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// An audio response format and generation_config's speech configuration are Request.OutputModalities
// and Request.Speech (the bodies of the speech generation guide), and come back as they were.
func TestAudioOutputRoundTrip(t *testing.T) {
	c := codecOf(t)
	in := `"model":"gemini-3.8-flash-tts","input":"Have a wonderful day!"`
	for _, x := range []struct {
		rest   string
		mods   string
		voice  string
		format neutral.AudioFormat
	}{
		{`"response_format":{"type":"audio"},"generation_config":{"speech_config":[{"voice":"Kore"}]}`, "audio", "Kore", neutral.AudioFormat{}},
		{`"response_format":{"type":"audio","mime_type":"audio/l16","sample_rate":24000,"delivery":"inline"},"stream":true,
			"generation_config":{"speech_config":[{"voice":"voice_x","language":"en-US"}]}`, "audio", "voice_x",
			neutral.AudioFormat{Container: "none", Codec: "pcm"}},
		{`"response_format":[{"type":"audio","mime_type":"audio/wav"}],
			"generation_config":{"structured_speech_config":{"speakers":[{"speaker":"Joe","voice":"Puck"},{"speaker":"Jane","voice":"Kore"}]}}`,
			"audio", "", neutral.AudioFormat{Container: "wav", Codec: "pcm"}},
		{`"response_format":[{"type":"text","mime_type":"application/json"},{"type":"audio","mime_type":"audio/mp3","bit_rate":64000}]`,
			"text,audio", "", neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}},
		{`"response_format":{"type":"text"}`, "text", "", neutral.AudioFormat{}},
	} {
		body := `{` + in + `,` + x.rest + `}`
		r := dialecttest.RequestRoundTrip(t, c, &wire.Inbound{Path: Path, Body: []byte(body)}, normalize)
		if strings.Join(r.OutputModalities, ",") != x.mods {
			t.Errorf("%s: modalities %v", x.rest, r.OutputModalities)
		}
		if x.mods == "text" {
			continue
		}
		s := r.Speech
		switch {
		case s == nil:
			t.Errorf("%s: no speech", x.rest)
			continue
		case x.voice == "" && s.Voice != nil:
			t.Errorf("%s: voice %+v", x.rest, s.Voice)
		case x.voice != "" && (s.Voice == nil || s.Voice.Ref.ID != x.voice || s.Voice.Ref.Custom != strings.HasPrefix(x.voice, "voice_")):
			t.Errorf("%s: voice %+v", x.rest, s.Voice)
		}
		if s.Format.Container != x.format.Container || s.Format.Codec != x.format.Codec {
			t.Errorf("%s: format %+v", x.rest, s.Format)
		}
	}
}

// A format without asking for audio has no place: the audio response format is what asks for audio.
func TestAudioFormatNeedsAudio(t *testing.T) {
	r := &neutral.Request{Model: "m", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}},
		OutputModalities: []string{"text"}, Speech: &neutral.ChatSpeech{Format: neutral.AudioFormat{Container: "wav"}}}
	d := &wire.Diagnosis{}
	codecOf(t).(interface {
		CheckRequest(*neutral.Request, wire.EncodeOptions, *wire.Diagnosis)
	}).CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Path != "speech.format" {
		t.Errorf("issues %v", d.Issues)
	}
}
