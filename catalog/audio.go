package catalog

import (
	"regexp"
	"slices"
	"sync"

	"github.com/Bowl42/modelwire/neutral"
)

// The blocks below describe audio, speech synthesis, transcription and embeddings: Audio is shared by chat
// audio, speech and transcription (formats, voices, limits); Speech, Transcription and Embedding hold what
// only that kind of request has. Each is a capability block: a model file, an offer's view, an apis block,
// a site listing and a service may carry it, and views merge it as they merge Image or Video.

// Audio is what a model takes in and gives out as audio: formats, sample rates, voices, custom voices,
// limits and the token rate.
type Audio struct {
	// InputFormats and OutputFormats are the formats the model reads and writes, one entry per value the
	// page names, in its order (AudioFormatEntry.Describe says what each is).
	InputFormats  []AudioFormatEntry `json:"input_formats,omitempty"`
	OutputFormats []AudioFormatEntry `json:"output_formats,omitempty"`
	// InputSampleRates are the sample rates (Hz) input audio may have; OutputSampleRates, OutputBitrates
	// (bits per second) and OutputChannels what a request may ask the output in.
	InputSampleRates  []int `json:"input_sample_rates,omitempty"`
	OutputSampleRates []int `json:"output_sample_rates,omitempty"`
	OutputBitrates    []int `json:"output_bitrates,omitempty"`
	// OutputBitrateRange is the bitrates (bits per second) a request may ask coded output in, as a range,
	// where the page states bounds rather than a list; bounds printed in another unit (kbps) are in its
	// AsPublished, never converted.
	OutputBitrateRange *Range `json:"output_bitrate_range,omitempty"`
	OutputChannels     []int  `json:"output_channels,omitempty"`
	// InputForms are how a request may carry input audio (base64, url, file_id, upload, ...).
	InputForms []string `json:"input_forms,omitempty"`
	// Voices are the built-in voices, by name as a request sends it; DefaultVoice the one a request that
	// names none gets (a built-in voice, or an id CustomVoices.IDPatterns match).
	Voices       []string `json:"voices,omitempty"`
	DefaultVoice string   `json:"default_voice,omitempty"`
	// PresetVoiceCount is how many preset voices there are where the page counts them without naming them
	// (over 2,000: Min 2000, MinExclusive).
	PresetVoiceCount *Range `json:"preset_voice_count,omitempty"`
	// VoiceLanguages are the languages each built-in voice speaks, where the page states them per voice.
	VoiceLanguages map[string][]string `json:"voice_languages,omitempty"`
	// VoicesListedBy is where the page says the voices are listed instead of naming them.
	VoicesListedBy *VoicesListedBy `json:"voices_listed_by,omitempty"`
	MaxInputSize   string          `json:"max_input_size,omitempty"`
	// MaxInputSizes is the largest input audio by input form, where they differ.
	MaxInputSizes map[string]string `json:"max_input_sizes,omitempty"`
	BitDepths     []int             `json:"bit_depths,omitempty"`
	// MaxInputDuration is the longest input audio of a request (an ISO 8601 duration); MaxInputBytes its
	// largest size in bytes.
	MaxInputDuration string `json:"max_input_duration,omitempty"`
	MaxInputBytes    *int   `json:"max_input_bytes,omitempty"`
	// OutputDuration is the length of every audio output where the page fixes it (an ISO 8601 duration).
	OutputDuration string `json:"output_duration,omitempty"`
	// TokensPerSecond is an exact decimal (12.5); TokensRounding how the count is rounded (ceil, floor, unstated).
	TokensPerSecond string `json:"tokens_per_second,omitempty"`
	TokensRounding  string `json:"tokens_rounding,omitempty"`
	// CustomVoices are the voices the caller can create.
	CustomVoices *CustomVoices `json:"custom_voices,omitempty"`
	// NoPresetVoices, where set, is the page's statement that the model has no preset voices: it speaks
	// only voices the caller creates. Nil: unknown (Voices empty says nothing).
	NoPresetVoices *NoPresetVoices `json:"no_preset_voices,omitempty"`
	// When are limits that hold where their conditions hold (Under).
	When    []AudioWhen `json:"when,omitempty"`
	Note    string      `json:"note,omitempty"`
	Sources []Source    `json:"sources,omitempty"`
}

