package livetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Output budgets: a basic request leaves room for a model that thinks by default; a thinking request
// adds its budget.
const (
	BasicMaxTokens    = 1024
	ThinkingMaxTokens = 2048
)

// Prompts of the probes.
const (
	PingPrompt  = "Reply with the single word: pong"
	ToolPrompt  = "What is the weather in Paris? Use the get_weather tool."
	ImagePrompt = "A plain red circle on a white background."
	// SpeechText is what the speech probe says, and what the transcription probe hears back.
	SpeechText  = "The quick brown fox jumps over the lazy dog."
	VideoPrompt = "A red ball slowly rolls across a white floor."
	ToolName    = "get_weather"
	ToolResult  = `{"city":"Paris","forecast":"sunny","celsius":21}`
)

func intp(n int) *int { return &n }

// Basic is the tiny chat request every chat target gets, streamed or not.
func Basic(id string, stream bool) *neutral.Request {
	return &neutral.Request{Model: id, MaxOutputTokens: intp(BasicMaxTokens), Stream: stream,
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: PingPrompt}}}}}
}

// ToolPlan says whether a model gets the tool round trip, from the catalog's function-calling fact, and
// the tool choice to send: required where the catalog says the model takes a forced choice, else auto.
func ToolPlan(v *catalog.Model) (choice neutral.ToolChoiceMode, ok bool, why string) {
	t := v.Tools
	if t == nil || t.Function == nil {
		return "", false, "the catalog does not say whether the model calls functions"
	}
	if !*t.Function {
		return "", false, "the catalog says the model does not call functions"
	}
	if t.Choice != nil && *t.Choice && t.ForcedChoice != nil && *t.ForcedChoice {
		return neutral.ToolRequired, true, ""
	}
	return neutral.ToolAuto, true, ""
}

