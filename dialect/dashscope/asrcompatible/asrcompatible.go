// Package asrcompatible is the codec of Qwen3-ASR-Flash on Model Studio's OpenAI-compatible
// chat/completions, dashscope.asr_compatible: POST chat/completions under the compatible-mode base
// (https://{WorkspaceId}.{region}.maas.aliyuncs.com/compatible-mode/v1, the legacy
// https://dashscope.aliyuncs.com/compatible-mode/v1). It is a sibling view of openai.chat_completions (the
// registry's siblings_of): the same wire, read as a transcription request. Its strict reading
// (wire.StrictDecoder) reports every member of a body the transcription view has no place for.
//
// Read from https://www.alibabacloud.com/help/en/model-studio/qwen-asr-api-reference ("OpenAI
// compatible", 2026-11-20).
//
// The request:
//
//   - messages: an optional system message first (context; the page gives it no content shape, so it is
//     kept as it came, in Extra, and Prompt has no field), then one user message whose content holds
//     exactly one item {"type": "input_audio", "input_audio": {"data": a URL or a base64 data: URL}}:
//     Audio (inline audio written as a lazy base64 data: URL).
//   - asr_options.language, one code: Languages of one; asr_options.enable_itn (default false) stays in
//     Extra.
//   - stream true: Stream events; stream_options {include_usage} stays in Extra (written when the encode
//     options ask for stream usage and the request sets none).
//   - model. Any other member is kept in Extra by DecodeRequest, and is an issue of DecodeStrict.
//
// The answer: choices[0].message.content is the transcript (Text); message.annotations
// [{"type":"audio_info", "language", "emotion"}] give Languages, kept as they came in Extra (with the
// emotion); finish_reason, id, created and object are kept in Extra; model is Model. usage:
// prompt_tokens and completion_tokens (InputTokens, OutputTokens, Reported), prompt_tokens_details
// audio_tokens and text_tokens (InputByModality audio, text), completion_tokens_details.text_tokens
// (OutputByModality text), seconds (Units audio_in_duration, exact); total_tokens stays in the usage's
// Extra. A count or a length of these that is none (a string, a negative number; a fraction of tokens)
// is left out and named in the usage's Unread, kept as it came, the others read; members not named here
// are kept whatever their values. The model gives no timings here.
//
// The stream: chat.completion.chunk events ending with data: [DONE]. The start event (TextFromText) has
// the first chunk's model (else the request's); each chunk's delta.content is a delta, its annotations a
// language event where the language changes, its usage (with include_usage, on the last chunk) a usage
// event; [DONE] ends it. Writing is append-only, through the transcript writer policies: deltas as
// chunks (the annotations known so far on each), the done event as a chunk with finish_reason "stop", then
// a usage chunk where there is usage, then [DONE]; segments have no form (transcript_segment).
//
// The page names no diarization: Diarize true is unrepresentable, Diarize false (what the model does
// anyway) noted; the audio's file name has no field (media_field_unrepresentable).
package asrcompatible

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsasr"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.asr_compatible"
	Path = "chat/completions"
)

// ASRCompatible is the DashScope Qwen3-ASR compatible-mode API (dashscope.asr_compatible).
var ASRCompatible = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

type codec struct{}

// DecodeUsage reads a usage object as the response and stream decoders do, its other members kept (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw, true)
	return u, "", err
}

var (
	_ wire.TranscriptionCodec   = codec{}
	_ wire.TranscriptionStreams = codec{}
	_ wire.Patcher              = codec{}
	_ wire.StrictDecoder        = codec{}
)

// Extra keys and private markers, under the dialect.
const (
	markSystem      = "system"
	keyASROptions   = "asr_options"
	keyAnnotations  = "annotations"
	keyFinishReason = "finish_reason"
)

func (codec) Name() string { return Name }