// AudioWhen sets audio limits where its conditions hold: a longer or shorter input, other sample rates or
// bitrates (for one output format, with a request flag).
type AudioWhen struct {
	When               []Condition       `json:"when"`
	MaxInputDuration   string            `json:"max_input_duration,omitempty"`
	MaxInputSize       string            `json:"max_input_size,omitempty"`
	MaxInputSizes      map[string]string `json:"max_input_sizes,omitempty"`
	InputSampleRates   []int             `json:"input_sample_rates,omitempty"`
	OutputSampleRates  []int             `json:"output_sample_rates,omitempty"`
	OutputBitrates     []int             `json:"output_bitrates,omitempty"`
	OutputBitrateRange *Range            `json:"output_bitrate_range,omitempty"`
	OutputChannels     []int             `json:"output_channels,omitempty"`
	Note               string            `json:"note,omitempty"`
}

// Under returns the audio block for a request: the When entry with the most conditions among those that
// hold replaces the limits it names.
func (au *Audio) Under(a Attrs) Audio {
	out := *au
	w, ok := mostSpecific(au.When, a, func(w AudioWhen) []Condition { return w.When })
	if !ok {
		return out
	}
	if w.MaxInputDuration != "" {
		out.MaxInputDuration = w.MaxInputDuration
	}
	if w.MaxInputSize != "" {
		out.MaxInputSize = w.MaxInputSize
	}
	if w.MaxInputSizes != nil {
		out.MaxInputSizes = w.MaxInputSizes
	}
	if w.InputSampleRates != nil {
		out.InputSampleRates = w.InputSampleRates
	}
	if w.OutputSampleRates != nil {
		out.OutputSampleRates = w.OutputSampleRates
	}
	if w.OutputBitrates != nil {
		out.OutputBitrates = w.OutputBitrates
	}
	if w.OutputBitrateRange != nil {
		out.OutputBitrateRange = w.OutputBitrateRange
	}
	if w.OutputChannels != nil {
		out.OutputChannels = w.OutputChannels
	}
	return out
}

// VoicesListedBy is where the voices are listed: a dialect's listing (a models API) or the page cited.
type VoicesListedBy struct {
	Dialect string  `json:"dialect,omitempty"`
	Note    string  `json:"note,omitempty"`
	Source  *Source `json:"source,omitempty"`
}

// CustomVoiceLimit is the most voices of one creation method (from_recording, from_prompt) one organization
// may create.
type CustomVoiceLimit struct {
	Method             string  `json:"method"`
	MaxPerOrganization int     `json:"max_per_organization"`
	Note               string  `json:"note,omitempty"`
	Source             *Source `json:"source,omitempty"`
}

// CustomVoices are the voices a caller can create: designed from a description (FromPrompt), cloned from
// a recording (FromRecording), at most MaxPerOrganization; LimitsByMethod, where the page states it per
// creation method, the most of each method one organization may create. IDPatterns are regular expressions the ids of
// created voices match; Scope (account, project, site) is where a created voice can be used, only where a
// page states it (empty: unknown); BoundToModel, that it works only with the model it was created for; TTL
// how long an unused one is kept (an ISO 8601 duration).
type CustomVoices struct {
	FromPrompt         *bool `json:"from_prompt,omitempty"`
	FromRecording      *bool `json:"from_recording,omitempty"`
	MaxPerOrganization *int  `json:"max_per_organization,omitempty"`
	// LimitsByMethod are the per-method limits: from_recording 20, from_prompt 100.
	LimitsByMethod []CustomVoiceLimit `json:"limits_by_method,omitempty"`
	IDPatterns     []string           `json:"id_patterns,omitempty"`
	Scope          string             `json:"scope,omitempty"`
	BoundToModel   *bool              `json:"bound_to_model,omitempty"`
	TTL            string             `json:"ttl,omitempty"`
	Note           string             `json:"note,omitempty"`
	Source         *Source            `json:"source,omitempty"`
}

