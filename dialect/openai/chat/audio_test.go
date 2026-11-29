package chat

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// modalities and audio are Request.OutputModalities and Request.Speech, and come back as they were: a
// built-in voice by name, a custom voice as an object (its other members kept), the format by the
// reference's values.
func TestAudioOutputRoundTrip(t *testing.T) {
	for _, c := range []struct {
		body   string
		custom bool
		format neutral.AudioFormat
	}{
		{`{"model":"gpt-audio-1.5","messages":[{"role":"user","content":"Hi"}],"modalities":["text","audio"],"audio":{"voice":"alloy","format":"wav"}}`,
			false, neutral.AudioFormat{Container: "wav"}},
		{`{"model":"gpt-audio-1.5","messages":[{"role":"user","content":"Hi"}],"modalities":["text","audio"],"audio":{"voice":{"id":"voice_1234","x":1},"format":"pcm16"},"stream":true}`,
			true, neutral.AudioFormat{Container: "none", Codec: "pcm"}},
	} {
		r := dialecttest.RequestRoundTrip(t, codec{}, &wire.Inbound{Method: "POST", Path: Path, Body: []byte(c.body)}, normalize)
		if strings.Join(r.OutputModalities, ",") != "text,audio" || r.Speech == nil || r.Speech.Voice == nil || r.Speech.Voice.Ref == nil {
			t.Fatalf("%s: %+v %+v", c.body, r.OutputModalities, r.Speech)
		}
		if ref := r.Speech.Voice.Ref; ref.Custom != c.custom || ref.Origin != Name || r.Speech.Format.Conflict(c.format) != "" ||
			r.Speech.Format.Container != c.format.Container || r.Extra.Of(Name)["audio"] != nil {
			t.Errorf("%s: %+v %+v", c.body, ref, r.Speech.Format)
		}
	}
	// a format value the reference does not list stays in Speech.Extra; unknown modalities in Extra
	body := `{"model":"m","messages":[],"modalities":["text","video"],"audio":{"voice":"alloy","format":"ulaw"}}`
	r := dialecttest.RequestRoundTrip(t, codec{}, &wire.Inbound{Method: "POST", Path: Path, Body: []byte(body)}, normalize)
	if r.OutputModalities != nil || r.Extra.Of(Name)["modalities"] == nil || r.Speech.Extra.Of(Name)["format"] == nil {
		t.Errorf("unknown values: %+v %+v", r, r.Speech)
	}
}

// The encoder picks the value whose description fits; a dialect that renders its body through this
// codec carries neither field, and says so.
func TestAudioOutputEncode(t *testing.T) {
	r := &neutral.Request{Model: "m", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}},
		OutputModalities: []string{"text", "audio"},
		Speech: &neutral.ChatSpeech{Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "Kore"}},
			Format: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}}}
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || !strings.Contains(string(w.Body.Flat()), `"modalities":["text","audio"]`) || !strings.Contains(string(w.Body.Flat()), `"audio":{"voice":"Kore","format":"mp3"}`) {
		t.Errorf("%s %v", w.Body.Flat(), err)
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 0 {
		t.Errorf("issues %v", d.Issues)
	}
	opt := wire.EncodeOptions{Dialect: "minimax.chatcompletion_v2"}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(r, opt, d)
	var got []string
	for _, is := range d.Issues {
		got = append(got, is.Code+"@"+is.Path)
	}
	if strings.Join(got, " ") != "field_unrepresentable@output_modalities field_unrepresentable@speech" {
		t.Errorf("another dialect's body: %v", got)
	}
	if w, _ := (codec{}).EncodeRequest(r, opt); strings.Contains(string(w.Body.Flat()), "audio") {
		t.Errorf("another dialect's body: %s", w.Body.Flat())
	}
}
