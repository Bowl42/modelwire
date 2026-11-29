package chat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Spoken answers (https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create,
// the chat completion message's audio): a message asked for with modalities ["text", "audio"] carries
// audio {id, data (base64), transcript, expires_at}; a stream carries it as delta.audio pieces, the id and
// expires_at once, data and transcript as they come. A later request sends the audio back by its id in
// the assistant message (audio {id}). It is an audio part: Media.Data the audio, ID its id (Origin this
// dialect), Audio.Transcript and Audio.ExpiresAt. The answer states no format: the request's audio.format
// fixed it, so Audio.Format stays empty when read.

// decodeAudioOut reads a message's audio object.
func decodeAudioOut(raw json.RawMessage) (neutral.Part, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Part{}, fmt.Errorf("audio: %w", err)
	}
	p := neutral.Part{Type: neutral.PartAudio, Origin: Name, ID: o.String("id")}
	sa := &neutral.SpokenAudio{Transcript: o.String("transcript")}
	if v, ok := o.TakeRaw("expires_at"); ok {
		if err := json.Unmarshal(v, &sa.ExpiresAt); err != nil {
			return p, fmt.Errorf("audio.expires_at: %w", err)
		}
	}
	if d := o.String("data"); d != "" {
		b, err := base64.StdEncoding.DecodeString(d)
		if err != nil {
			return p, fmt.Errorf("audio.data: %w", err)
		}
		p.Media = &neutral.Media{Data: b}
	}
	if sa.Transcript != "" || sa.ExpiresAt != 0 {
		p.Audio = sa
	}
	if rest := o.Rest(); rest != nil {
		p.Extra = neutral.Extra{Name: rest}
	}
	return p, nil
}

// encodeAudioOut renders an audio part as a message's audio object; what of its description the object
// has no member for (format, timings) EncodeResponse reports with the rest (wire.Unwritten).
func encodeAudioOut(path string, p neutral.Part, opt wire.ResponseOptions) json.RawMessage {
	var b wirejson.Builder
	if p.ID != "" {
		if p.Origin == Name {
			b.Set("id", p.ID)
		} else {
			opt.Lost("foreign_field", path+".id", "the id of audio %s keeps is no id of this API's", p.Origin)
		}
	}
	if p.Media != nil {
		if p.Media.Data != nil {
			b.Set("data", base64.StdEncoding.EncodeToString(p.Media.Data))
		}
		if p.Media.URL != "" || p.Media.FileID != "" {
			opt.Lost("part_audio", path+".media", "a message's audio is inline data")
		}
		if p.Media.MIMEType != "" {
			opt.Lost("audio_field", path+".media.mime_type", "a message's audio states no media type: the request's audio.format fixed it")
		}
	}
	if a := p.Audio; a != nil {
		if a.Transcript != "" {
			b.Set("transcript", a.Transcript)
		}
		if a.ExpiresAt != 0 {
			b.Set("expires_at", a.ExpiresAt)
		}
	}
	if p.Origin == Name {
		b.Merge(p.Extra.Of(Name))
	}
	return b.Bytes()
}