// HasVoice reports whether a voice is one of the model's built-in voices; known is false when the catalog
// lists none.
func (a *Audio) HasVoice(name string) (has, known bool) {
	if a == nil || len(a.Voices) == 0 {
		return false, false
	}
	return slices.Contains(a.Voices, name), true
}

// OutputFormat returns the output format entry of a wire value.
func (a *Audio) OutputFormat(value string) (AudioFormatEntry, bool) {
	if a == nil {
		return AudioFormatEntry{}, false
	}
	return formatEntry(a.OutputFormats, value)
}

// InputFormat returns the input format entry of a value.
func (a *Audio) InputFormat(value string) (AudioFormatEntry, bool) {
	if a == nil {
		return AudioFormatEntry{}, false
	}
	return formatEntry(a.InputFormats, value)
}

func formatEntry(l []AudioFormatEntry, value string) (AudioFormatEntry, bool) {
	for _, e := range l {
		if e.Value == value {
			return e, true
		}
	}
	return AudioFormatEntry{}, false
}

// IsCustomID reports whether a voice id has the form of a created voice's id (one of IDPatterns matches);
// known is false when the catalog states no patterns. A pattern that does not compile matches nothing.
func (c *CustomVoices) IsCustomID(id string) (is, known bool) {
	if c == nil || len(c.IDPatterns) == 0 {
		return false, false
	}
	for _, p := range c.IDPatterns {
		if re := compiled(p); re != nil && re.MatchString(id) {
			return true, true
		}
	}
	return false, true
}

// patterns caches compiled custom voice id patterns: a check matches every request's voice against them.
var patterns sync.Map // string -> *regexp.Regexp (nil: does not compile)

func compiled(p string) *regexp.Regexp {
	if re, ok := patterns.Load(p); ok {
		return re.(*regexp.Regexp)
	}
	re, err := regexp.Compile(p)
	if err != nil {
		re = nil
	}
	patterns.Store(p, re)
	return re
}

// AudioFormatEntry is one audio format a model reads or writes. Value is the format as the page names it
// (the wire value where a request field takes it). Format is the registry audio_formats word that
// describes it; where the page states the format only in part, Container, Codec and PCM say what it states
// instead (registry audio_containers and audio_codecs words), a part left empty being unknown. SampleRate
// (Hz) and Channels are what the page fixes for this value.
type AudioFormatEntry struct {
	Value      string             `json:"value"`
	Format     string             `json:"format,omitempty"`
	Container  string             `json:"container,omitempty"`
	Codec      string             `json:"codec,omitempty"`
	PCM        *neutral.PCMLayout `json:"pcm,omitempty"`
	SampleRate *int               `json:"sample_rate,omitempty"`
	Channels   *int               `json:"channels,omitempty"`
	Note       string             `json:"note,omitempty"`
}

// Describe returns everything the catalog says the entry's audio is: the registry description of Format
// (reg nil: Vocabulary()), the entry's own container, codec and PCM layout, its sample rate and channels.
// A part neither states is left empty (unknown, never guessed). The result shares no memory with the
// catalog.
func (e AudioFormatEntry) Describe(reg *Registry) neutral.AudioFormat {
	if reg == nil {
		reg = Vocabulary()
	}
	f := neutral.AudioFormat{Container: e.Container, Codec: e.Codec}
	pcm := e.PCM
	if d, ok := reg.AudioFormats[e.Format]; ok {
		if f.Container == "" {
			f.Container = d.Container
		}
		if f.Codec == "" {
			f.Codec = d.Codec
		}
		if pcm == nil {
			pcm = d.PCM
		}
	}
	if pcm != nil {
		p := *pcm
		f.PCM = &p
	}
	if e.SampleRate != nil {
		n := *e.SampleRate
		f.SampleRate = &n
	}
	if e.Channels != nil {
		n := *e.Channels
		f.Channels = &n
	}
	return f
}

