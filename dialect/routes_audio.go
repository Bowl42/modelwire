package dialect

import "github.com/Bowl42/modelwire/neutral"

// Probes of the speech, transcription and embedding kinds: what each kind's codecs require of a
// well-formed request (a text and a voice; mp3 audio inline or by URL; one text input, with and without
// a purpose), in the tasks, framings and deliveries that reach operations served at other paths
// (translations, a stream, a deferred job).

func speechProbes() []*neutral.SpeechRequest {
	voice := &neutral.Voice{Ref: &neutral.VoiceRef{ID: "x"}}
	var out []*neutral.SpeechRequest
	for _, s := range []neutral.StreamFraming{"", neutral.FramingRaw, neutral.FramingEvents} {
		out = append(out, &neutral.SpeechRequest{Model: probeModel, Text: "x", Voice: voice, Stream: s})
	}
	return append(out, &neutral.SpeechRequest{Model: probeModel, Text: "x", Voice: voice, Deferred: true})
}

func transcriptionProbes() []*neutral.TranscriptionRequest {
	mp3 := neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}
	inline := neutral.Media{Data: []byte{0xff, 0xfb, 0x90, 0x64}, Filename: "x.mp3", MIMEType: "audio/mpeg"}
	linked := neutral.Media{URL: "https://example.com/x.mp3", MIMEType: "audio/mpeg"}
	var out []*neutral.TranscriptionRequest
	for _, a := range []neutral.Media{inline, linked} {
		for _, task := range []neutral.TranscriptionTask{"", neutral.TaskTranslate} {
			out = append(out, &neutral.TranscriptionRequest{Model: probeModel, Audio: a, Input: mp3, Task: task},
				&neutral.TranscriptionRequest{Model: probeModel, Audio: a, Input: mp3, Task: task, Stream: neutral.FramingEvents},
				&neutral.TranscriptionRequest{Model: probeModel, Audio: a, Input: mp3, Task: task, Deferred: true})
		}
	}
	return out
}

func embeddingProbes() []*neutral.EmbeddingRequest {
	in := []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "x"}}}}
	var out []*neutral.EmbeddingRequest
	for _, deferred := range []bool{false, true} {
		out = append(out, &neutral.EmbeddingRequest{Model: probeModel, Inputs: in, Deferred: deferred},
			&neutral.EmbeddingRequest{Model: probeModel, Inputs: in, Purpose: "document", Deferred: deferred})
	}
	return out
}
