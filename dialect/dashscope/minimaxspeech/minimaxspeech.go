// Package minimaxspeech is the codec of MiniMax's speech models as Model Studio serves them on its native
// multimodal-generation API, dashscope.minimax_speech (MiniMax/speech-2.8-hd, MiniMax/speech-02-hd,
// MiniMax/speech-2.8-turbo, MiniMax/speech-02-turbo; China (Beijing) only): POST
// api/v1/services/aigc/multimodal-generation/generation (the path of dashscope.multimodal_generation, with a
// body of its own). The answer is whole by default, server-sent events with X-DashScope-SSE: enable.
//
// Read from Alibaba Cloud Model Studio's pages (2026-11-20):
//   - https://help.aliyun.com/zh/model-studio/minimax-synchronous-speech-synthesis-api (the reference)
//   - https://help.aliyun.com/zh/model-studio/non-realtime-tts-user-guide (the guide: the workspace host,
//     the models)
//   - https://help.aliyun.com/zh/model-studio/voice-cloning-user-guide (cloning a voice: voice management,
//     no codec here; a cloned voice is used by its voice_id)
//
// The request is {"model", "input": {...}}; every field is in input:
//
//   - text (required): Text.
//   - voice_setting (required) {voice_id, speed, vol, pitch, emotion, text_normalization, latex_read}:
//     voice_id a voice by id (Voice.Ref; system and cloned voices alike, so Custom is not set), speed the
//     neutral Speed; the rest stays in Extra (input.voice_setting), written back in place.
//   - timbre_weights [{voice_id, weight}] (up to 4): a voice mix (Voice.Mix), with voice_setting.voice_id
//     left empty as the page says ("若需要设置混合音色，请设置 timbre_weights 参数，本参数设置为空值"); a
//     mix beside a voice id, or with members of its own, stays in Extra as it came.
//   - audio_setting {sample_rate, bitrate, format, channel, force_cbr}: format mp3 (default) | pcm | flac
//     | wav the neutral Output's container and codec through the table below (the page says no more of a
//     value than its word); sample_rate (32000 default), bitrate (128000 default; the page writes "kbps"
//     beside the values 32000 ... 256000, which are bits per second, and says it is taken only for mp3)
//     and channel (1 default) the Output's own; force_cbr stays in Extra.
//   - output_format hex (default) | url: Deliver data | url ("only in non-streaming": a stream is hex).
//   - stream_options (exclude_aggregated_audio), pronunciation_dict, language_boost (its words are not
//     BCP-47 tags: the neutral Language is not representable), voice_modify, subtitle_enable, aigc_watermark
//     and any other member stay in Extra (input), written back in place.
//
// Subtitles: the request takes subtitle_enable, but the answer's fields leave the subtitles' place
// unstated (no member of the answer carries them): Timestamps are unrepresentable, and subtitle_enable
// stays in Extra.
//
// The answer: {"output": {"base_resp": {status_code, status_msg}, "data": {"audio" (hex), "status", ...},
// "extra_info": {audio_length (ms), audio_sample_rate, audio_size, bitrate, audio_format, audio_channel,
// invisible_character_ratio, usage_characters, word_count}, "trace_id"}, "usage": {"characters",
// "count"}, "request_id"}. data.audio is the neutral Audio's bytes; extra_info's audio_format (mp3, pcm,
// flac, through the table), audio_sample_rate, audio_channel and bitrate the neutral Format;
// audio_length the exact Seconds. Usage is the usage object ("本次请求的计费用量"): characters ("输入文本的
// 字符数") Units["text_in_characters"], count (the cloned voice's one-time unlock charge, "首次使用复刻
// 音色合成语音会返回此字段，值为 1") Units["voices_created"], both exact from their literals; Raw is the
// object. An amount that is no number (a string, a negative number), and an audio_length that is no
// count of milliseconds, are left out (no Units key, no Seconds), named in the usage's Unread
// (output.extra_info.audio_length from the answer's top; a usage holding only it where the answer carries
// none) and written back as they came; the usage is partial, never unreadable for them. extra_info's
// usage_characters and the other members stay in Extra. base_resp with a status_code
// other than 0 reports an error inside a 200 answer: DecodeResponse returns it, with the kind of its
// MiniMax code (the page lists 1000, 1001, 1002, 1004, 1039, 1042, 2013). A DashScope error body
// ({"request_id", "code", "message"}) is the error of a failed call.
//
// The stream is DashScope's server-sent events (id, event:result, :HTTP_STATUS, data, as
// https://help.aliyun.com/zh/model-studio/qwen-api-via-dashscope frames them; an event named error ends
// it). Each event's data is the answer's object: data.status 1 while synthesizing, with the next audio
// chunk (hex), 2 at the end, whose data.audio is "the complete audio, the hex data of all chunks
// before joined" unless stream_options.exclude_aggregated_audio, when it is the empty string; the page
// shows the last event only. Decoding: the start event's format is the first event's extra_info where it
// carries one, else the asked audio_setting through the table with the documented defaults; each chunk's
// hex is decoded once into a buffer reused for every event; the event of status 2 is the end (usage, the
// exact Seconds and the format extra_info states), its aggregate audio skipped (it repeats what was sent)
// unless no audio came before it. The input ending before the event of status 2 is truncated. Encoding:
// audio as events of status 1 ({"output": {"base_resp", "data": {"audio", "status": 1}}}), the end as the
// event of status 2 with data.audio "" (the exclude_aggregated_audio form: the encoder keeps no copy of
// the audio, so writing it after audio was written is the loss aggregated_audio, refused unless allowed),
// extra_info and usage.
//
// Passthrough: each event is scanned once; a chunk's hex is Facts.Media (MediaEncoding hex), the aggregate
// is not; the usage object is the usage (final on the event of status 2). Nothing in an answer names the
// model.
//
// Not documented: what data.audio holds with output_format url (the page says only that the result is
// returned as a URL valid for 24 hours): a data.audio that is not hex is kept in Extra as it came, read
// neither as audio nor as a link. Where the subtitles of subtitle_enable come. On which events extra_info
// comes besides the last. A request id header (the id is in the body; the page points to the trace_id).
package minimaxspeech

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.minimax_speech"
	Path = "api/v1/services/aigc/multimodal-generation/generation"
)