// AudioFormatDef is a registry audio_formats entry: a format word and what it fixes of the audio
// (Container, Codec, PCM layout), nothing more; a part the word leaves open is empty. Source is the page or
// specification that defines or lists the word.
type AudioFormatDef struct {
	Description string             `json:"description"`
	Container   string             `json:"container,omitempty"`
	Codec       string             `json:"codec,omitempty"`
	PCM         *neutral.PCMLayout `json:"pcm,omitempty"`
	Source      *Source            `json:"source,omitempty"`
}

// Describe returns the format the word fixes, sharing no memory with the registry.
func (d AudioFormatDef) Describe() neutral.AudioFormat {
	f := neutral.AudioFormat{Container: d.Container, Codec: d.Codec}
	if d.PCM != nil {
		p := *d.PCM
		f.PCM = &p
	}
	return f
}

// Speech is what a model's speech synthesis takes and how it counts: its limits (SpeechLimits), the
// languages as the page states them where it gives no list, and When: limits that hold where their
// conditions hold (Under).
type Speech struct {
	SpeechLimits
	LanguagesAsPublished string       `json:"languages_as_published,omitempty"`
	When                 []SpeechWhen `json:"when,omitempty"`
	Note                 string       `json:"note,omitempty"`
	Sources              []Source     `json:"sources,omitempty"`
}

// SpeechLimits are the facts of speech synthesis a condition may change.
type SpeechLimits struct {
	// MaxInputCharacters is the most characters one request's text may have, counted as MaxInputCountedAs
	// says: billed (as BilledCharacters counts), code_points, utf16_units or bytes; empty: unstated.
	MaxInputCharacters *int   `json:"max_input_characters,omitempty"`
	MaxInputCountedAs  string `json:"max_input_counted_as,omitempty"`
	// BilledCharacters is how the text_in_characters meter counts a request.
	BilledCharacters *BilledCharacters `json:"billed_characters,omitempty"`
	// Markup is the markup the text may carry (ssml, latex, ...).
	Markup       []string          `json:"markup,omitempty"`
	Instructions *TextInstructions `json:"instructions,omitempty"`
	// Speed is the speed factor a request may set (1 is normal).
	Speed        *Range            `json:"speed,omitempty"`
	MultiSpeaker *MultiSpeaker     `json:"multi_speaker,omitempty"`
	Timestamps   *SpeechTimestamps `json:"timestamps,omitempty"`
	// StreamFramings are how the answer can stream: neutral.StreamFraming words (raw, events, json_array).
	StreamFramings []string `json:"stream_framings,omitempty"`
	// AggregatedAudioInStream: an event stream ends with the whole audio again in one event (false: the
	// page says it does not; nil: unknown).
	AggregatedAudioInStream *bool `json:"aggregated_audio_in_stream,omitempty"`
	// Languages are the languages the model speaks, as the page names them.
	Languages []string `json:"languages,omitempty"`
}

// SpeechWhen sets speech limits where its conditions hold.
type SpeechWhen struct {
	When []Condition `json:"when"`
	SpeechLimits
	Note string `json:"note,omitempty"`
}