// RequestIDHeader: the page names none.
func (codec) RequestIDHeader() string { return "" }

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	dsasr.CheckCommon(d, Name, r)
	switch {
	case r.Audio.URL == "" && r.Audio.Data == nil && r.Audio.FileID == "":
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "audio", Message: "the audio is required"})
	case r.Audio.URL == "" && r.Audio.Data == nil:
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: Name + " takes audio by URL or as a data: URL, not by file id"})
	}
	if len(r.Languages) > 1 {
		d.Add(wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "languages",
			Message: "asr_options.language takes one language", Actions: []wire.Action{
				wire.Set("keep_first", wire.ImpactChangesGenerationControl, "languages", r.Languages[:1]),
				wire.Remove(wire.ImpactRemovesSetting, "languages")}})
	}
	if len(r.Keywords) > 0 {
		dsasr.Unrep(d, Name, "keywords", wire.ImpactChangesGenerationControl, "hot words")
	}
	dsasr.NoDiarization(d, Name, r)
	if r.Speakers != nil && r.Speakers.Count != nil {
		dsasr.Unrep(d, Name, "speakers.count", wire.ImpactRemovesSetting, "a speaker count")
	}
	if len(r.Timestamps) > 0 {
		dsasr.Unrep(d, Name, "timestamps", wire.ImpactRemovesSetting, "timings (the compatible API returns none)")
	}
	if !r.Input.IsZero() {
		dsasr.Unrep(d, Name, "input", wire.ImpactRemovesSetting, "the audio's format")
	}
	if r.Deferred {
		dsasr.Unrep(d, Name, "deferred", wire.ImpactChangesRepresentation, "a deferred answer")
	}
	if r.Stream == neutral.FramingRaw || r.Stream == neutral.FramingJSONArray {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " streams server-sent events only", Actions: []wire.Action{wire.Set("set", wire.ImpactChangesRepresentation, "stream", neutral.FramingEvents)}})
	}
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// EncodeRequest renders the request as it is.
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Audio.URL == "" && r.Audio.Data == nil {
		return nil, fmt.Errorf("%s: the audio goes by URL or inline", Name)
	}
	kept := mediawire.Wire(r.Extra, Name)
	var b wirejson.Builder
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	msgs := []byte{'['}
	if s := mediawire.Mark(r.Extra, Name, markSystem); s != "" {
		msgs = append(append(msgs, s...), ',')
	}
	msgs = append(msgs, `{"content":[{"type":"input_audio","input_audio":{"data":`...)
	msgs = dsaudio.AppendString(msgs, dsaudio.Sentinel)
	msgs = append(msgs, `}}],"role":"user"}]`...)
	b.Set("messages", json.RawMessage(msgs))
	if r.Stream != neutral.FramingNone {
		b.Set("stream", true)
		if _, set := kept["stream_options"]; !set && opt.StreamUsage != nil && *opt.StreamUsage {
			b.Set("stream_options", json.RawMessage(`{"include_usage":true}`))
		}
	}
	if len(r.Languages) > 0 || kept[keyASROptions] != nil {
		var o wirejson.Builder
		if len(r.Languages) > 0 {
			o.Set("language", r.Languages[0])
		}
		if raw, ok := kept[keyASROptions]; ok {
			if p, err := wirejson.Parse(raw); err == nil {
				o.Merge(p)
			}
		}
		b.Set("asr_options", json.RawMessage(o.Bytes()))
	}
	delete(kept, keyASROptions)
	b.Merge(kept)
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: dsaudio.MediaBody(b.Bytes(), r.Audio)}, nil
}

// reader reads a request body as the transcription view: what it places, and the members it cannot
// (issues, in the body's order).
type reader struct {
	r      *neutral.TranscriptionRequest
	issues []wire.Issue
}

func (rd *reader) issue(path, format string, a ...any) {
	rd.issues = append(rd.issues, wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect,
		Path: path, Message: fmt.Sprintf(format, a...)})
}

