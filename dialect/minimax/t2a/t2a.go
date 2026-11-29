// Package t2a is the codec of MiniMax's synchronous text to speech, minimax.t2a: POST v1/t2a_v2 (relative
// to https://api.minimax.io, or https://api.minimax.cn on the China site, the same dialect) makes speech
// with the speech-2.8, 2.6, 02 and 01 models (hd and turbo), answered whole as JSON or, with stream, as
// server-sent events.
//
// The request: text is the neutral Text; voice_setting.voice_id a voice by id (Voice.Ref), timbre_weights
// a voice mix (Voice.Mix: voice_id and weight; the page leaves voice_id empty for a mix, so a mix beside a
// voice by id is not sent, and reported); voice_setting.speed the neutral Speed; audio_setting's
// format the neutral Output's container and codec through the table of mmspeech.Formats (mp3, pcm, flac,
// wav, pcmu_raw, pcmu_wav, opus; the default mp3), its sample_rate, bitrate and channel the Output's own;
// subtitle_enable with subtitle_type the neutral Timestamps (sentence: ["sentence"]; word and
// word_streaming: ["sentence", "word"], word_streaming kept in Extra; word timings come only within
// sentence subtitles, so a request for word timings alone is sent as subtitle_type word and noted); output_format url or hex the
// neutral Deliver; stream the events framing. The rest of voice_setting (vol, pitch, emotion,
// text_normalization, latex_read) and of audio_setting (force_cbr), stream_options
// (exclude_aggregated_audio), pronunciation_dict, language_boost (its words are not BCP-47 tags: the
// neutral Language is not representable), text_normalization_mode, voice_modify and any member the codec
// does not know stay in Extra under the dialect's name.
//
// A whole answer: data {audio (hex), status, subtitle_file (a link to a JSON subtitle file)}, extra_info
// {audio_length (ms), audio_sample_rate, audio_size, bitrate, audio_format, audio_channel,
// invisible_character_ratio, usage_characters, usage_voice_count, word_count, norm_text_char_count},
// trace_id, base_resp. audio is the neutral Audio's bytes; audio_format (through the table),
// audio_sample_rate, audio_channel and bitrate the neutral Format; audio_length the exact Seconds;
// subtitle_file the Subtitles link. Usage: usage_characters ("Number of billable characters") is
// Units["text_in_characters"] and usage_voice_count ("Number of voices billed in this request (a voice is
// charged on its first use)") Units["voices_created"], both from their literals; Raw is extra_info.
// base_resp reports an error inside a 200 answer (status_code other than 0): DecodeResponse returns it,
// with the kind of its MiniMax code.
//
// A stream is data lines of the same object: data.status 1 while synthesizing, 2 when complete; the
// chunk of status 2 carries extra_info and, unless stream_options.exclude_aggregated_audio, the whole audio
// again (the aggregate); with subtitles, a chunk's data.subtitle is the subtitle of a segment (on the last
// audio chunk of the segment; with word_streaming, the segment so far on every chunk, which a later
// version with the same text_begin replaces) and the last chunk's data.subtitles all of them. Decoding:
// the start event's format is the first chunk's extra_info where it carries one, else the asked
// audio_setting through the table (wire.StreamContext.Request, a *neutral.SpeechRequest); each audio
// chunk's hex is decoded once into a buffer reused for every event (SpeechEvent.Audio is valid until the
// next Next); a subtitle is a timing event (a Segment with ID s0, s1, ... by text_begin, a version with
// the same text_begin as the one before a new Revision of it; its words, times in seconds; text_begin,
// text_end, word_begin and word_end kept in Extra); the chunk of status 2 is the end event (usage, exact
// Seconds and the format extra_info states), its aggregate audio and aggregate subtitles skipped — they
// repeat what was sent — except where nothing was sent before them (a stream of one chunk), when they
// are the next bytes. A base_resp with a code other than 0 is an error event. The input ending before
// the chunk of status 2 is truncated. Encoding: audio as chunks of status 1 (hex), a timing event's
// segment as the data.subtitle of the audio chunk before it, the end as the chunk of status 2 with
// extra_info and the subtitles written; the aggregate audio is not written (the encoder keeps no copy of
// the audio): the loss aggregated_audio, refused unless allowed, where any audio was written. An error is
// a chunk with its base_resp.
//
// Passthrough (wire.Patcher): each chunk is scanned once; an audio chunk's hex is Facts.Media
// (MediaEncoding hex), the aggregate is not; the chunk of status 2 carries the final usage (extra_info,
// where patch members are added). Nothing in an answer names the model.
//
// Not documented: what data.audio holds with output_format url (the page says only that a URL valid for
// 24 hours is returned): a data.audio that is not hex is kept in Extra as it came, read neither as audio
// nor as a link. The order of the stream's chunks: the international page's stream example lists the
// chunk of status 2 first, the China page's last, and neither says on which chunk extra_info comes
// besides the last. The shape of data with exclude_aggregated_audio (the encoder writes the last chunk's
// data without audio). A request id header (the error code page asks for the Trace_id header).
//
// Sources (read 2026-11-20): https://platform.minimax.io/docs/api-reference/speech-t2a-http (its OpenAPI
// document https://platform.minimax.io/docs/api-reference/speech/t2a/api/openapi.json),
// https://platform.minimax.cn/docs/api-reference/speech-t2a-http ,
// https://platform.minimax.io/docs/guides/speech-t2a-websocket (endpoints),
// https://platform.minimax.io/docs/api-reference/errorcode .
package t2a

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmspeech"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "minimax.t2a"
	// Path is relative to https://api.minimax.io (https://api.minimax.cn).
	Path = "v1/t2a_v2"
)