// Under returns the speech block for a request: the When entry with the most conditions among those that
// hold replaces the fields it names.
func (s *Speech) Under(a Attrs) Speech {
	out := *s
	w, ok := mostSpecific(s.When, a, func(w SpeechWhen) []Condition { return w.When })
	if !ok {
		return out
	}
	l, o := w.SpeechLimits, &out.SpeechLimits
	if l.MaxInputCharacters != nil {
		o.MaxInputCharacters = l.MaxInputCharacters
	}
	if l.MaxInputCountedAs != "" {
		o.MaxInputCountedAs = l.MaxInputCountedAs
	}
	if l.BilledCharacters != nil {
		o.BilledCharacters = l.BilledCharacters
	}
	if l.Markup != nil {
		o.Markup = l.Markup
	}
	if l.Instructions != nil {
		o.Instructions = l.Instructions
	}
	if l.Speed != nil {
		o.Speed = l.Speed
	}
	if l.MultiSpeaker != nil {
		o.MultiSpeaker = l.MultiSpeaker
	}
	if l.Timestamps != nil {
		o.Timestamps = l.Timestamps
	}
	if l.StreamFramings != nil {
		o.StreamFramings = l.StreamFramings
	}
	if l.AggregatedAudioInStream != nil {
		o.AggregatedAudioInStream = l.AggregatedAudioInStream
	}
	if l.Languages != nil {
		o.Languages = l.Languages
	}
	return out
}

// BilledCharacters is how a speech request's characters are counted for text_in_characters, or which part
// of the rule the page leaves unstated. Counts is code_points, utf16_units or bytes; Weights weigh the
// characters of an ISO 15924 script (unlisted scripts weigh 1, WeightOf). Instructions (counted,
// not_counted), SSML (text_only: tags are free, markup_counted) and Turns (text_only: speaker labels and
// styles are free, all_fields) say how those parts of a request count; "unstated" (or empty) where the
// page does not say, which makes the quantity of a request using that part unknown, never guessed.
type BilledCharacters struct {
	Counts       string         `json:"counts"`
	Weights      []ScriptWeight `json:"weights,omitempty"`
	Instructions string         `json:"instructions,omitempty"`
	SSML         string         `json:"ssml,omitempty"`
	Turns        string         `json:"turns,omitempty"`
	Note         string         `json:"note,omitempty"`
	Source       *Source        `json:"source,omitempty"`
}

// ScriptWeight is how many characters one character of an ISO 15924 script (Hani, Latn) counts as.
type ScriptWeight struct {
	Script string `json:"script"`
	Weight int    `json:"weight"`
}

// WeightOf returns how many characters one character of a script counts as: its weight, or 1 for a script
// the rule does not list.
func (b *BilledCharacters) WeightOf(script string) int {
	for _, w := range b.Weights {
		if w.Script == script {
			return w.Weight
		}
	}
	return 1
}

// TextInstructions are free-text instructions beside a request's input, at most MaxCharacters long.
type TextInstructions struct {
	MaxCharacters *int   `json:"max_characters,omitempty"`
	Note          string `json:"note,omitempty"`
}

// MultiSpeaker is several speakers in one speech request: at most MaxSpeakers; PresetVoicesOnly, only
// built-in voices.
type MultiSpeaker struct {
	MaxSpeakers      *int   `json:"max_speakers,omitempty"`
	PresetVoicesOnly *bool  `json:"preset_voices_only,omitempty"`
	Note             string `json:"note,omitempty"`
}

// SpeechTimestamps are the timing granularities (character, word, sentence, segment) a speech response
// can carry.
type SpeechTimestamps struct {
	Granularities []string `json:"granularities"`
	Note          string   `json:"note,omitempty"`
}

// Transcription is what a model's transcription (and speech translation) gives and takes: its limits
// (TranscriptionLimits), the languages as the page states them where it gives no list, and When: limits
// that hold where their conditions hold (Under). Combinations of request fields are constraints.
type Transcription struct {
	TranscriptionLimits
	LanguagesAsPublished string              `json:"languages_as_published,omitempty"`
	When                 []TranscriptionWhen `json:"when,omitempty"`
	Note                 string              `json:"note,omitempty"`
	Sources              []Source            `json:"sources,omitempty"`
}