// MiniMaxSpeech is MiniMax speech synthesis on Model Studio (dashscope.minimax_speech).
var MiniMaxSpeech = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

// DecodeUsage reads a usage object as the response and stream decoders do (readUsage,
// wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	o, err := dsapi.ParseUsage(Name, raw)
	if err != nil {
		return nil, "", err
	}
	return readUsage(o, raw), "", nil
}

var (
	_ wire.SpeechCodec   = codec{}
	_ wire.SpeechStreams = codec{}
	_ wire.Patcher       = codec{}
	_ wire.AudioBodies   = codec{}
	_ wire.FieldPaths    = codec{}
)

// Formats is audio_setting.format's documented values, described by the registry words of the same name.
var Formats = wire.RegistryAudioFormats([2]string{"mp3", "mp3"}, [2]string{"pcm", "pcm"}, [2]string{"flac", "flac"}, [2]string{"wav", "wav"})

// Documented defaults.
const (
	DefaultFormat     = "mp3"
	DefaultSampleRate = 32000
	DefaultBitrate    = 128000
	DefaultChannels   = 1
)

func formatOf(v string) (neutral.AudioFormat, bool) { return wire.AudioFormatValueOf(v, Formats) }

func (codec) Name() string { return Name }

// RequestIDHeader: the page names no response header carrying the request id (it is in the body).
func (codec) RequestIDHeader() string { return "" }

// FieldPaths are the fields whose defaults the reference states: audio_setting's format (as the format
// it describes), sample rate, bitrate and channel, and voice_setting.speed.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "input.audio_setting.format", Format: true, Value: wire.OutputFormatValue(formatOf)},
	{Path: "output.sample_rate", Field: "input.audio_setting.sample_rate", Format: true},
	{Path: "output.bitrate", Field: "input.audio_setting.bitrate", Format: true},
	{Path: "output.channels", Field: "input.audio_setting.channel", Format: true},
	{Path: "speed", Field: "input.voice_setting.speed"},
}

