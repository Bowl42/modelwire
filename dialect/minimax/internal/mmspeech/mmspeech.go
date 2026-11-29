// Package mmspeech holds what MiniMax's speech codecs share: the audio formats of their audio_setting, the
// voice_setting and audio_setting members of a synthesis request, a strict reading of a JSON body, and
// exact millisecond durations.
//
// Sources (read 2026-11-20): the T2AAudioSetting and T2AVoiceSetting schemas of
// https://platform.minimax.io/docs/api-reference/speech-t2a-http (its OpenAPI document,
// https://platform.minimax.io/docs/api-reference/speech/t2a/api/openapi.json) and the T2AAsyncV2AudioSetting
// and T2AAsyncV2VoiceSetting schemas of https://platform.minimax.io/docs/api-reference/speech-t2a-async-create
// (https://platform.minimax.io/docs/api-reference/speech/t2a-async/api/openapi.json).
package mmspeech

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

func ptr[T any](v T) *T { return &v }

// Formats are the audio_setting.format values, in the reference's order, and what each is as the pages
// state it: mp3; pcm (raw samples, their layout not stated); flac; wav (a WAV file, its codec not stated);
// pcmu_raw and pcmu_wav ("G.711 μ-law encoded (8 kHz sample rate; pcmu_raw is headerless raw, pcmu_wav is
// wrapped in a WAV container)"); opus ("Ogg/Opus encoded"). The default is mp3.
var Formats = []wire.AudioFormatValue{
	{Value: "mp3", Format: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}},
	{Value: "pcm", Format: neutral.AudioFormat{Container: "none", Codec: "pcm"}},
	{Value: "flac", Format: neutral.AudioFormat{Container: "flac", Codec: "flac"}},
	{Value: "wav", Format: neutral.AudioFormat{Container: "wav"}},
	{Value: "pcmu_raw", Format: neutral.AudioFormat{Container: "none", Codec: "g711_ulaw", SampleRate: ptr(8000)}},
	{Value: "pcmu_wav", Format: neutral.AudioFormat{Container: "wav", Codec: "g711_ulaw", SampleRate: ptr(8000)}},
	{Value: "opus", Format: neutral.AudioFormat{Container: "ogg", Codec: "opus"}},
}

// DefaultFormat is the audio_setting.format both APIs use when the request names none.
const DefaultFormat = "mp3"

// FormatOf is what a format value is (the default where v is empty); ok false for a value the table does
// not list.
func FormatOf(v string) (neutral.AudioFormat, bool) {
	if v == "" {
		v = DefaultFormat
	}
	return wire.AudioFormatValueOf(v, Formats)
}

// Parts is the part of a requested format the format value has to describe: the sample rate, channel
// count and bitrate have fields of their own.
func Parts(o neutral.AudioFormat) neutral.AudioFormat {
	o.SampleRate, o.Channels, o.Bitrate = nil, nil, nil
	return o
}

// Pick is the format value for a requested output: "" where it states no container, codec or layout
// (the API's default), or where no value fits (fit AudioFitNone). Values come from the model's
// audio.output_formats, else the table.
func Pick(o neutral.AudioFormat, m *catalog.Model) (v string, fit wire.AudioFit, ambiguous bool) {
	f := Parts(o)
	if f.IsZero() {
		return "", wire.AudioFitExact, false
	}
	x, fit, amb := wire.PickAudioFormat(f, wire.OutputAudioFormats(m, Formats))
	if fit == wire.AudioFitNone {
		return "", fit, false
	}
	return x.Value, fit, amb
}

// CheckOutput reports a requested format no value describes (output_format_unrepresentable), and notes a
// value that fits only in part or one of several that fit as well (the first is sent).
func CheckOutput(o neutral.AudioFormat, m *catalog.Model, d *wire.Diagnosis, title string) {
	switch v, fit, amb := Pick(o, m); {
	case fit == wire.AudioFitNone:
		d.Add(wire.OutputFormatUnrepresentable("output", "no audio_setting.format of %s is the format asked for", title))
	case fit == wire.AudioFitPartial:
		d.Note("output_format_partial", "output", "audio_setting.format %s may be the format asked for: its description leaves open a part the request states", v)
	case amb && v != "":
		d.Note("output_format_ambiguous", "output", "several audio_setting.format values fit the format asked for; %s is sent", v)
	}
}

// Described is the format a request's output asks for, as far as the asked value states it: the request's
// own parts, filled from the table's (or the model's) description of the value it would send.
func Described(o neutral.AudioFormat, m *catalog.Model) neutral.AudioFormat {
	v, _, _ := Pick(o, m)
	if f, ok := wire.AudioFormatValueOf(orDefault(v), wire.OutputAudioFormats(m, Formats)); ok {
		return o.Fill(f)
	}
	return o
}

func orDefault(v string) string {
	if v == "" {
		return DefaultFormat
	}
	return v
}