// read reads the body; strict: members the view does not model are issues rather than Extra.
func read(body []byte, strict bool) (*neutral.TranscriptionRequest, []wire.Issue, error) {
	if err := dsaudio.CheckDuplicates(Name, body); err != nil {
		return nil, nil, err
	}
	rd := &reader{r: &neutral.TranscriptionRequest{}}
	r := rd.r
	var inner error
	_, err := jsonscan.Each(body, 0, func(m jsonscan.Member) bool {
		v := body[m.Start:m.End]
		name := m.Name()
		switch name {
		case "model":
			s, ok := jsonscan.String(v)
			if !ok {
				inner = fmt.Errorf("%s: model is not a string", Name)
				return false
			}
			r.Model = s
		case "messages":
			inner = rd.messages(v)
		case "stream":
			switch string(v) {
			case "true":
				r.Stream = neutral.FramingEvents
			case "false", "null":
				r.Extra.Set(Name, name, json.RawMessage(v))
			default:
				inner = fmt.Errorf("%s: stream is not a boolean", Name)
			}
		case "stream_options":
			r.Extra.Set(Name, name, json.RawMessage(v))
			if strict {
				o, err := wirejson.Parse(v)
				if err != nil {
					inner = fmt.Errorf("%s: stream_options: %w", Name, err)
					return false
				}
				for _, k := range mediawire.SortedKeys(o) {
					if k != "include_usage" {
						rd.issue("stream_options."+k, "the transcription view has no place for stream_options.%s", k)
					}
				}
			}
		case "asr_options":
			o, err := wirejson.Parse(v)
			if err != nil {
				inner = fmt.Errorf("%s: asr_options: %w", Name, err)
				return false
			}
			if raw, ok := o["language"]; ok {
				s, ok := jsonscan.String(raw)
				if !ok {
					inner = fmt.Errorf("%s: asr_options.language is not a string", Name)
					return false
				}
				r.Languages = []string{s}
				delete(o, "language")
			}
			if strict {
				for _, k := range mediawire.SortedKeys(o) {
					if k != "enable_itn" {
						rd.issue("asr_options."+k, "the transcription view has no place for asr_options.%s", k)
					}
				}
			}
			if len(o) > 0 {
				b, _ := json.Marshal(map[string]json.RawMessage(o))
				r.Extra.Set(Name, name, b)
			}
		default:
			if strict {
				rd.issue(name, "the transcription view has no place for %s", name)
			}
			r.Extra.Set(Name, name, json.RawMessage(v))
		}
		return inner == nil
	})
	if inner != nil {
		return nil, nil, inner
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", Name, err)
	}
	return r, rd.issues, nil
}

// messages reads the conversation: an optional system message, then one user message of one input_audio
// item; anything else is an issue.
func (rd *reader) messages(v []byte) error {
	var msgs []json.RawMessage
	if err := json.Unmarshal(v, &msgs); err != nil {
		return fmt.Errorf("%s: messages: %w", Name, err)
	}
	user := -1
	for i, m := range msgs {
		p := "messages[" + strconv.Itoa(i) + "]"
		switch role(m) {
		case "system":
			if i != 0 || len(msgs) < 2 {
				rd.issue(p, "a system message comes first, before the audio")
				continue
			}
			mediawire.SetMark(&rd.r.Extra, Name, markSystem, string(m))
		case "user":
			if user >= 0 {
				rd.issue(p, "the transcription view takes one user message")
				continue
			}
			user = i
			rd.user(p, m)
		default:
			rd.issue(p, "the transcription view takes a system message and one user message")
		}
	}
	if user < 0 {
		rd.issue("messages", "no user message holds the audio")
	}
	return nil
}

// user reads the user message.
func (rd *reader) user(p string, raw []byte) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		rd.issue(p, "the message is not an object")
		return
	}
	var content []json.RawMessage
	if _, err := o.Take("content", &content); err != nil || len(content) != 1 {
		rd.issue(p+".content", "the content holds exactly one input_audio item")
		return
	}
	delete(o, "role")
	for _, k := range mediawire.SortedKeys(o) {
		rd.issue(p+"."+k, "the transcription view has no place for %s", k)
	}
	var item struct {
		Type       string `json:"type"`
		InputAudio *struct {
			Data string `json:"data"`
		} `json:"input_audio"`
	}
	if json.Unmarshal(content[0], &item) != nil || item.Type != "input_audio" || item.InputAudio == nil || item.InputAudio.Data == "" {
		rd.issue(p+".content[0]", "the content holds exactly one input_audio item")
		return
	}
	n := 0
	_, _ = jsonscan.Each(content[0], 0, func(jsonscan.Member) bool { n++; return true })
	if n != 2 {
		rd.issue(p+".content[0]", "the input_audio item has members besides type and input_audio")
	}
	rd.r.Audio = dataurl.Parse(item.InputAudio.Data)
}

func role(raw []byte) string {
	v, _ := jsonscan.Find(raw, "role")
	s, _ := jsonscan.String(bytes.TrimSpace(v))
	return s
}

// DecodeRequest reads a request strictly (a member named twice is an error); top-level members the view
// does not model stay in Extra; a conversation it cannot place is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	if err := dsaudio.CheckPath(Name, w.Path, Path); err != nil {
		return nil, err
	}
	r, issues, err := read(w.Body, false)
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		return nil, fmt.Errorf("%s: %s: %s", Name, issues[0].Path, issues[0].Message)
	}
	return r, nil
}

// DecodeStrict reads a body as the transcription view: every member it does not model (tools, other
// generation settings, more messages, more content items) is an issue, in the body's order.
func (codec) DecodeStrict(w *wire.Inbound) ([]wire.Issue, error) {
	_, issues, err := read(w.Body, true)
	return issues, err
}