// parts is the part of a requested format the format value has to describe: the sample rate, channel
// count and bitrate have fields of their own.
func parts(o neutral.AudioFormat) neutral.AudioFormat {
	o.SampleRate, o.Channels, o.Bitrate = nil, nil, nil
	return o
}

// pick is the format value for a requested output: "" where it states no container, codec or layout (the
// API's default); fit AudioFitNone where no value fits.
func pick(o neutral.AudioFormat, m *catalog.Model) (string, wire.AudioFit, bool) {
	f := parts(o)
	if f.IsZero() {
		return "", wire.AudioFitExact, false
	}
	x, fit, amb := wire.PickAudioFormat(f, wire.OutputAudioFormats(m, Formats))
	if fit == wire.AudioFitNone {
		return "", fit, false
	}
	return x.Value, fit, amb
}

// asked is the format a request fixes: its own parts, filled from the description of the value sent (the
// default where none is) and the documented defaults of sample rate, channel and (for mp3) bitrate.
func asked(r *neutral.SpeechRequest, m *catalog.Model) neutral.AudioFormat {
	v, fit, _ := pick(r.Output, m)
	if fit == wire.AudioFitNone {
		return r.Output
	}
	if v == "" {
		v = DefaultFormat
		if s, ok := keptAudio(r.Extra, "format"); ok {
			v = s
		}
	}
	f := r.Output
	if g, ok := wire.AudioFormatValueOf(v, wire.OutputAudioFormats(m, Formats)); ok {
		f = f.Fill(g)
	}
	if f.SampleRate == nil {
		n := DefaultSampleRate
		f.SampleRate = &n
	}
	if f.Channels == nil {
		n := DefaultChannels
		f.Channels = &n
	}
	if f.Bitrate == nil && v == "mp3" {
		n := DefaultBitrate
		f.Bitrate = &n
	}
	return f
}

// keptAudio is a string member of the audio_setting the request keeps in Extra.
func keptAudio(x neutral.Extra, name string) (string, bool) {
	in, ok := x.Of(Name)["input"]
	if !ok {
		return "", false
	}
	as, ok := jsonscan.Find(in, "audio_setting")
	if !ok {
		return "", false
	}
	v, ok := jsonscan.Find(as, name)
	if !ok {
		return "", false
	}
	return jsonscan.String(v)
}

// ---------------------------------------------------------------- check

