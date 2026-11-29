package neutral

// Audio: the vocabulary chat audio output, speech synthesis, transcription and video references share. A
// format word ("opus", "pcm") is ambiguous on its own, so audio is described by its parts; voices are
// references that keep where they came from; timing is one representation (Word, Segment) for speech and
// transcription alike.

// StreamFraming is how an answer arrives. It is part of the request, because on several APIs the request
// chooses it (OpenAI stream_format, MiniMax stream, DashScope X-DashScope-SSE).
type StreamFraming string

const (
	// FramingNone is one whole answer.
	FramingNone StreamFraming = ""
	// FramingRaw is the audio bytes as they are made (a chunked body).
	FramingRaw StreamFraming = "raw"
	// FramingEvents is the dialect's event stream (server-sent events, AWS event-stream messages, JSON
	// objects).
	FramingEvents StreamFraming = "events"
	// FramingJSONArray is the dialect's events as the elements of one JSON array (Gemini
	// streamGenerateContent without alt=sse).
	FramingJSONArray StreamFraming = "json_array"
	// FramingJSONObjects is the dialect's events as JSON objects one after another in a chunked body, each
	// on a line of its own, where the dialect also has a server-sent-event form of the same events (Doubao
	// Speech TTS: /api/v3/tts/unidirectional beside .../sse).
	FramingJSONObjects StreamFraming = "json_objects"
)

// AudioFormat describes audio exactly. Every field is optional on a request (nil or "" = any, the API
// chooses); on a response or a start event, a field is set when the API, its documented defaults or the
// response headers state it, and left empty when they do not (unknown stays unknown).
type AudioFormat struct {
	// Container is a registry audio_containers word: none (a bare stream of codec frames or samples), wav,
	// ogg, webm, mp4, mpeg_audio (an MP3 elementary stream, an .mp3 file), flac, adts (AAC), aiff, mkv,
	// mov.
	Container string `json:"container,omitempty"`
	// Codec is a registry audio_codecs word: pcm, opus, vorbis, mp3, aac, flac, alac, g711_ulaw,
	// g711_alaw.
	Codec string `json:"codec,omitempty"`
	// PCM describes the samples of Codec pcm.
	PCM *PCMLayout `json:"pcm,omitempty"`
	// SampleRate is in Hz.
	SampleRate *int `json:"sample_rate,omitempty"`
	Channels   *int `json:"channels,omitempty"`
	// Bitrate is in bits per second, for coded formats.
	Bitrate *int `json:"bitrate,omitempty"`
}

// PCMLayout is how PCM samples are written.
type PCMLayout struct {
	// Encoding is signed_int, unsigned_int or float.
	Encoding string `json:"encoding"`
	// BitDepth is 8, 16, 24 or 32.
	BitDepth int `json:"bit_depth"`
	// Endian is little or big; empty for 8-bit samples.
	Endian string `json:"endian,omitempty"`
}

// IsZero reports whether f states nothing.
func (f AudioFormat) IsZero() bool {
	return f.Container == "" && f.Codec == "" && f.PCM == nil && f.SampleRate == nil && f.Channels == nil && f.Bitrate == nil
}

// Fill returns f with the fields f leaves open taken from g: what one statement leaves open another may
// state (a stream's own statement, then the response headers, then what the request fixed).
func (f AudioFormat) Fill(g AudioFormat) AudioFormat {
	if f.Container == "" {
		f.Container = g.Container
	}
	if f.Codec == "" {
		f.Codec = g.Codec
	}
	if f.PCM == nil && g.PCM != nil {
		p := *g.PCM
		f.PCM = &p
	}
	if f.SampleRate == nil {
		f.SampleRate = g.SampleRate
	}
	if f.Channels == nil {
		f.Channels = g.Channels
	}
	if f.Bitrate == nil {
		f.Bitrate = g.Bitrate
	}
	return f
}