// Peek reads the model and stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	p, err := peek.Body(w.Body, true)
	if p.Stream {
		p.Framing = neutral.FramingEvents
	}
	return p, err
}

// ---------------------------------------------------------------- answers

func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	resp := &neutral.TranscriptionResponse{Origin: Name, Model: o.String("model")}
	var cs []json.RawMessage
	if _, err := o.Take("choices", &cs); err != nil {
		return nil, fmt.Errorf("%s response: choices: %w", Name, err)
	}
	if len(cs) != 1 {
		return nil, fmt.Errorf("%s response: %d choices; the answer has one", Name, len(cs))
	}
	ch, err := wirejson.Parse(cs[0])
	if err != nil {
		return nil, fmt.Errorf("%s response: choice: %w", Name, err)
	}
	if v, ok := ch.TakeRaw("finish_reason"); ok {
		resp.Extra.Set(Name, keyFinishReason, v)
	}
	msg, err := wirejson.Parse(ch["message"])
	if err != nil {
		return nil, fmt.Errorf("%s response: message: %w", Name, err)
	}
	resp.Text = msg.String("content")
	if v, ok := msg.TakeRaw("annotations"); ok && string(v) != "null" {
		resp.Languages = annotationLanguages(v)
		resp.Extra.Set(Name, keyAnnotations, v)
	}
	if raw, ok := o.TakeRaw("usage"); ok && string(raw) != "null" {
		if resp.Usage, err = decodeUsage(raw, true); err != nil {
			return nil, err
		}
	}
	mediawire.Keep(&resp.Extra, Name, o.Rest())
	return resp, nil
}

// annotationLanguages reads the language of the audio_info annotations.
func annotationLanguages(raw []byte) []string {
	var as []struct {
		Type     string `json:"type"`
		Language string `json:"language"`
	}
	if json.Unmarshal(raw, &as) != nil {
		return nil
	}
	var out []string
	for _, a := range as {
		if a.Type == "audio_info" && a.Language != "" {
			out = append(out, a.Language)
		}
	}
	return out
}

func annotations(x neutral.Extra, languages []string) json.RawMessage {
	if raw, ok := x.Of(Name)[keyAnnotations]; ok && equal(annotationLanguages(raw), languages) {
		return raw
	}
	if len(languages) == 0 {
		return nil
	}
	b := append([]byte(`[{"type":"audio_info","language":`), mediawire.JSON(languages[0])...)
	return append(b, `}]`...)
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// decodeUsage reads a usage object (see the package doc); keep: its other members go in the usage's
// Extra. Only a usage that is not one JSON object is an error.
func decodeUsage(raw []byte, keep bool) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s usage: %w", Name, err)
	}
	u := &neutral.Usage{Raw: raw}
	dsapi.ReadCount(u, o, "prompt_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	dsapi.ReadCount(u, o, "completion_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	// seconds is typed integer (https://www.alibabacloud.com/help/en/model-studio/qwen-asr-api-reference,
	// "OpenAI compatible"): a fraction (5.0 too) is no count; read, its text is the exact amount
	if raw, ok := o["seconds"]; ok {
		if _, _, ok := jsonscan.Count(raw); !ok {
			u.AddUnread("seconds", raw, audioIn)
		} else if v, ok := dsapi.ReadDecimal(u, o, "seconds", audioIn); ok {
			u.Units = map[string]neutral.Decimal{"audio_in_duration": v}
		}
	}
	details(u, o, "prompt_tokens_details", &u.InputByModality, neutral.UsageInputByModality, promptModalities)
	details(u, o, "completion_tokens_details", &u.OutputByModality, neutral.UsageOutputByModality, completionModalities)
	if keep {
		mediawire.Keep(&u.Extra, Name, o.Rest())
	}
	return u, nil
}

// audioIn is the count the audio's seconds are.
var audioIn = neutral.CountIn(neutral.UsageUnits, "audio_in_duration")

// promptModalities and completionModalities are the modalities of the details objects' counts, each a
// member <modality>_tokens; the names are where the counts are.
var (
	promptModalities = [][2]string{
		{"audio", "prompt_tokens_details.audio_tokens"}, {"text", "prompt_tokens_details.text_tokens"}}
	completionModalities = [][2]string{{"text", "completion_tokens_details.text_tokens"}}
)