// takes are the request fields the body carries (or the checks below report themselves).
var takes = []string{"model", "text", "voice", "speed", "output", "timestamps", "deliver", "stream", "extra"}

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	if r.Text == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text", Message: "the text to synthesize is required"})
	}
	switch v := r.Voice; {
	case v == nil || v.Ref == nil && len(v.Mix) == 0 && v.Reference == nil:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "voice", Message: "a voice (voice_setting.voice_id or timbre_weights) is required"})
	default:
		if v.Reference != nil {
			d.Add(wire.VoiceUnrepresentable("voice.reference", false, "%s takes a voice by id or a mix of voices, not a recording", Name))
		}
		if v.ReferenceText != "" {
			d.Add(wire.VoiceUnrepresentable("voice.reference_text", false, "%s takes no recording's transcript", Name))
		}
		if v.Ref != nil && len(v.Mix) > 0 {
			d.Add(wire.VoiceUnrepresentable("voice.mix", false, "%s mixes voices with timbre_weights and voice_id left empty: with a voice by id, the mix is not sent", Name))
		}
		wire.ForeignExtra(d, "voice", v.Extra)
	}
	switch v, fit, amb := pick(r.Output, opt.Model); {
	case fit == wire.AudioFitNone:
		d.Add(wire.OutputFormatUnrepresentable("output", "no audio_setting.format of %s is the format asked for", Name))
	case fit == wire.AudioFitPartial:
		d.Note("output_format_partial", "output", "audio_setting.format %s may be the format asked for: its description leaves open a part the request states", v)
	case amb && v != "":
		d.Note("output_format_ambiguous", "output", "several audio_setting.format values fit the format asked for; %s is sent", v)
	}
	if len(r.Timestamps) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting, "%s states no place for subtitles in its answer", Name))
	}
	if r.Stream == neutral.FramingRaw || r.Stream == neutral.FramingJSONArray || r.Stream == neutral.FramingJSONObjects {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " streams server-sent events only",
			Actions: []wire.Action{wire.Set("set", wire.ImpactChangesRepresentation, "stream", neutral.FramingEvents)}})
	}
	if r.Deliver == neutral.DeliverURL && r.Stream != neutral.FramingNone {
		d.Add(wire.Unrep("field_unrepresentable", "deliver", wire.ImpactChangesRepresentation, "a stream of %s carries the audio inline (hex) only", Name))
	}
	wire.UnsentFields(d, Name, r, takes)
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// ---------------------------------------------------------------- requests

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	kept := keptInput(r.Extra)
	var b dsapi.EnvelopeBuilder
	b.Input.Set("text", r.Text)
	var ref *neutral.VoiceRef
	var mix []neutral.VoiceWeight
	if r.Voice != nil {
		ref, mix = r.Voice.Ref, r.Voice.Mix
	}
	vrest := object(kept["voice_setting"])
	if ref != nil || r.Speed != nil || vrest != nil {
		var v wirejson.Builder
		if ref != nil {
			v.Set("voice_id", ref.ID)
		}
		if r.Speed != nil {
			v.Set("speed", dsapi.Number(*r.Speed, "speed", r.Extra, Name))
		}
		v.Merge(vrest)
		b.Input.Set("voice_setting", json.RawMessage(v.Bytes()))
	}
	if len(mix) > 0 && ref == nil {
		type weight struct {
			VoiceID string `json:"voice_id"`
			Weight  int    `json:"weight"`
		}
		ws := make([]weight, len(mix))
		for i, w := range mix {
			ws[i] = weight{w.Voice.ID, w.Weight}
		}
		b.Input.Set("timbre_weights", ws)
	}
	format, fit, _ := pick(r.Output, opt.Model)
	if fit == wire.AudioFitNone {
		return nil, fmt.Errorf("%s: no audio_setting.format is the format asked for", Name)
	}
	o := r.Output
	arest := object(kept["audio_setting"])
	if format != "" || o.SampleRate != nil || o.Bitrate != nil || o.Channels != nil || arest != nil {
		var a wirejson.Builder
		if o.SampleRate != nil {
			a.Set("sample_rate", *o.SampleRate)
		}
		if o.Bitrate != nil {
			a.Set("bitrate", *o.Bitrate)
		}
		if format != "" {
			a.Set("format", format)
		}
		if o.Channels != nil {
			a.Set("channel", *o.Channels)
		}
		a.Merge(arest)
		b.Input.Set("audio_setting", json.RawMessage(a.Bytes()))
	}
	switch r.Deliver {
	case neutral.DeliverURL:
		b.Input.Set("output_format", "url")
	case neutral.DeliverData:
		b.Input.Set("output_format", "hex")
	}
	h := wire.JSONHeader()
	if r.Stream != neutral.FramingNone {
		h.Set(dsapi.SSEHeader, dsapi.Enable)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: h, Body: body.Bytes(b.Bytes(r.Model, r.Extra, Name))}, nil
}

// keptInput is the input members the request keeps in Extra.
func keptInput(x neutral.Extra) map[string]json.RawMessage { return object(x.Of(Name)["input"]) }

// object reads a kept object; nil for none.
func object(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return nil
	}
	return m
}