// T2A is the MiniMax synchronous text to speech API (minimax.t2a).
var T2A = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

var (
	_ wire.SpeechCodec   = codec{}
	_ wire.SpeechStreams = codec{}
	_ wire.Patcher       = codec{}
	_ wire.AudioBodies   = codec{}
	_ wire.FieldPaths    = codec{}
)

const title = "MiniMax text to speech"

var fields = mmspeech.Fields{Origin: Name, SampleRate: "sample_rate", Mix: true}

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

// FieldPaths are the request fields whose defaults the dialect's definition states: audio_setting's
// format (as the format it describes), sample rate, bitrate and channel, and voice_setting.speed.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "audio_setting.format", Format: true, Value: mmspeech.FormatValue},
	{Path: "output.sample_rate", Field: "audio_setting.sample_rate", Format: true, Value: mmspeech.IntValue},
	{Path: "output.bitrate", Field: "audio_setting.bitrate", Format: true, Value: mmspeech.IntValue},
	{Path: "output.channels", Field: "audio_setting.channel", Format: true, Value: mmspeech.IntValue},
	{Path: "speed", Field: "voice_setting.speed", Value: mmspeech.FloatValue},
}

// takes are the request fields the body carries (or the codec checks itself).
var takes = []string{"model", "text", "voice", "speed", "output", "timestamps", "deliver", "stream", "extra"}

// CheckRequest states the dialect's rules: the text is required; a voice is chosen by id or by a mix of
// voices, never by a recording; the format is one audio_setting.format describes; timings are sentence or
// word; the stream is the dialect's events; what the body has no field for is not representable.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Text == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text", Message: title + " requires the text"})
	}
	if v := r.Voice; v != nil {
		if v.Reference != nil {
			d.Add(wire.VoiceUnrepresentable("voice.reference", true, "%s takes a voice by id or a mix of voices, not a recording", title))
		}
		if v.ReferenceText != "" {
			d.Add(wire.VoiceUnrepresentable("voice.reference_text", true, "%s takes a voice by id or a mix of voices, not a recording's transcript", title))
		}
		if v.Ref != nil && len(v.Mix) > 0 {
			d.Add(wire.VoiceUnrepresentable("voice.mix", true, "%s mixes voices with timbre_weights and voice_id left empty: with a voice by id, the mix is not sent", title))
		}
		// the body has no place for a voice's members of any dialect
		wire.ForeignExtra(d, "voice", v.Extra)
	}
	mmspeech.CheckOutput(r.Output, opt.Model, d, title)
	for _, t := range r.Timestamps {
		if t != "sentence" && t != "word" {
			d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting, "%s gives sentence and word timings only", title))
			break
		}
	}
	if slices.Contains(r.Timestamps, "word") && !slices.Contains(r.Timestamps, "sentence") {
		d.Note("timestamps_with_sentences", "timestamps", "subtitle_type word gives sentence subtitles with their words' timings: the answer has sentence timings too")
	}
	if r.Stream != neutral.FramingNone && r.Stream != neutral.FramingEvents {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactChangesRepresentation, "%s streams server-sent events only", title))
	}
	wire.UnsentFields(d, title, r, takes)
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	x := r.Extra.Of(Name)
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("text", r.Text)
	if r.Stream == neutral.FramingEvents {
		b.Set("stream", true)
	}
	fields.WriteVoice(&b, r)
	format, _, _ := mmspeech.Pick(r.Output, opt.Model)
	fields.WriteAudio(&b, r, format)
	if len(r.Timestamps) > 0 {
		b.Set("subtitle_enable", true)
		typ := "sentence"
		if slices.Contains(r.Timestamps, "word") {
			typ = "word"
		}
		if _, kept := x["subtitle_type"]; !kept && (typ != "sentence" || mediawire.Mark(r.Extra, Name, "subtitle_type") != "-") {
			b.Set("subtitle_type", typ)
		}
	}
	switch r.Deliver {
	case neutral.DeliverURL:
		b.Set("output_format", "url")
	case neutral.DeliverData:
		b.Set("output_format", "hex")
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
}

