package neutral

// Transcription: audio in, its transcript (or its translation into English) out, whole or streamed.
//
// Translation is a task flag, not a separate type: the shapes are the same, and the one HTTP translation
// endpoint in scope (OpenAI's audio/translations) takes the transcription request less two fields.

// TranscriptionTask is what a transcription request asks for.
type TranscriptionTask string

const (
	// TaskTranscribe writes down what is said, in the language it is said in (the default).
	TaskTranscribe TranscriptionTask = "transcribe"
	// TaskTranslate writes it down translated (into English, on the APIs in scope).
	TaskTranslate TranscriptionTask = "translate"
)

// TranscriptionRequest asks for a transcript.
type TranscriptionRequest struct {
	Model string `json:"model,omitempty"`
	Audio Media  `json:"audio"`
	// Input describes audio the API cannot sniff (raw PCM: DashScope Qwen-Audio-ASR format and
	// sample_rate).
	Input AudioFormat `json:"input,omitempty"`
	// Task is transcribe when empty.
	Task TranscriptionTask `json:"task,omitempty"`
	// Target is the language a translation is written in, where the API takes one.
	Target string `json:"target,omitempty"`
	// Languages are the spoken languages: one is the language, several are hints; empty: detect.
	Languages []string  `json:"languages,omitempty"`
	Prompt    string    `json:"prompt,omitempty"`
	Keywords  []Keyword `json:"keywords,omitempty"`
	// Format is the answer's representation: text, json, srt, vtt (the API's own words otherwise kept
	// in Extra).
	Format     string        `json:"format,omitempty"`
	Timestamps []string      `json:"timestamps,omitempty"`
	Diarize    *bool         `json:"diarize,omitempty"`
	Speakers   *SpeakerHints `json:"speakers,omitempty"`
	// Temperature samples the decoding.
	Temperature *float64 `json:"temperature,omitempty"`
	// Stream is FramingEvents for a streamed answer, else FramingNone.
	Stream   StreamFraming `json:"stream,omitempty"`
	Deferred bool          `json:"deferred,omitempty"`
	User     string        `json:"user,omitempty"`
	Extra    Extra         `json:"extra,omitempty"`
}

// Keyword is a word or phrase recognition is biased toward, with its weight where the API takes one.
type Keyword struct {
	Text   string `json:"text"`
	Weight *int   `json:"weight,omitempty"`
}

// SpeakerHints say who speaks: how many, and recordings of known speakers.
type SpeakerHints struct {
	Count *int           `json:"count,omitempty"`
	Known []KnownSpeaker `json:"known,omitempty"`
}

// KnownSpeaker is a speaker the transcript should name, with a recording of their voice.
type KnownSpeaker struct {
	Name      string `json:"name"`
	Reference Media  `json:"reference"`
}

// TranscriptionResponse is a transcript, or the job making it.
type TranscriptionResponse struct {
	Model string `json:"model,omitempty"`
	// Text is the transcript, authoritative as the API states it (a whole response, or a stream's done
	// event); a stream that states none ends with the fold of its text channel, never with text joined
	// from segments.
	Text string `json:"text"`
	// Languages are the languages the API reports, primary first (OpenAI language, gpt-transcribe
	// languages, Mistral language).
	Languages []string `json:"languages,omitempty"`
	// Seconds is the audio's length as the response states it, exact (OpenAI duration). Billing reads
	// Usage.Units; a pricing profile may fall back to this.
	Seconds  *Decimal  `json:"seconds,omitempty"`
	Segments []Segment `json:"segments,omitempty"`
	Words    []Word    `json:"words,omitempty"`
	// Result is a file holding the transcript, where the API answers with one (an asynchronous job's
	// result URL).
	Result *Media `json:"result,omitempty"`
	Job    *Job   `json:"job,omitempty"`
	Usage  *Usage `json:"usage,omitempty"`
	Origin string `json:"origin,omitempty"`
	Extra  Extra  `json:"extra,omitempty"`
}

// TranscriptionEventType names a transcription stream event.
type TranscriptionEventType string

const (
	// TranscriptStart is the first event: Model where known, and TextSource.
	TranscriptStart TranscriptionEventType = "start"
	// TranscriptLanguage carries the languages detected.
	TranscriptLanguage TranscriptionEventType = "language"
	// TranscriptDelta's Text appends to the transcript text.
	TranscriptDelta TranscriptionEventType = "delta"
	// TranscriptSnapshot's Text replaces the transcript text so far; Stable bytes of it are final.
	TranscriptSnapshot TranscriptionEventType = "snapshot"
	// TranscriptSegment carries a whole version of one segment (Segment, and its Words).
	TranscriptSegment TranscriptionEventType = "segment"
	TranscriptUsage   TranscriptionEventType = "usage"
	// TranscriptEnd carries the whole answer as the end states it (Response).
	TranscriptEnd       TranscriptionEventType = "end"
	TranscriptError     TranscriptionEventType = "error"
	TranscriptHeartbeat TranscriptionEventType = "heartbeat"
)

// The channels transcript text can come from (TranscriptionEvent.TextSource).
const (
	// TextFromText: the text channel (delta and snapshot events) is the transcript; segment events only
	// annotate it.
	TextFromText = "text"
	// TextFromSegments: the stream has no text channel; the transcript is the end event's stated text.
	TextFromSegments = "segments"
)

// TranscriptionEvent is one event of a transcription stream.
type TranscriptionEvent struct {
	Type      TranscriptionEventType `json:"type"`
	Text      string                 `json:"text,omitempty"`
	Languages []string               `json:"languages,omitempty"`
	Segment   *Segment               `json:"segment,omitempty"`
	// Words are the segment's words, with a segment event.
	Words    []Word                 `json:"words,omitempty"`
	Response *TranscriptionResponse `json:"response,omitempty"`
	Usage    *Usage                 `json:"usage,omitempty"`
	Error    *Error                 `json:"error,omitempty"`
	Model    string                 `json:"model,omitempty"`
	// TextSource (start event) names the channel transcript text comes from: TextFromText or
	// TextFromSegments.
	TextSource string `json:"text_source,omitempty"`
	// Stable (snapshot) is the byte length of a prefix of Text the API declares final, on a UTF-8 rune
	// boundary; 0 without a documented signal: nothing is stable before the end.
	Stable int `json:"stable,omitempty"`
}