// TranscriptionLimits are the facts of transcription a condition may change.
type TranscriptionLimits struct {
	// ResponseFormats are the values of the dialect's response format field (json, text, srt, ...).
	ResponseFormats []string `json:"response_formats,omitempty"`
	// Timestamps are the granularities (character, word, segment, utterance) a response can carry.
	Timestamps  []string     `json:"timestamps,omitempty"`
	Diarization *Diarization `json:"diarization,omitempty"`
	// MaxLanguages is the most languages a request may name; Languages those the model transcribes;
	// LanguageDetection, that it detects the language of a request that names none.
	MaxLanguages      *int                 `json:"max_languages,omitempty"`
	Languages         []string             `json:"languages,omitempty"`
	LanguageDetection *bool                `json:"language_detection,omitempty"`
	Prompt            *TranscriptionPrompt `json:"prompt,omitempty"`
	Keywords          *Keywords            `json:"keywords,omitempty"`
	Logprobs          *bool                `json:"logprobs,omitempty"`
	// Channels is multi-channel input and how it is billed.
	Channels *TranscriptionChannels `json:"channels,omitempty"`
	// UsageReports is what a response's usage is, as the page says: billed (the billed quantity),
	// audio_length (the audio's length, before channels, minimums or increments), unstated (or empty).
	UsageReports string      `json:"usage_reports,omitempty"`
	ResultFile   *ResultFile `json:"result_file,omitempty"`
}

// TranscriptionWhen sets transcription limits where its conditions hold.
type TranscriptionWhen struct {
	When []Condition `json:"when"`
	TranscriptionLimits
	Note string `json:"note,omitempty"`
}

// Under returns the transcription block for a request: the When entry with the most conditions among those
// that hold replaces the fields it names.
func (t *Transcription) Under(a Attrs) Transcription {
	out := *t
	w, ok := mostSpecific(t.When, a, func(w TranscriptionWhen) []Condition { return w.When })
	if !ok {
		return out
	}
	l, o := w.TranscriptionLimits, &out.TranscriptionLimits
	if l.ResponseFormats != nil {
		o.ResponseFormats = l.ResponseFormats
	}
	if l.Timestamps != nil {
		o.Timestamps = l.Timestamps
	}
	if l.Diarization != nil {
		o.Diarization = l.Diarization
	}
	if l.MaxLanguages != nil {
		o.MaxLanguages = l.MaxLanguages
	}
	if l.Languages != nil {
		o.Languages = l.Languages
	}
	if l.LanguageDetection != nil {
		o.LanguageDetection = l.LanguageDetection
	}
	if l.Prompt != nil {
		o.Prompt = l.Prompt
	}
	if l.Keywords != nil {
		o.Keywords = l.Keywords
	}
	if l.Logprobs != nil {
		o.Logprobs = l.Logprobs
	}
	if l.Channels != nil {
		o.Channels = l.Channels
	}
	if l.UsageReports != "" {
		o.UsageReports = l.UsageReports
	}
	if l.ResultFile != nil {
		o.ResultFile = l.ResultFile
	}
	return out
}

// Diarization is telling speakers apart: at most MaxSpeakers; KnownSpeakers, reference clips of speakers
// to name.
type Diarization struct {
	MaxSpeakers   *int `json:"max_speakers,omitempty"`
	KnownSpeakers *struct {
		Max         *int   `json:"max,omitempty"`
		ClipSeconds *Range `json:"clip_seconds,omitempty"`
		Note        string `json:"note,omitempty"`
	} `json:"known_speakers,omitempty"`
	Note string `json:"note,omitempty"`
}

// TranscriptionPrompt is a text prompt guiding a transcript, at most MaxTokens or MaxCharacters long.
type TranscriptionPrompt struct {
	MaxTokens     *int   `json:"max_tokens,omitempty"`
	MaxCharacters *int   `json:"max_characters,omitempty"`
	Note          string `json:"note,omitempty"`
}