// DecodeRequest reads a request; a member named twice is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	o, err := mmspeech.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.SpeechRequest{}
	for _, f := range []struct {
		name string
		v    *string
	}{{"model", &r.Model}, {"text", &r.Text}} {
		if _, err := o.Take(f.name, f.v); err != nil {
			return nil, fmt.Errorf("%s request: %s: %w", Name, f.name, err)
		}
	}
	if raw, ok := o["stream"]; ok && string(raw) == "true" {
		delete(o, "stream")
		r.Stream = neutral.FramingEvents
	}
	if err := fields.ReadVoice(o, r); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	if err := fields.ReadAudio(o, r); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	if raw, ok := o["subtitle_enable"]; ok && string(raw) == "true" {
		typ, hasType := o["subtitle_type"]
		var t string
		if hasType {
			if err := json.Unmarshal(typ, &t); err != nil {
				return nil, fmt.Errorf("%s request: subtitle_type: %w", Name, err)
			}
		}
		switch {
		case !hasType:
			r.Timestamps = []string{"sentence"}
			mediawire.SetMark(&r.Extra, Name, "subtitle_type", "-")
		case t == "sentence":
			r.Timestamps = []string{"sentence"}
			delete(o, "subtitle_type")
		case t == "word":
			r.Timestamps = []string{"sentence", "word"}
			delete(o, "subtitle_type")
		case t == "word_streaming":
			r.Timestamps = []string{"sentence", "word"} // subtitle_type stays in Extra
		}
		if r.Timestamps != nil {
			delete(o, "subtitle_enable")
		}
	}
	if raw, ok := o["output_format"]; ok {
		switch string(raw) {
		case `"url"`:
			r.Deliver = neutral.DeliverURL
			delete(o, "output_format")
		case `"hex"`:
			r.Deliver = neutral.DeliverData
			delete(o, "output_format")
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// Peek reads the model and the stream flag.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return peek.Body(w.Body, true) }

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, true)
}