// DecodeRequest reads a request strictly (a member named twice is an error); members the codec does not
// read stay in Extra.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	if err := dsaudio.CheckPath(Name, w.Path, Path); err != nil {
		return nil, err
	}
	if err := dsaudio.CheckDuplicates(Name, w.Body); err != nil {
		return nil, err
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.SpeechRequest{Model: e.Model}
	if _, err := e.Input.Take("text", &r.Text); err != nil {
		return nil, fmt.Errorf("%s: text: %w", Name, err)
	}
	var ref *neutral.VoiceRef
	if raw, ok := e.Input["voice_setting"]; ok && string(raw) != "null" {
		vs, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: voice_setting: %w", Name, err)
		}
		if id, ok := vs["voice_id"]; ok {
			var s string
			if err := json.Unmarshal(id, &s); err != nil {
				return nil, fmt.Errorf("%s: voice_setting.voice_id: %w", Name, err)
			}
			if s != "" {
				ref = &neutral.VoiceRef{ID: s, Origin: Name}
				delete(vs, "voice_id")
			}
		}
		if v, ok := dsapi.TakeNumber(vs, "speed", &r.Extra, Name); ok {
			r.Speed = &v
		}
		if len(vs) > 0 {
			e.Input["voice_setting"] = mediawire.JSON(map[string]json.RawMessage(vs))
		} else {
			delete(e.Input, "voice_setting")
		}
	}
	var mix []neutral.VoiceWeight
	if raw, ok := e.Input["timbre_weights"]; ok && ref == nil && plainWeights(raw) {
		var ws []struct {
			VoiceID string `json:"voice_id"`
			Weight  int    `json:"weight"`
		}
		if err := json.Unmarshal(raw, &ws); err != nil {
			return nil, fmt.Errorf("%s: timbre_weights: %w", Name, err)
		}
		if len(ws) > 0 {
			mix = make([]neutral.VoiceWeight, len(ws))
			for i, w := range ws {
				mix[i] = neutral.VoiceWeight{Voice: neutral.VoiceRef{ID: w.VoiceID, Origin: Name}, Weight: w.Weight}
			}
			delete(e.Input, "timbre_weights")
		}
	}
	switch {
	case ref != nil:
		r.Voice = &neutral.Voice{Ref: ref}
	case mix != nil:
		r.Voice = &neutral.Voice{Mix: mix}
	}
	if raw, ok := e.Input["audio_setting"]; ok && string(raw) != "null" {
		as, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: audio_setting: %w", Name, err)
		}
		if v, ok := as["format"]; ok {
			if s, ok := jsonscan.String(v); ok {
				if f, known := formatOf(s); known {
					r.Output = parts(f)
					delete(as, "format")
				}
			}
		}
		for _, x := range []struct {
			name string
			v    **int
		}{{"sample_rate", &r.Output.SampleRate}, {"bitrate", &r.Output.Bitrate}, {"channel", &r.Output.Channels}} {
			var n int
			if ok, err := as.Take(x.name, &n); err != nil {
				return nil, fmt.Errorf("%s: audio_setting.%s: %w", Name, x.name, err)
			} else if ok {
				*x.v = &n
			}
		}
		if len(as) > 0 || r.Output.IsZero() {
			e.Input["audio_setting"] = mediawire.JSON(map[string]json.RawMessage(as))
		} else {
			delete(e.Input, "audio_setting")
		}
	}
	if raw, ok := e.Input["output_format"]; ok {
		switch string(bytes.TrimSpace(raw)) {
		case `"url"`:
			r.Deliver = neutral.DeliverURL
			delete(e.Input, "output_format")
		case `"hex"`:
			r.Deliver = neutral.DeliverData
			delete(e.Input, "output_format")
		}
	}
	if w.Headers.Get(dsapi.SSEHeader) == dsapi.Enable {
		r.Stream = neutral.FramingEvents
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

// plainWeights reports whether every timbre_weights item has exactly voice_id and weight.
func plainWeights(raw []byte) bool {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return false
	}
	for _, it := range items {
		if len(it) != 2 || it["voice_id"] == nil || it["weight"] == nil {
			return false
		}
	}
	return true
}

// Peek reads the model; the stream is the X-DashScope-SSE header.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	p, err := peek.Body(w.Body, false)
	if err != nil {
		return p, err
	}
	if w.Headers.Get(dsapi.SSEHeader) == dsapi.Enable {
		p.Stream, p.Framing = true, neutral.FramingEvents
	}
	return p, nil
}