// Keywords are words or phrases a transcription request may favour: at most MaxItems, each weighted
// within Weights or at one of ExtraWeights (discrete values outside the range, each with the most words
// that may carry it). OverLimit is what a request with more than MaxItems gets: rejected, or sampled
// (MaxItems of them taken at random); empty: unstated.
type Keywords struct {
	MaxItems     *int          `json:"max_items,omitempty"`
	Weights      *Range        `json:"weights,omitempty"`
	ExtraWeights []ExtraWeight `json:"extra_weights,omitempty"`
	OverLimit    string        `json:"over_limit,omitempty"`
	Note         string        `json:"note,omitempty"`
}

// ExtraWeight is a keyword weight taken beside the weights range (50: a super hot word), an exact decimal,
// with the most words that may carry it.
type ExtraWeight struct {
	Value    string `json:"value"`
	MaxItems *int   `json:"max_items,omitempty"`
	Note     string `json:"note,omitempty"`
}

// TranscriptionChannels is multi-channel input: at most Max channels; Billed each (each channel is billed
// separately) or once; empty: unstated. It is a tariff fact: it never licenses multiplying a total.
type TranscriptionChannels struct {
	Max    *int   `json:"max,omitempty"`
	Billed string `json:"billed,omitempty"`
	Note   string `json:"note,omitempty"`
}

// ResultFile is a transcript delivered as a file to fetch, kept for TTL (an ISO 8601 duration).
type ResultFile struct {
	TTL  string `json:"ttl,omitempty"`
	Note string `json:"note,omitempty"`
}

// Embedding is what a model's embeddings take and return. Dimensions (a list) and DimensionsRange exclude
// each other.
type Embedding struct {
	Dimensions      *EmbeddingDimensions `json:"dimensions,omitempty"`
	DimensionsRange *Range               `json:"dimensions_range,omitempty"`
	// RecommendedDimensions are dimension counts the publisher recommends.
	RecommendedDimensions []int `json:"recommended_dimensions,omitempty"`
	// VectorTypes are the vector types the model returns (neutral.VectorType words); Packings how they can
	// be written (json, base64).
	VectorTypes []string `json:"vector_types,omitempty"`
	Packings    []string `json:"packings,omitempty"`
	// RecordsPerInput is how many records one input gives: one (one per vector type asked for),
	// per_modality, per_segment; empty: unstated.
	RecordsPerInput    string `json:"records_per_input,omitempty"`
	MaxInputs          *int   `json:"max_inputs,omitempty"`
	MaxInputTokens     *int   `json:"max_input_tokens,omitempty"`
	MaxTotalTokens     *int   `json:"max_total_tokens,omitempty"`
	MaxInputCharacters *int   `json:"max_input_characters,omitempty"`
	MaxInputBytes      *int   `json:"max_input_bytes,omitempty"`
	// MaxParts is the most parts of one modality (text, image, video, audio, pdf) one input may have.
	MaxParts map[string]int `json:"max_parts,omitempty"`
	// FusesParts: an input of several parts gives one vector for them all (false: the page says it does
	// not; nil: unknown).
	FusesParts *bool `json:"fuses_parts,omitempty"`
	// TokenInputs: an input may be given as token ids.
	TokenInputs *bool `json:"token_inputs,omitempty"`
	// Purposes are the purposes a request may name, with the wire value the model takes for each
	// (PurposeValue); PurposePrefixes the text the publisher says to put before an input for a purpose.
	Purposes        []EmbeddingPurpose `json:"purposes,omitempty"`
	PurposePrefixes []PurposePrefix    `json:"purpose_prefixes,omitempty"`
	Truncation      *Truncation        `json:"truncation,omitempty"`
	// OverLength is what an input over the length gets where the request asks nothing: truncated or
	// rejected. Normalized is when vectors come normalized: always, at_default_dimensions, on_request.
	OverLength   string            `json:"over_length,omitempty"`
	Normalized   string            `json:"normalized,omitempty"`
	Instructions *TextInstructions `json:"instructions,omitempty"`
	// AsPublished are limits printed only abbreviated or approximately (8K, ~20 MB), by field name, as
	// printed; the field itself is then absent.
	AsPublished *EmbeddingAsPublished `json:"as_published,omitempty"`
	// Languages are the languages the model embeds, as the page names them; LanguagesAsPublished the
	// languages as the page states them where it gives no list.
	Languages            []string `json:"languages,omitempty"`
	LanguagesAsPublished string   `json:"languages_as_published,omitempty"`
	// MultiVector is token-level (multi-vector) output the model offers beside one vector per input.
	MultiVector *MultiVector `json:"multi_vector,omitempty"`
	Note        string       `json:"note,omitempty"`
	Sources     []Source     `json:"sources,omitempty"`
}