// DecodeResponse reads a whole answer; a base_resp reporting an error is returned as the error.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := mmspeech.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if e := mmwire.Failed(Name, w.Status, o["base_resp"]); e != nil {
		return nil, e
	}
	r := &neutral.SpeechResponse{Origin: Name}
	if raw, ok := o.TakeRaw("data"); ok && string(raw) != "null" {
		do, err := mmspeech.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s response: data: %w", Name, err)
		}
		if a, ok := do["audio"]; ok {
			if h, ok := hexString(a); ok {
				if r.Audio.Data, err = hex.AppendDecode(nil, h); err != nil {
					return nil, fmt.Errorf("%s response: data.audio: %w", Name, err)
				}
				delete(do, "audio")
			}
		}
		var link string
		if ok, err := do.Take("subtitle_file", &link); err != nil {
			return nil, fmt.Errorf("%s response: data.subtitle_file: %w", Name, err)
		} else if ok {
			r.Subtitles = &neutral.Media{URL: link}
		}
		r.Extra.Set(Name, "@data", mediawire.JSON(do))
	}
	if raw, ok := o.TakeRaw("extra_info"); ok && string(raw) != "null" {
		info, err := readInfo(raw)
		if err != nil {
			return nil, fmt.Errorf("%s response: extra_info: %w", Name, err)
		}
		r.Format, r.Seconds, r.Usage = info.format, info.seconds, info.usage
		r.Extra.Set(Name, "@extra_info", mediawire.JSON(info.rest))
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// hexString is the text of a JSON string that is all hex digits (an even number of them); ok false for
// any other value.
func hexString(v []byte) ([]byte, bool) {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return nil, false
	}
	h := v[1 : len(v)-1]
	if len(h)%2 != 0 {
		return nil, false
	}
	for _, c := range h {
		if !isHex(c) {
			return nil, false
		}
	}
	return h, true
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// info is what extra_info says.
type info struct {
	format  neutral.AudioFormat
	seconds *neutral.Decimal
	usage   *neutral.Usage
	rest    map[string]json.RawMessage // the members not read into the above
}

// readInfo reads extra_info: the format, audio_length as exact seconds, the billed characters and voices as
// usage (Raw the object), and the members left. A billed number written as none (audio_length not an
// integer count of milliseconds, a unit not a number of 0 or more) is left out, kept in the members left
// as it came, and named in the usage's Unread (a usage holding only that where it states no other), the
// others read; only an extra_info that is not an object is an error.
func readInfo(raw []byte) (info, error) {
	o, err := mmspeech.Parse(raw)
	if err != nil {
		return info{}, err
	}
	var in info
	usage := func() *neutral.Usage {
		if in.usage == nil {
			in.usage = &neutral.Usage{Raw: raw[:len(raw):len(raw)]}
		}
		return in.usage
	}
	in.format, _ = mmspeech.AudioFormat(raw)
	for _, k := range []string{"audio_format", "audio_sample_rate", "audio_channel", "bitrate"} {
		delete(o, k)
	}
	if v, ok := o["audio_length"]; ok && string(v) != "null" {
		if s, ok := mmspeech.Millis(v); ok {
			in.seconds = &s
			delete(o, "audio_length")
		} else {
			usage().AddUnread("audio_length", v, neutral.UsageCount{}) // the billed length: the answer's Seconds, no count of the usage
		}
	}
	// extra_info.usage_characters and usage_voice_count are integers
	// (https://platform.minimax.io/docs/api-reference/speech/t2a/api/openapi.json, T2aV2Resp.extra_info,
	// checked 2026-11-22): a fraction is no count of them
	for _, u := range [...][2]string{{"usage_characters", "text_in_characters"}, {"usage_voice_count", "voices_created"}} {
		v, ok := o[u[0]]
		if !ok || string(v) == "null" {
			continue
		}
		n, ok := mmwire.Integer(v)
		if !ok {
			usage().AddUnread(u[0], v, neutral.CountIn(neutral.UsageUnits, u[1]))
			continue
		}
		if usage().Units == nil {
			in.usage.Units = map[string]neutral.Decimal{}
		}
		in.usage.Units[u[1]] = n
		delete(o, u[0])
	}
	in.rest = o.Rest()
	return in, nil
}

// writeInfo writes extra_info from what the answer states: kept members, the format, Seconds and the
// usage.
func writeInfo(b *wirejson.Builder, f neutral.AudioFormat, seconds *neutral.Decimal, u *neutral.Usage, rest map[string]json.RawMessage) {
	if seconds != nil {
		if ms, ok := mmspeech.MillisOf(*seconds); ok {
			b.Set("audio_length", json.RawMessage(ms))
		}
	}
	if f.SampleRate != nil {
		b.Set("audio_sample_rate", *f.SampleRate)
	}
	if f.Bitrate != nil {
		b.Set("bitrate", *f.Bitrate)
	}
	if n, ok := mmwire.Unit(u, "text_in_characters"); ok {
		b.Set("usage_characters", json.RawMessage(n))
	}
	if n, ok := mmwire.Unit(u, "voices_created"); ok {
		b.Set("usage_voice_count", json.RawMessage(n))
	}
	if w := mmspeech.FormatWord(f); w != "" {
		b.Set("audio_format", w)
	}
	if f.Channels != nil {
		b.Set("audio_channel", *f.Channels)
	}
	b.Merge(rest)
}

// EncodeResponse writes a whole answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.SpeechResponse) (*wire.Response, error) {
	var d wirejson.Builder
	if r.Audio.Data != nil {
		d.Set("audio", json.RawMessage(appendHexString(nil, r.Audio.Data)))
	}
	if r.Subtitles != nil && r.Subtitles.URL != "" {
		d.Set("subtitle_file", r.Subtitles.URL)
	}
	d.Merge(mmspeech.Object(r.Extra, Name, "@data"))
	if !d.Has("status") {
		d.Set("status", 2)
	}
	var b wirejson.Builder
	b.Set("data", json.RawMessage(d.Bytes()))
	if rest := mmspeech.Object(r.Extra, Name, "@extra_info"); rest != nil || !r.Format.IsZero() || r.Seconds != nil || r.Usage != nil {
		var in wirejson.Builder
		writeInfo(&in, r.Format, r.Seconds, r.Usage, rest)
		b.Set("extra_info", json.RawMessage(in.Bytes()))
	}
	x := mediawire.Wire(r.Extra, Name)
	if _, ok := x["base_resp"]; !ok {
		b.Set("base_resp", mmwire.BaseOf(Name, nil))
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

// appendHexString appends data as a JSON string of hex digits.
func appendHexString(dst, data []byte) []byte {
	dst = append(dst, '"')
	dst = hex.AppendEncode(dst, data)
	return append(dst, '"')
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeBase(Name, e) }