// Parse reads a JSON object, refusing a member named twice (the API reads one of them; which one is not
// stated) and a body that is not an object.
func Parse(b []byte) (wirejson.Object, error) {
	it := jsonscan.Open(b)
	o := wirejson.Object{}
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		n := m.Name()
		if _, dup := o[n]; dup {
			return nil, fmt.Errorf("the object names %s twice", n)
		}
		o[n] = json.RawMessage(b[m.Start:m.End:m.End])
	}
	if err := it.Err(); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}
	return o, nil
}

// Millis is an integer count of milliseconds (a JSON number literal) as exact decimal seconds; ok false for
// anything else.
func Millis(raw []byte) (neutral.Decimal, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return "", false
	}
	return neutral.Decimal(mediawire.Shift(s, -3)), true
}

// MillisOf is exact seconds as an integer count of milliseconds; ok false where the seconds are not a
// whole number of milliseconds (or negative).
func MillisOf(d neutral.Decimal) (string, bool) {
	s := string(d)
	if s == "" || s[0] == '-' || strings.Trim(s, "0123456789.") != "" || strings.Count(s, ".") > 1 {
		return "", false
	}
	ms := mediawire.Shift(s, 3)
	if strings.Contains(ms, ".") {
		return "", false
	}
	return ms, true
}

// Fields are the names a synthesis API gives the settings members, and whether it takes a voice mix.
type Fields struct {
	// Origin is the dialect name, under which Extra keeps what the neutral request has no place for.
	Origin string
	// SampleRate is audio_setting's member for the sample rate (sample_rate, audio_sample_rate).
	SampleRate string
	// Mix: the request takes timbre_weights.
	Mix bool
}

// ReadVoice takes voice_setting (voice_id a voice by id, speed the neutral Speed; the rest kept in Extra
// as voice_setting) and, where the API has one, timbre_weights (a voice mix).
func (f Fields) ReadVoice(o wirejson.Object, r *neutral.SpeechRequest) error {
	var ref *neutral.VoiceRef
	if raw, ok := o.TakeRaw("voice_setting"); ok && string(raw) != "null" {
		vs, err := Parse(raw)
		if err != nil {
			return fmt.Errorf("voice_setting: %w", err)
		}
		var id string
		if ok, err := vs.Take("voice_id", &id); err != nil {
			return fmt.Errorf("voice_setting.voice_id: %w", err)
		} else if ok && id != "" {
			ref = &neutral.VoiceRef{ID: id, Origin: f.Origin}
		} else if ok {
			vs["voice_id"] = json.RawMessage(`""`) // empty, beside a mix: kept as it came
		}
		var speed float64
		if ok, err := vs.Take("speed", &speed); err != nil {
			return fmt.Errorf("voice_setting.speed: %w", err)
		} else if ok {
			r.Speed = &speed
		}
		if len(vs) > 0 || ref == nil && r.Speed == nil {
			r.Extra.Set(f.Origin, "voice_setting", mediawire.JSON(vs))
		}
	}
	var mix []neutral.VoiceWeight
	if f.Mix {
		if raw, ok := o.TakeRaw("timbre_weights"); ok && string(raw) != "null" {
			var ws []struct {
				VoiceID string `json:"voice_id"`
				Weight  int    `json:"weight"`
			}
			if err := json.Unmarshal(raw, &ws); err != nil {
				return fmt.Errorf("timbre_weights: %w", err)
			}
			if ref != nil || !plainWeights(raw) {
				r.Extra.Set(f.Origin, "timbre_weights", raw) // beside a voice id, or with members of its own
			} else {
				mix = make([]neutral.VoiceWeight, len(ws))
				for i, w := range ws {
					mix[i] = neutral.VoiceWeight{Voice: neutral.VoiceRef{ID: w.VoiceID, Origin: f.Origin}, Weight: w.Weight}
				}
			}
		}
	}
	switch {
	case ref != nil:
		r.Voice = &neutral.Voice{Ref: ref}
	case mix != nil:
		r.Voice = &neutral.Voice{Mix: mix}
	}
	return nil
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

// WriteVoice writes voice_setting (and timbre_weights, for a mix) as ReadVoice reads them.
func (f Fields) WriteVoice(b *wirejson.Builder, r *neutral.SpeechRequest) {
	rest := object(r.Extra.Of(f.Origin)["voice_setting"])
	var ref *neutral.VoiceRef
	var mix []neutral.VoiceWeight
	if r.Voice != nil {
		ref, mix = r.Voice.Ref, r.Voice.Mix
	}
	if ref != nil || r.Speed != nil || rest != nil {
		var v wirejson.Builder
		if ref != nil {
			v.Set("voice_id", ref.ID)
		} else if id, ok := rest["voice_id"]; ok {
			v.Set("voice_id", id)
		}
		if r.Speed != nil {
			v.Set("speed", *r.Speed)
		}
		v.Merge(rest)
		b.Set("voice_setting", json.RawMessage(v.Bytes()))
	}
	if f.Mix && len(mix) > 0 && ref == nil {
		type weight struct {
			VoiceID string `json:"voice_id"`
			Weight  int    `json:"weight"`
		}
		ws := make([]weight, len(mix))
		for i, w := range mix {
			ws[i] = weight{w.Voice.ID, w.Weight}
		}
		b.Set("timbre_weights", ws)
	}
}

// ReadAudio takes audio_setting: format the neutral Output's container, codec and layout (as the table
// describes it: the rate a value fixes is not filled in, so that the request reads back as it came), the
// sample rate, bitrate and channel the Output's own; the rest kept in Extra as audio_setting. A format
// the table does not list is kept there too.
func (f Fields) ReadAudio(o wirejson.Object, r *neutral.SpeechRequest) error {
	raw, ok := o.TakeRaw("audio_setting")
	if !ok || string(raw) == "null" {
		return nil
	}
	as, err := Parse(raw)
	if err != nil {
		return fmt.Errorf("audio_setting: %w", err)
	}
	var format string
	if ok, err := as.Take("format", &format); err != nil {
		return fmt.Errorf("audio_setting.format: %w", err)
	} else if ok {
		if d, known := wire.AudioFormatValueOf(format, Formats); known {
			r.Output = Parts(d)
		} else {
			as["format"] = mediawire.JSON(format)
		}
	}
	for _, x := range []struct {
		name string
		v    **int
	}{{f.SampleRate, &r.Output.SampleRate}, {"bitrate", &r.Output.Bitrate}, {"channel", &r.Output.Channels}} {
		var n int
		if ok, err := as.Take(x.name, &n); err != nil {
			return fmt.Errorf("audio_setting.%s: %w", x.name, err)
		} else if ok {
			*x.v = &n
		}
	}
	if len(as) > 0 || r.Output.IsZero() {
		r.Extra.Set(f.Origin, "audio_setting", mediawire.JSON(as))
	}
	return nil
}

// WriteAudio writes audio_setting as ReadAudio reads it; format is the value Pick chose ("" for none).
func (f Fields) WriteAudio(b *wirejson.Builder, r *neutral.SpeechRequest, format string) {
	rest := object(r.Extra.Of(f.Origin)["audio_setting"])
	o := r.Output
	if format == "" && o.SampleRate == nil && o.Bitrate == nil && o.Channels == nil && rest == nil {
		return
	}
	var a wirejson.Builder
	if o.SampleRate != nil {
		a.Set(f.SampleRate, *o.SampleRate)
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
	a.Merge(rest)
	b.Set("audio_setting", json.RawMessage(a.Bytes()))
}

// object reads a kept object; nil for none.
func object(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	return m
}

// Object reads a kept object member of Extra (nil for none).
func Object(x neutral.Extra, origin, name string) map[string]json.RawMessage {
	return object(x.Of(origin)[name])
}

// IntValue is a FieldPath.Value for an integer field: a catalog default given as a number or as a numeric
// string.
func IntValue(v any, _ *catalog.Model) (any, bool) {
	switch x := v.(type) {
	case float64:
		if x == float64(int(x)) {
			return int(x), true
		}
	case string:
		if n, err := strconv.Atoi(x); err == nil {
			return n, true
		}
	}
	return nil, false
}

// FloatValue is a FieldPath.Value for a number field given as a number or a numeric string.
func FloatValue(v any, _ *catalog.Model) (any, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return f, true
		}
	}
	return nil, false
}