// EmbeddingAsPublished are embedding limits a source prints only abbreviated or approximately ("8K",
// "~20 MB"), as printed, whose count is then unknown.
type EmbeddingAsPublished struct {
	MaxInputs          string `json:"max_inputs,omitempty"`
	MaxInputTokens     string `json:"max_input_tokens,omitempty"`
	MaxTotalTokens     string `json:"max_total_tokens,omitempty"`
	MaxInputCharacters string `json:"max_input_characters,omitempty"`
	MaxInputBytes      string `json:"max_input_bytes,omitempty"`
}

// MultiVector is token-level output: one vector per token of the input. Compressions are how the response
// may compress the vectors' bytes, as the page names them (blosc2, zstd).
type MultiVector struct {
	Compressions []string `json:"compressions,omitempty"`
	Note         string   `json:"note,omitempty"`
	Source       *Source  `json:"source,omitempty"`
}

// EmbeddingDimensions are the dimension counts a request may ask for, and the one it gets asking none.
type EmbeddingDimensions struct {
	Values  []int  `json:"values"`
	Default *int   `json:"default,omitempty"`
	Note    string `json:"note,omitempty"`
}

// EmbeddingPurpose is the wire value of a purpose: a registry embedding_purposes word, or on a model also
// one of its own. On a registry dialect (DialectEntry.EmbeddingPurposeValues) it cites its Source.
type EmbeddingPurpose struct {
	Word   string  `json:"word"`
	Value  string  `json:"value"`
	Note   string  `json:"note,omitempty"`
	Source *Source `json:"source,omitempty"`
}

// PurposePrefix is text to put before an input for a purpose, as printed ({content} and {title} stand for
// the input's).
type PurposePrefix struct {
	Word     string `json:"word"`
	Template string `json:"template"`
	Note     string `json:"note,omitempty"`
}

// Truncation is what a request may ask done with an input over the length (none, start, end, auto), and
// what it gets asking nothing.
type Truncation struct {
	Values  []string `json:"values"`
	Default string   `json:"default,omitempty"`
	Note    string   `json:"note,omitempty"`
}

// PurposeValue returns the wire value a purpose word takes on a dialect: the model's own (Purposes), else
// the dialect's (registry embedding_purpose_values; reg nil: Vocabulary()). ok is false where neither
// states one.
func (e *Embedding) PurposeValue(reg *Registry, dialect, word string) (string, bool) {
	if e != nil {
		for _, p := range e.Purposes {
			if p.Word == word {
				return p.Value, true
			}
		}
	}
	if reg == nil {
		reg = Vocabulary()
	}
	for _, p := range reg.Dialects[dialect].EmbeddingPurposeValues {
		if p.Word == word {
			return p.Value, true
		}
	}
	return "", false
}

// NoPresetVoices is a page's statement that a model has no preset (system) voices.
type NoPresetVoices struct {
	Note   string `json:"note,omitempty"`
	Source Source `json:"source"`
}