// WeatherTool is the function the tool round trip offers.
func WeatherTool() neutral.Tool {
	return neutral.Tool{Name: ToolName, Description: "Get the current weather for a city.",
		Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`)}
}

// ToolCall is the first request of the round trip.
func ToolCall(id string, choice neutral.ToolChoiceMode) *neutral.Request {
	return &neutral.Request{Model: id, MaxOutputTokens: intp(BasicMaxTokens), Tools: []neutral.Tool{WeatherTool()},
		ToolChoice: &neutral.ToolChoice{Mode: choice},
		Messages:   []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: ToolPrompt}}}}}
}

// ToolAnswer is the second request: the first's conversation, the model's turn as it came, and a result
// for each of its tool calls; the model is then free to answer.
func ToolAnswer(first *neutral.Request, resp *neutral.Response) *neutral.Request {
	r := *first
	r.ToolChoice = &neutral.ToolChoice{Mode: neutral.ToolAuto}
	r.Messages = append(append([]neutral.Message(nil), first.Messages...), neutral.Message{Role: neutral.RoleAssistant, Parts: resp.Parts})
	var results []neutral.Part
	for _, p := range resp.Parts {
		if p.Type == neutral.PartToolCall && p.ToolCall != nil {
			results = append(results, neutral.Part{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{
				CallID: p.ToolCall.ID, Name: p.ToolCall.Name,
				Content: []neutral.Part{{Type: neutral.PartText, Text: ToolResult}}}})
		}
	}
	r.Messages = append(r.Messages, neutral.Message{Role: neutral.RoleTool, Parts: results})
	return &r
}

// Thinking is the thinking request a model gets, from the catalog's thinking facts.
type Thinking struct {
	Settings  *neutral.Thinking
	MaxTokens int
	// MustShow: the chosen mode always thinks, so the response must carry reasoning (a part, or reasoning
	// tokens in usage).
	MustShow bool
}

// ThinkingPlan picks the thinking settings to send: a mode that always thinks (else one that thinks
// when the model decides), with a budget at the mode's minimum where it takes one; and the first level
// that thinks, of the mode's levels where it lists them, or of the model's where no mode is chosen. False:
// the catalog states no mode or level that thinks.
func ThinkingPlan(v *catalog.Model) (Thinking, bool) {
	th := v.Thinking
	if th == nil {
		return Thinking{}, false
	}
	var mode *catalog.ThinkingMode
	for _, want := range []string{"yes", "dynamic"} {
		for i := range th.Modes {
			if m := &th.Modes[i]; m.Thinks == want && m.Lifecycle != "deprecated" && mode == nil {
				mode = m
			}
		}
	}
	thinks := func(l catalog.ThinkingLevel) bool { return l.Thinks != "no" && l.TreatedAs == "" }
	var level string
	switch {
	case mode != nil && len(mode.Levels) > 0:
		for _, name := range mode.Levels {
			if l, ok := th.Level(name); ok && thinks(l) {
				level = l.Name
				break
			}
		}
	case mode == nil:
		for _, l := range th.Levels {
			if thinks(l) {
				level = l.Name
				break
			}
		}
	}
	if mode == nil && level == "" {
		return Thinking{}, false
	}
	out := Thinking{Settings: &neutral.Thinking{Level: level}, MaxTokens: ThinkingMaxTokens}
	if mode != nil {
		out.Settings.Mode, out.MustShow = mode.Name, mode.Thinks == "yes"
		if b := mode.BudgetRange; b != nil {
			budget := 1024
			if b.Min != nil {
				budget = *b.Min
			}
			out.Settings.Budget = &budget
			out.MaxTokens = budget + ThinkingMaxTokens
		}
	}
	return out, true
}

// ThinkingRequest is the thinking probe.
func ThinkingRequest(id string, th Thinking) *neutral.Request {
	r := Basic(id, false)
	r.Thinking, r.MaxOutputTokens = th.Settings, intp(th.MaxTokens)
	r.Messages[0].Parts[0].Text = "Is 391 a prime number? Answer yes or no."
	return r
}

// PNG is a square solid-colour PNG, an input image where a request needs one.
func PNG(side int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 30, B: 30, A: 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// InputSide is the side of the generated input image.
const InputSide = 1024

func inputMedia(p MediaPlan, imageURL string) neutral.MediaInput {
	m := neutral.Media{MIMEType: "image/png", Data: PNG(InputSide)}
	if p.InputURLOnly {
		m = neutral.Media{URL: imageURL}
	}
	return neutral.MediaInput{Role: p.Input, Kind: "image", Media: m}
}

// ImageRequest is the image probe of a plan; imageURL is used where the plan needs an input by URL.
func ImageRequest(id string, p MediaPlan, imageURL string) *neutral.ImageRequest {
	r := &neutral.ImageRequest{Model: id, Prompt: ImagePrompt, Size: p.Size, Resolution: p.Resolution, AspectRatio: p.AspectRatio}
	if p.Input != "" {
		r.Inputs = []neutral.MediaInput{inputMedia(p, imageURL)}
	}
	return r
}

// VideoRequest is the video probe of a plan.
func VideoRequest(id string, p MediaPlan, imageURL string) *neutral.VideoRequest {
	r := &neutral.VideoRequest{Model: id, Prompt: VideoPrompt, Seconds: p.Seconds, Size: p.Size, Resolution: p.Resolution,
		AspectRatio: p.AspectRatio}
	if p.Input != "" {
		r.Inputs = []neutral.MediaInput{inputMedia(p, imageURL)}
	}
	return r
}

// EmbeddingTexts are the two inputs of the embedding probe.
var EmbeddingTexts = [2]string{"The quick brown fox jumps over the lazy dog.", "A journey of a thousand miles begins with a single step."}

// SpeechPlan is the speech request the catalog says a model takes: the voice to name, the output format
// to ask for, and the framing of the streamed request.
type SpeechPlan struct {
	// Voice is the catalog's default voice, else its first built-in voice; empty: the request names none.
	Voice string
	// Output is the described format of the output entry asked for (OutputValue, its wire value); zero:
	// the request asks none, and gets the API's default.
	Output      neutral.AudioFormat
	OutputValue string
	// Framing is the streamed request's framing: the first the catalog states (speech.stream_framings),
	// else events. A codec that writes another one says so in its check, whose action the probe takes.
	Framing neutral.StreamFraming
}

// fixtureContainers are the containers a speech probe prefers to ask for, in order: files a transcription
// API reads from their own bytes (AudioMediaType names each), the most widely taken first.
var fixtureContainers = []string{"mpeg_audio", "wav", "flac", "ogg", "webm", "mp4", "adts", "aiff"}

// PlanSpeech picks the speech request for a model: the voice, and the output format whose container comes
// first in fixtureContainers among the catalog's output formats (so that the audio can be transcribed
// back), else the first the catalog lists, else none.
func PlanSpeech(v *catalog.Model) SpeechPlan {
	p := SpeechPlan{Framing: neutral.FramingEvents}
	if v.Speech != nil && len(v.Speech.StreamFramings) > 0 {
		p.Framing = neutral.StreamFraming(v.Speech.StreamFramings[0])
	}
	au := v.Audio
	if au == nil {
		return p
	}
	p.Voice = au.DefaultVoice
	if p.Voice == "" && len(au.Voices) > 0 {
		p.Voice = au.Voices[0]
	}
	best, rank := -1, len(fixtureContainers)+1
	for i, e := range au.OutputFormats {
		r := index(fixtureContainers, e.Describe(nil).Container)
		if wire.AudioMediaType(e.Describe(nil)) == "" {
			r = len(fixtureContainers)
		}
		if r < rank {
			best, rank = i, r
		}
	}
	if best >= 0 {
		e := au.OutputFormats[best]
		p.Output, p.OutputValue = e.Describe(nil), e.Value
	}
	return p
}

// SpeechRequest is the speech probe of a plan, streamed in the framing given (FramingNone: whole).
func SpeechRequest(id string, p SpeechPlan, stream neutral.StreamFraming) *neutral.SpeechRequest {
	r := &neutral.SpeechRequest{Model: id, Text: SpeechText, Output: p.Output, Stream: stream}
	if p.Voice != "" {
		r.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: p.Voice}}
	}
	return r
}

// Fixture is audio a speech probe of the run made, which transcription probes send back: the speech
// target and model it came from, its format (the answer's, filled with the format asked), and its bytes.
type Fixture struct {
	From, Model string
	Format      neutral.AudioFormat
	Data        []byte
}

// fileExtensions name a container's file, for the filename multipart APIs read the format from.
var fileExtensions = map[string]string{"mpeg_audio": "mp3", "wav": "wav", "flac": "flac", "ogg": "ogg", "webm": "webm",
	"mp4": "m4a", "adts": "aac", "aiff": "aiff"}

// PickFixture picks the audio a transcription model is sent: the first fixture (by the speech target
// it came from) in a container the model's audio.input_formats take (any container where the catalog
// lists none). why says why there is none: the model takes no audio bytes (audio.input_forms names
// neither upload nor base64), or no fixture is in a format it takes.
func PickFixture(v *catalog.Model, fs []Fixture) (f Fixture, why string, ok bool) {
	au := v.Audio
	if au != nil && len(au.InputForms) > 0 && !contains(au.InputForms, "upload") && !contains(au.InputForms, "base64") {
		return Fixture{}, fmt.Sprintf("the catalog says the model takes audio as %s only, and the suite sends the audio's bytes",
			strings.Join(au.InputForms, ", ")), false
	}
	if len(fs) == 0 {
		return Fixture{}, "no speech probe of this run made audio to transcribe (TestLive runs the speech targets before TestLiveTranscription)", false
	}
	fs = append([]Fixture(nil), fs...)
	sort.SliceStable(fs, func(i, j int) bool { return fs[i].From < fs[j].From })
	var made []string
	for _, x := range fs {
		if wire.AudioMediaType(x.Format) == "" {
			made = append(made, "audio in no container from "+x.From)
			continue
		}
		made = append(made, x.Format.Container+" from "+x.From)
		if au == nil || len(au.InputFormats) == 0 {
			return x, "", true
		}
		for _, e := range au.InputFormats {
			if d := e.Describe(nil); d.Container == x.Format.Container && d.Conflict(x.Format) == "" {
				return x, "", true
			}
		}
	}
	var takes []string
	for _, e := range au.InputFormats {
		takes = append(takes, e.Value)
	}
	return Fixture{}, fmt.Sprintf("no audio of this run is in a format the model takes (it takes %s; the run made %s)",
		strings.Join(takes, ", "), strings.Join(made, "; ")), false
}

// TranscriptionRequest is the transcription probe of a fixture, streamed in the framing given.
func TranscriptionRequest(id string, f Fixture, stream neutral.StreamFraming) *neutral.TranscriptionRequest {
	return &neutral.TranscriptionRequest{Model: id, Input: f.Format, Stream: stream,
		Audio: neutral.Media{MIMEType: wire.AudioMediaType(f.Format), Data: f.Data, Filename: "speech." + fileExtensions[f.Format.Container]}}
}

// Heard counts the words of SpeechText a transcript holds, case and punctuation aside.
func Heard(transcript string) (heard, of int) {
	norm := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
	}
	got := map[string]bool{}
	for _, w := range norm(transcript) {
		got[w] = true
	}
	want := norm(SpeechText)
	for _, w := range want {
		if got[w] {
			heard++
		}
	}
	return heard, len(want)
}

// EmbeddingRequest is the embedding probe: the two EmbeddingTexts as two text inputs.
func EmbeddingRequest(id string) *neutral.EmbeddingRequest {
	r := &neutral.EmbeddingRequest{Model: id}
	for _, t := range EmbeddingTexts {
		r.Inputs = append(r.Inputs, neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartText, Text: t}}})
	}
	return r
}

// EmbeddingSplit is how many inputs one request of the embedding probe carries, from the check of the
// two-input request: 1 where the dialect embeds one input per request (inputs_unrepresentable), the
// catalog's embedding.max_inputs where the model takes fewer than two (count_over_limit on inputs); 0:
// both inputs go in one request.
func EmbeddingSplit(v *catalog.Model, issues []wire.Issue) int {
	n := 0
	for _, is := range issues {
		switch {
		case is.Code == "inputs_unrepresentable":
			return 1
		case is.Code == "count_over_limit" && is.Path == "inputs" && v.Embedding != nil && v.Embedding.MaxInputs != nil:
			n = max(1, *v.Embedding.MaxInputs)
		}
	}
	return n
}

// Capture is a sample the suite records raw, for a dialect that does not implement a half of its API
// because no official page shows its shape: the target's ordinary request with one documented member
// added, its answer written byte for byte under EnvCapture, never decoded.
type Capture struct {
	// Provider and Dialect are the targets it is taken on; Name names its files.
	Provider, Dialect, Name string
	// Member is the request body's top-level member set, to Value (JSON).
	Member string
	Value  json.RawMessage
}

// Captures are the samples the design lists as missing: OpenAI's speech stream in SSE (stream_format
// sse, which openai.audio_speech does not read or write) and Zhipu's TTS stream (stream true, which
// zhipu.audio_speech refuses): both documented as fields, neither as answers.
var Captures = []Capture{
	{Provider: "openai", Dialect: "openai.audio_speech", Name: "speech_sse", Member: "stream_format", Value: json.RawMessage(`"sse"`)},
	{Provider: "zhipu", Dialect: "zhipu.audio_speech", Name: "tts_sse", Member: "stream", Value: json.RawMessage(`true`)},
}

// CaptureFor is the capture taken on a target, if any.
func CaptureFor(t Target) (Capture, bool) {
	for _, c := range Captures {
		if c.Provider == t.Provider.Key && c.Dialect == t.Dialect {
			return c, true
		}
	}
	return Capture{}, false
}

// WithMember returns a JSON object body with a top-level member set to value (replaced where present).
// The members come out sorted by name: the capture records the request it sent beside the answer.
func WithMember(body []byte, member string, value json.RawMessage) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return nil, fmt.Errorf("the request body is not a JSON object: %v", err)
	}
	m[member] = value
	return json.Marshal(m)
}

// CaptureDir is the directory captures are written to: EnvCapture made absolute; "" where it is unset.
// A directory inside the repository (root) is refused: captures hold raw answers and never go in it.
func CaptureDir(env Getenv, root string) (string, error) {
	d := env(EnvCapture)
	if d == "" {
		return "", nil
	}
	abs, err := filepath.Abs(d)
	if err != nil {
		return "", err
	}
	if root != "" {
		if r, err := filepath.Abs(root); err == nil {
			if rel, err := filepath.Rel(r, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("%s=%s is inside the repository; captures are written outside it", EnvCapture, d)
			}
		}
	}
	return abs, nil
}