// FormatValue is the FieldPath.Value of audio_setting.format.
var FormatValue = wire.OutputFormatValue(FormatOf)

// AudioFormat reads what extra_info says of the audio (audio_format through the table, audio_sample_rate,
// audio_channel, bitrate), the table filling what audio_format fixes and extra_info leaves unstated; ok false
// where info is nil.
func AudioFormat(info []byte) (neutral.AudioFormat, bool) {
	if info == nil {
		return neutral.AudioFormat{}, false
	}
	var f, table neutral.AudioFormat
	_, _ = jsonscan.Each(info, 0, func(m jsonscan.Member) bool {
		v := info[m.Start:m.End]
		var n int
		var ok bool
		switch {
		case m.Is("audio_format"):
			if s, ok := jsonscan.String(v); ok {
				table, _ = wire.AudioFormatValueOf(s, Formats)
			}
		case m.Is("audio_sample_rate"):
			if n, ok = jsonscan.Int(v); ok {
				f.SampleRate = ptr(n)
			}
		case m.Is("audio_channel"):
			if n, ok = jsonscan.Int(v); ok {
				f.Channels = ptr(n)
			}
		case m.Is("bitrate"):
			if n, ok = jsonscan.Int(v); ok {
				f.Bitrate = ptr(n)
			}
		}
		return true
	})
	return f.Fill(table), true
}

// FormatWord is the audio_format word extra_info names a format with: the table's value whose description
// states the format's container and codec exactly; "" for none.
func FormatWord(f neutral.AudioFormat) string {
	g := neutral.AudioFormat{Container: f.Container, Codec: f.Codec, PCM: f.PCM}
	if g.IsZero() {
		return ""
	}
	for _, x := range Formats {
		if wire.FitAudioFormat(g, Parts(x.Format)) == wire.AudioFitExact {
			return x.Value
		}
	}
	return ""
}