// Conflict names the first field f and g both state with different values ("" where they agree on every
// field both state): container, codec, pcm, sample_rate, channels or bitrate.
func (f AudioFormat) Conflict(g AudioFormat) string {
	switch {
	case f.Container != "" && g.Container != "" && f.Container != g.Container:
		return "container"
	case f.Codec != "" && g.Codec != "" && f.Codec != g.Codec:
		return "codec"
	case f.PCM != nil && g.PCM != nil && *f.PCM != *g.PCM:
		return "pcm"
	case f.SampleRate != nil && g.SampleRate != nil && *f.SampleRate != *g.SampleRate:
		return "sample_rate"
	case f.Channels != nil && g.Channels != nil && *f.Channels != *g.Channels:
		return "channels"
	case f.Bitrate != nil && g.Bitrate != nil && *f.Bitrate != *g.Bitrate:
		return "bitrate"
	}
	return ""
}

// VoiceRef names a voice the API knows: a preset or an account's custom voice. Provenance is kept where it
// is known; whether the caller's account may use it is the caller's business.
type VoiceRef struct {
	ID string `json:"id"`
	// Custom marks an account-created voice (cloned, designed), not a preset.
	Custom bool `json:"custom,omitempty"`
	// Provider and Site are the catalog provider and site the voice belongs to, where the decoder knew
	// them (WithModel, WithSite) or the caller set them; empty: unknown. Origin is the dialect it was read
	// on.
	Provider string `json:"provider,omitempty"`
	Site     string `json:"site,omitempty"`
	Origin   string `json:"origin,omitempty"`
}

// Voice is how a request chooses a voice: exactly one of Ref, Reference and Mix is set.
type Voice struct {
	Ref *VoiceRef `json:"ref,omitempty"`
	// Reference is a recording to imitate for this request only (zero-shot cloning: Mistral ref_audio,
	// OpenRouter input_references), with its transcript where the API takes one.
	Reference     *Media `json:"reference,omitempty"`
	ReferenceText string `json:"reference_text,omitempty"`
	// Mix blends voices by weight (MiniMax timbre_weights).
	Mix   []VoiceWeight `json:"mix,omitempty"`
	Extra Extra         `json:"extra,omitempty"`
}

// VoiceWeight is one voice of a mix and its weight.
type VoiceWeight struct {
	Voice  VoiceRef `json:"voice"`
	Weight int      `json:"weight"`
}

// Word is one recognized or spoken word with its time in the audio. Times are presentation values in
// seconds (float64), never used for billing: billed durations are Decimal (Usage.Units).
type Word struct {
	Text  string  `json:"text"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	// SegmentID ties the word to a Segment by ID; empty where the API gives words apart from segments.
	SegmentID string `json:"segment_id,omitempty"`
	// Speaker is set only where the API labels words themselves; otherwise the segment's speaker applies.
	Speaker string `json:"speaker,omitempty"`
	Extra   Extra  `json:"extra,omitempty"`
}

// Segment is a span of a transcript or of synthesized speech (a sentence, an utterance, a speaker turn)
// with its state in a stream.
type Segment struct {
	// ID is stable for a stream's life: the API's own id, or "s0", "s1", ... assigned in order of first
	// appearance.
	ID       string  `json:"id"`
	Text     string  `json:"text"`
	Start    float64 `json:"start"`
	End      float64 `json:"end"`
	Speaker  string  `json:"speaker,omitempty"`
	Channel  *int    `json:"channel,omitempty"`
	Language string  `json:"language,omitempty"`
	Emotion  string  `json:"emotion,omitempty"`
	// Revision counts the versions of this segment a stream has sent (0 for the first); a version
	// replaces the one before it (text, times, words). Final says no further version follows: a version
	// after a final one is a protocol error.
	Revision int   `json:"revision,omitempty"`
	Final    bool  `json:"final,omitempty"`
	Extra    Extra `json:"extra,omitempty"`
}