// details reads the modality counts of the details object member of o into by; the members it does not
// read stay in o's member as they came. A details object that is not one (and not null) holds no count
// that can be read: it is named in Unread itself, kept as it came.
func details(u *neutral.Usage, o wirejson.Object, member string, by *map[string]int, m neutral.UsageMap, modalities [][2]string) {
	raw, ok := o[member]
	if !ok || jsonscan.IsNull(raw) {
		return
	}
	d, err := wirejson.Parse(raw)
	if err != nil {
		u.AddUnread(member, raw, neutral.UsageCount{}) // it stands for no one count
		return
	}
	read := false
	for _, mo := range modalities {
		var n int
		if dsapi.ReadCount(u, d, mo[1], &n, neutral.CountIn(m, mo[0])) {
			if *by == nil {
				*by = map[string]int{}
			}
			(*by)[mo[0]] = n
			read = true
		}
	}
	switch {
	case len(d) == 0:
		delete(o, member)
	case read: // the members left, without the counts read away
		o[member] = mustObject(d)
	}
}

// appendUsage appends the usage object decodeUsage reads: a details object's members it does not read
// are written beside its counts as they came. Only the counts the usage states are written. No member is required: the
// page (qwen-asr-api-reference, "OpenAI compatible", checked 2026-11-22) marks no response member
// required, so a count the usage does not state is left out and no loss is raised.
func appendUsage(b []byte, u *neutral.Usage) []byte {
	kept := u.Extra.Of(Name)
	var o wirejson.Builder
	if u.States(neutral.CountOf(neutral.UsageOutputTokens)) {
		o.Set("completion_tokens", u.OutputTokens)
	}
	if t, ok := u.OutputByModality["text"]; ok {
		var d wirejson.Builder
		d.Set("text_tokens", t)
		d.Merge(keptObject(kept["completion_tokens_details"]))
		o.Set("completion_tokens_details", json.RawMessage(d.Bytes()))
	}
	if u.States(neutral.CountOf(neutral.UsageInputTokens)) {
		o.Set("prompt_tokens", u.InputTokens)
	}
	a, hasA := u.InputByModality["audio"]
	t, hasT := u.InputByModality["text"]
	if hasA || hasT {
		var d wirejson.Builder
		if hasA {
			d.Set("audio_tokens", a)
		}
		if hasT {
			d.Set("text_tokens", t)
		}
		d.Merge(keptObject(kept["prompt_tokens_details"]))
		o.Set("prompt_tokens_details", json.RawMessage(d.Bytes()))
	}
	if s, ok := u.Units["audio_in_duration"]; ok {
		o.Set("seconds", json.RawMessage(s))
	}
	o.Merge(kept)
	return append(b, o.Bytes()...)
}

// keptObject is the members of a kept object; nil where it is none.
func keptObject(raw json.RawMessage) wirejson.Object {
	if raw == nil {
		return nil
	}
	o, _ := wirejson.Parse(raw)
	return o
}

func mustObject(o wirejson.Object) json.RawMessage {
	b, err := json.Marshal(map[string]json.RawMessage(o))
	if err != nil {
		panic(err)
	}
	return b
}

// EncodeResponse writes a whole answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	kept := r.Extra.Of(Name)
	var msg wirejson.Builder
	if a := annotations(r.Extra, r.Languages); a != nil {
		msg.Set("annotations", a)
	}
	msg.Set("content", r.Text)
	msg.Set("role", "assistant")
	var ch wirejson.Builder
	fr := json.RawMessage(`"stop"`)
	if v, ok := kept[keyFinishReason]; ok {
		fr = v
	}
	ch.Set("finish_reason", fr)
	ch.Set("index", 0)
	ch.Set("message", json.RawMessage(msg.Bytes()))
	var b wirejson.Builder
	b.Set("choices", json.RawMessage("["+string(ch.Bytes())+"]"))
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	if r.Usage != nil {
		b.Set("usage", json.RawMessage(appendUsage(nil, r.Usage)))
	}
	rest := map[string]json.RawMessage{}
	for k, v := range kept {
		if k != keyAnnotations && k != keyFinishReason {
			rest[k] = v
		}
	}
	if _, ok := rest["object"]; !ok {
		rest["object"] = json.RawMessage(`"chat.completion"`)
	}
	b.Merge(rest)
	w := wire.JSONResponse(b.Bytes())
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

// EncodeError writes the compatible endpoints' error shape, {"error": {...}}.
func (codec) EncodeError(e *neutral.Error) *wire.Response { return encodeError(e) }
