package neutral

import "fmt"

// Speech synthesis: text in, audio out, whole or streamed.

// SpeechRequest asks for speech.
type SpeechRequest struct {
	Model string `json:"model,omitempty"`
	// Text is what to say; with SSML it is an SSML document.
	Text string `json:"text,omitempty"`
	SSML bool   `json:"ssml,omitempty"`
	// Turns is a dialogue in place of Text; Voices maps its speakers to voices.
	Turns  []SpeechTurn   `json:"turns,omitempty"`
	Voice  *Voice         `json:"voice,omitempty"`
	Voices []SpeakerVoice `json:"voices,omitempty"`
	// Instructions steer delivery (tone, pace) in words.
	Instructions string `json:"instructions,omitempty"`
	// Language is the one language to speak, BCP-47.
	Language string `json:"language,omitempty"`
	// Speed is a multiple of normal speed.
	Speed *float64 `json:"speed,omitempty"`
	// Output is the audio format asked for; fields left open are the API's choice.
	Output AudioFormat `json:"output,omitempty"`
	// Timestamps are the timings asked for: "word", "sentence".
	Timestamps []string `json:"timestamps,omitempty"`
	Seed       *int64   `json:"seed,omitempty"`
	// Deliver asks for inline data or a URL, on APIs that let the request choose.
	Deliver Delivery `json:"deliver,omitempty"`
	// Stream is the framing asked for; FramingNone is a whole answer.
	Stream StreamFraming `json:"stream,omitempty"`
	// Deferred asks the API to answer with a job to poll.
	Deferred bool   `json:"deferred,omitempty"`
	User     string `json:"user,omitempty"`
	Extra    Extra  `json:"extra,omitempty"`
}

// SpeechTurn is one turn of a dialogue.
type SpeechTurn struct {
	Speaker string `json:"speaker,omitempty"`
	Text    string `json:"text"`
	Style   string `json:"style,omitempty"`
	Extra   Extra  `json:"extra,omitempty"`
}

// SpeakerVoice is the voice a dialogue's speaker speaks in.
type SpeakerVoice struct {
	Speaker string `json:"speaker"`
	Voice   Voice  `json:"voice"`
}

// SpeechResponse is synthesized speech, or the job making it.
type SpeechResponse struct {
	Model string `json:"model,omitempty"`
	Audio Media  `json:"audio"`
	// Format is the audio's format as far as the API, its documented defaults or the headers state it.
	Format AudioFormat `json:"format,omitempty"`
	// Seconds is the audio's length as the API states it, exact.
	Seconds   *Decimal  `json:"seconds,omitempty"`
	Words     []Word    `json:"words,omitempty"`
	Sentences []Segment `json:"sentences,omitempty"`
	Subtitles *Media    `json:"subtitles,omitempty"`
	Job       *Job      `json:"job,omitempty"`
	Usage     *Usage    `json:"usage,omitempty"`
	Origin    string    `json:"origin,omitempty"`
	Extra     Extra     `json:"extra,omitempty"`
}

// SpeechEventType names a speech stream event.
type SpeechEventType string

const (
	// SpeechStart is the first event of every speech stream, before any audio: Format, Model.
	SpeechStart SpeechEventType = "start"
	// SpeechAudio carries the next bytes of audio, decoded.
	SpeechAudio SpeechEventType = "audio"
	// SpeechTiming carries Words and Sentences for audio already sent.
	SpeechTiming    SpeechEventType = "timing"
	SpeechUsage     SpeechEventType = "usage"
	SpeechEnd       SpeechEventType = "end"
	SpeechError     SpeechEventType = "error"
	SpeechHeartbeat SpeechEventType = "heartbeat"
)

// SpeechEvent is one event of a speech stream.
type SpeechEvent struct {
	Type SpeechEventType `json:"type"`
	// Format (start) is the format of the bytes that follow: what the stream states, else the response
	// headers, else what the request fixed through a documented format table; each layer fills only
	// what it states.
	Format *AudioFormat `json:"format,omitempty"`
	// Model (start) is the model, where the API names it.
	Model string `json:"model,omitempty"`
	// Audio is the next bytes of audio; it is valid until the stream's next event (the decoder reuses its
	// buffer): a caller that keeps it copies it.
	Audio     []byte          `json:"audio,omitempty"`
	Words     []Word          `json:"words,omitempty"`
	Sentences []Segment       `json:"sentences,omitempty"`
	Response  *SpeechResponse `json:"response,omitempty"`
	Usage     *Usage          `json:"usage,omitempty"`
	Error     *Error          `json:"error,omitempty"`
}

// SpeechAccumulator builds a SpeechResponse from stream events: the audio joined, the timings in order,
// the last usage reported, and what the end event states.
type SpeechAccumulator struct {
	resp    SpeechResponse
	audio   []byte
	started bool
	err     *Error
}

// Add takes the next event; the audio it carries is copied.
func (a *SpeechAccumulator) Add(e SpeechEvent) error {
	switch e.Type {
	case SpeechStart:
		if a.started {
			return fmt.Errorf("speech stream: a second start event")
		}
		a.started = true
		a.resp.Model = e.Model
		if e.Format != nil {
			a.resp.Format = *e.Format
		}
	case SpeechAudio:
		if !a.started {
			return fmt.Errorf("speech stream: audio before the start event")
		}
		a.audio = append(a.audio, e.Audio...)
	case SpeechTiming:
		a.resp.Words = append(a.resp.Words, e.Words...)
		a.resp.Sentences = append(a.resp.Sentences, e.Sentences...)
	case SpeechUsage:
		if e.Usage != nil {
			u := *e.Usage
			a.resp.Usage = &u
		}
	case SpeechEnd:
		if r := e.Response; r != nil {
			if r.Model != "" {
				a.resp.Model = r.Model
			}
			if r.Seconds != nil {
				a.resp.Seconds = r.Seconds
			}
			if r.Usage != nil {
				u := *r.Usage
				a.resp.Usage = &u
			}
			if r.Subtitles != nil {
				a.resp.Subtitles = r.Subtitles
			}
			a.resp.Format = a.resp.Format.Fill(r.Format)
			a.resp.Extra = mergeExtra(a.resp.Extra, r.Extra)
		}
		if e.Usage != nil {
			u := *e.Usage
			a.resp.Usage = &u
		}
	case SpeechError:
		a.err = e.Error
	case SpeechHeartbeat:
	default:
		return fmt.Errorf("speech stream: unknown event type %q", e.Type)
	}
	return nil
}

// Response returns what the events built (the audio as Audio.Data), and the stream's error event if there
// was one.
func (a *SpeechAccumulator) Response() (*SpeechResponse, *Error) {
	r := a.resp
	r.Audio.Data = a.audio
	return &r, a.err
}
