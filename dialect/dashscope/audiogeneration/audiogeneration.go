// Package audiogeneration is the codec of Model Studio's audio generation API, dashscope.audio_generation
// (qwen-audio-3.1-tts-next): POST api/v1/services/audio/tts/SpeechSynthesizer, the path of
// dashscope.speech_synthesizer, with a body of its own (a text prompt and reference recordings in place
// of a text and a voice; the voice field is refused). The answer is whole: the pages document no stream.
//
// Read from Alibaba Cloud Model Studio's pages (2026-11-20):
//   - https://www.alibabacloud.com/help/en/model-studio/audio-generation-api (the reference)
//   - https://help.aliyun.com/zh/model-studio/audio-generation-api (the same reference, China site)
//   - https://www.alibabacloud.com/help/en/model-studio/audio-generation (the guide)
//
// The request is {"model", "input": {...}}; every field is in input:
//
//   - text_prompt (required): Text. The prompt is the "audio description or text to synthesize" in one
//     string (speakers, delivery, sound effects and the lines to say), with @voice1, @voice2 and @voice3
//     citing the reference clips in order; nothing in it is read apart.
//   - references [{audio_url | audio_data}]: the clips the prompt cites. One clip is Voice.Reference;
//     several are Voices, each speaker named by the slot the prompt cites it with (voice1, voice2, ...,
//     in order). audio_url is the clip's URL, audio_data its data: URL (written as a lazy base64 segment
//     over the clip's bytes, never copied). A list that is not of that form (an item with both, neither or
//     other members, an audio_data that is no base64 data: URL) stays in Extra as it came. The pages
//     take no voice id ("Submit reference audio through a URL or Base64 data, not through a system or
//     cloned voice ID") and no transcript of a clip.
//   - format wav (default) | mp3 | pcm: Output's container and codec through the table below; the pages
//     say no more of a value than its word ("Opus output is not supported").
//   - sample_rate (Hz; 48000 default): Output.SampleRate. channels (1 or 2; 2 default):
//     Output.Channels. bit_rate (kbps; 128 default; "MP3 CBR only"): Output.Bitrate in bits per second,
//     taken only with format mp3 and enable_cbr true (a bitrate that is not whole kbps has no form).
//   - rate (speech rate, 1.0 default): Speed. seed (42 default): Seed.
//   - volume, enable_cbr, quality, enable_aigc_tag and any other member stay in Extra (input), written
//     back in place.
//
// The answer {"request_id", "output": {"finish_reason", "audio": {"data", "url", "id", "expires_at",
// "duration"}}, "usage": {"duration"}} is dsspeech's, plus output.audio.duration ("Generated audio
// duration in seconds"), read as the exact Seconds from its literal. usage.duration is the "duration
// rounded to the nearest whole second. This field is not used to calculate token charges": it stays in the
// usage's Extra, not a billed count (the guide says billing uses the original generated duration, which
// is Seconds). output.audio.data is "an empty string for this request mode": the audio is the URL (valid
// for 24 hours), so a request for inline data (Deliver data) is unrepresentable.
//
// The answer states no format: the reader's format is the asked one through the table, with the
// documented defaults (format wav, sample_rate 48000, channels 2); the MP3 bitrate is not stated ("Actual
// output depends on the sample rate and supported MP3 bitrate levels"), so it is left unknown.
//
// Errors are DashScope's {"request_id", "code", "message"}. Not documented: a request id header (the id is
// in the body).
package audiogeneration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsspeech"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "dashscope.audio_generation"
	Path = "api/v1/services/audio/tts/SpeechSynthesizer"
)

// AudioGeneration is the DashScope audio generation API (dashscope.audio_generation).
var AudioGeneration = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) { return shared.DecodeUsage(raw) }

// shared is the answer half DashScope's speech dialects share (whole answers, errors, patches, audio
// bodies); the codec takes from it what a dialect without a stream has.
var shared = dsspeech.Common{Dialect: dsspeech.Dialect{Name: Name, Start: startFormat, Decode: decodeResponse}}

var (
	_ wire.SpeechCodec = codec{}
	_ wire.BodyPatcher = codec{}
	_ wire.FieldPaths  = codec{}
	_ wire.AudioBodies = codec{}
)

// Formats is the format field's documented values, described by the registry words of the same name.
var Formats = wire.RegistryAudioFormats([2]string{"wav", "wav"}, [2]string{"mp3", "mp3"}, [2]string{"pcm", "pcm"})

// Documented defaults.
const (
	DefaultFormat     = "wav"
	DefaultSampleRate = 48000
	DefaultChannels   = 2
)

func formatOf(v string) (neutral.AudioFormat, bool) { return wire.AudioFormatValueOf(v, Formats) }

func (codec) Name() string { return Name }

// RequestIDHeader: the page names no response header carrying the request id (it is in the body).
func (codec) RequestIDHeader() string { return "" }

// FieldPaths are the fields whose defaults the reference states: format (as the format it describes),
// sample_rate, channels, bit_rate (kbps, as bits per second), rate and seed.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "input.format", Format: true, Value: wire.OutputFormatValue(formatOf)},
	{Path: "output.sample_rate", Field: "input.sample_rate", Format: true},
	{Path: "output.channels", Field: "input.channels", Format: true},
	{Path: "output.bitrate", Field: "input.bit_rate", Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		f, ok := v.(float64)
		if !ok {
			return nil, false
		}
		return f * 1000, true
	}},
	{Path: "speed", Field: "input.rate"},
	{Path: "seed", Field: "input.seed"},
}

// ---------------------------------------------------------------- formats

// pick is the format value a request asks (the default where it asks none); ok false where none fits.
func pick(r *neutral.SpeechRequest, m *catalog.Model) (wire.AudioFormatValue, bool) {
	want := neutral.AudioFormat{Container: r.Output.Container, Codec: r.Output.Codec, PCM: r.Output.PCM}
	vals := wire.OutputAudioFormats(m, Formats)
	if want.IsZero() {
		s := DefaultFormat
		if v, ok := r.Extra.Of(Name)["input"]; ok {
			if raw, ok := jsonscan.Find(v, "format"); ok {
				s, _ = jsonscan.String(raw)
			}
		}
		for _, x := range vals {
			if x.Value == s {
				return x, true
			}
		}
		f, _ := formatOf(s)
		return wire.AudioFormatValue{Value: s, Format: f}, true
	}
	v, fit, _ := wire.PickAudioFormat(want, vals)
	return v, fit == wire.AudioFitExact
}

// startFormat is the asked format through the table, with the documented defaults (see the package doc);
// without the request, what the headers state.
func startFormat(ctx wire.StreamContext) neutral.AudioFormat {
	f := wire.AudioFormatOf(ctx.Header)
	req, ok := ctx.Request.(*neutral.SpeechRequest)
	if !ok || req == nil {
		return f
	}
	value, ok := pick(req, ctx.Model)
	if !ok {
		return f
	}
	asked, _ := formatOf(value.Value)
	f = f.Fill(value.Format).Fill(asked)
	if f.SampleRate == nil {
		rate := DefaultSampleRate
		if req.Output.SampleRate != nil {
			rate = *req.Output.SampleRate
		}
		f.SampleRate = &rate
	}
	if f.Channels == nil {
		ch := DefaultChannels
		if req.Output.Channels != nil {
			ch = *req.Output.Channels
		}
		f.Channels = &ch
	}
	return f
}

// ---------------------------------------------------------------- check

// takes are the request fields the body carries (or the checks below report themselves).
var takes = []string{"model", "text", "voice", "voices", "speed", "output", "seed", "deliver", "stream", "deferred", "extra"}

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	if r.Text == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text", Message: "the text prompt is required"})
	}
	if v := r.Voice; v != nil {
		if len(r.Voices) > 0 {
			d.Add(wire.VoiceUnrepresentable("voice", true, "%s takes the reference clips as one list: a voice beside the speakers' voices has no place", Name))
		}
		checkVoice(d, "voice", v)
	}
	for i := range r.Voices {
		sv := &r.Voices[i]
		path := "voices[" + strconv.Itoa(i) + "]"
		if sv.Speaker != slot(i) {
			d.Add(wire.Unrep("field_unrepresentable", path+".speaker", wire.ImpactChangesGenerationControl,
				"%s names the reference clips by their place in the list: speaker %d is %s", Name, i+1, slot(i)))
		}
		checkVoice(d, path+".voice", &sv.Voice)
	}
	checkOutput(r, opt, d)
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " answers whole: the pages document no stream",
			Actions: []wire.Action{wire.Remove(wire.ImpactChangesRepresentation, "stream")}})
	}
	switch r.Deliver {
	case neutral.DeliverData:
		d.Add(wire.Unrep("field_unrepresentable", "deliver", wire.ImpactChangesRepresentation, "%s gives the audio by URL only", Name))
	case neutral.DeliverURL:
		wire.AsAsked(d, "deliver", "the answer gives the audio by URL")
	}
	if r.Deferred {
		d.Add(wire.Unrep("field_unrepresentable", "deferred", wire.ImpactChangesRepresentation, "%s answers at once", Name))
	}
	wire.UnsentFields(d, Name, r, takes)
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// slot is the name the prompt cites the i-th clip by.
func slot(i int) string {
	switch i {
	case 0:
		return "voice1"
	case 1:
		return "voice2"
	case 2:
		return "voice3"
	}
	return "voice" + strconv.Itoa(i+1)
}

// checkVoice reports a voice that is not one reference clip by URL or bytes.
func checkVoice(d *wire.Diagnosis, path string, v *neutral.Voice) {
	switch {
	case v.Ref != nil:
		d.Add(wire.VoiceUnrepresentable(path+".ref", true, "%s takes reference clips by URL or bytes, not a voice id", Name))
	case len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable(path+".mix", true, "%s takes reference clips, no mix of voices", Name))
	case v.Reference == nil:
		d.Add(wire.VoiceUnrepresentable(path, true, "%s takes reference clips by URL or bytes only", Name))
	case v.Reference.Data == nil && v.Reference.URL == "":
		d.Add(wire.VoiceUnrepresentable(path+".reference", true, "%s takes a clip by URL or bytes, not by file id", Name))
	}
	if v.ReferenceText != "" {
		d.Add(wire.VoiceUnrepresentable(path+".reference_text", true, "%s takes no transcript of a clip", Name))
	}
	wire.ForeignExtra(d, path, v.Extra)
}

func checkOutput(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	o := r.Output
	if o.IsZero() {
		return
	}
	value := DefaultFormat
	if o.Container != "" || o.Codec != "" || o.PCM != nil {
		v, ok := pick(r, opt.Model)
		if !ok {
			d.Add(wire.OutputFormatUnrepresentable("output", "no format value of %s is the format asked for", Name))
		}
		value = v.Value
	}
	if o.Bitrate != nil {
		switch {
		case *o.Bitrate%1000 != 0:
			d.Add(wire.Unrep("field_unrepresentable", "output.bitrate", wire.ImpactChangesOutputFormat, "bit_rate is in whole kbps"))
		case value != "mp3" || !cbr(r.Extra):
			d.Add(wire.Unrep("field_unrepresentable", "output.bitrate", wire.ImpactChangesOutputFormat, "bit_rate is taken only for mp3 with enable_cbr true"))
		}
	}
}

// cbr reports whether the request keeps input.enable_cbr true.
func cbr(x neutral.Extra) bool {
	v, ok := x.Of(Name)["input"]
	if !ok {
		return false
	}
	raw, ok := jsonscan.Find(v, "enable_cbr")
	return ok && string(bytes.TrimSpace(raw)) == "true"
}

// ---------------------------------------------------------------- requests

// references are the clips a request sends, in order; nil where it sends none.
func references(r *neutral.SpeechRequest) []neutral.Media {
	if r.Voice != nil && r.Voice.Reference != nil && len(r.Voices) == 0 {
		return []neutral.Media{*r.Voice.Reference}
	}
	var ms []neutral.Media
	for i := range r.Voices {
		if m := r.Voices[i].Voice.Reference; m != nil {
			ms = append(ms, *m)
		}
	}
	return ms
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b dsapi.EnvelopeBuilder
	if r.Text != "" {
		b.Input.Set("text_prompt", r.Text)
	}
	var inline []neutral.Media
	if refs := references(r); len(refs) > 0 {
		list := []byte{'['}
		for i, m := range refs {
			if i > 0 {
				list = append(list, ',')
			}
			switch {
			case m.Data != nil:
				list = append(append(list, `{"audio_data":`...), dsaudio.AppendString(nil, dsaudio.Sentinel)...)
				inline = append(inline, m)
			case strings.HasPrefix(m.URL, "data:"):
				list = append(append(list, `{"audio_data":`...), dsaudio.AppendString(nil, m.URL)...)
			default:
				list = append(append(list, `{"audio_url":`...), dsaudio.AppendString(nil, m.URL)...)
			}
			list = append(list, '}')
		}
		b.Input.Set("references", json.RawMessage(append(list, ']')))
	}
	o := r.Output
	if o.Container != "" || o.Codec != "" || o.PCM != nil {
		v, ok := pick(r, opt.Model)
		if !ok {
			return nil, fmt.Errorf("%s: no format value is the format asked for", Name)
		}
		b.Input.Set("format", v.Value)
	}
	if o.SampleRate != nil {
		b.Input.Set("sample_rate", *o.SampleRate)
	}
	if o.Channels != nil {
		b.Input.Set("channels", *o.Channels)
	}
	if o.Bitrate != nil {
		b.Input.Set("bit_rate", *o.Bitrate/1000)
	}
	if r.Speed != nil {
		b.Input.Set("rate", dsapi.Number(*r.Speed, "rate", r.Extra, Name))
	}
	if r.Seed != nil {
		b.Input.Set("seed", *r.Seed)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(),
		Body: dsaudio.MediaBodies(b.Bytes(r.Model, r.Extra, Name), inline)}, nil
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
	if _, err := e.Input.Take("text_prompt", &r.Text); err != nil {
		return nil, fmt.Errorf("%s: text_prompt: %w", Name, err)
	}
	if raw, ok := e.Input["references"]; ok {
		if refs, ok := readReferences(raw); ok {
			delete(e.Input, "references")
			switch len(refs) {
			case 0:
				e.Input["references"] = raw // an empty list, kept as it came
			case 1:
				r.Voice = &neutral.Voice{Reference: &refs[0]}
			default:
				r.Voices = make([]neutral.SpeakerVoice, len(refs))
				for i := range refs {
					r.Voices[i] = neutral.SpeakerVoice{Speaker: slot(i), Voice: neutral.Voice{Reference: &refs[i]}}
				}
			}
		}
	}
	if raw, ok := e.Input["format"]; ok {
		s, _ := jsonscan.String(raw)
		if f, ok := formatOf(s); ok {
			delete(e.Input, "format")
			r.Output = f
		}
	}
	for _, x := range []struct {
		name string
		v    **int
	}{{"sample_rate", &r.Output.SampleRate}, {"channels", &r.Output.Channels}} {
		var n int
		if ok, err := e.Input.Take(x.name, &n); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", Name, x.name, err)
		} else if ok {
			*x.v = &n
		}
	}
	var kbps int
	if ok, err := e.Input.Take("bit_rate", &kbps); err != nil {
		return nil, fmt.Errorf("%s: bit_rate: %w", Name, err)
	} else if ok {
		bps := kbps * 1000
		r.Output.Bitrate = &bps
	}
	if v, ok := dsapi.TakeNumber(e.Input, "rate", &r.Extra, Name); ok {
		r.Speed = &v
	}
	var seed int64
	if ok, err := e.Input.Take("seed", &seed); err != nil {
		return nil, fmt.Errorf("%s: seed: %w", Name, err)
	} else if ok {
		r.Seed = &seed
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

// readReferences reads the references list as clips; ok false where an item is not exactly one of
// audio_url (a URL) and audio_data (a base64 data: URL).
func readReferences(raw []byte) ([]neutral.Media, bool) {
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, false
	}
	out := make([]neutral.Media, 0, len(items))
	for _, it := range items {
		if len(it) != 1 {
			return nil, false
		}
		var s string
		switch {
		case it["audio_url"] != nil:
			if json.Unmarshal(it["audio_url"], &s) != nil || s == "" || strings.HasPrefix(s, "data:") {
				return nil, false
			}
			out = append(out, neutral.Media{URL: s})
		case it["audio_data"] != nil:
			if json.Unmarshal(it["audio_data"], &s) != nil {
				return nil, false
			}
			m := dataurl.Parse(s)
			if m.Data == nil {
				return nil, false
			}
			out = append(out, m)
		default:
			return nil, false
		}
	}
	return out, true
}

// Peek reads the model; the API does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return peek.Body(w.Body, false) }

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

// ---------------------------------------------------------------- answers

// decodeResponse reads a whole answer: dsspeech's, with output.audio.duration as Seconds.
func decodeResponse(body []byte) (*neutral.SpeechResponse, error) {
	r, err := dsspeech.DecodeResponse(Name, body)
	if err != nil {
		return nil, err
	}
	raw, ok := r.Extra.Of(Name)["audio"]
	if !ok {
		return r, nil
	}
	a, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s response: audio: %w", Name, err)
	}
	v, ok := duration(a["duration"])
	switch {
	case !ok:
		// a length that is no number is no length: left out (Seconds nil), kept as it came, and named in
		// the usage's Unread
		if r.Usage == nil {
			r.Usage = &neutral.Usage{}
		}
		r.Usage.AddUnread("output.audio.duration", a["duration"], durationCount)
	case v != "":
		delete(a, "duration")
		r.Seconds = &v
		if len(a) == 0 {
			delete(r.Extra[Name], "audio")
		} else {
			b, _ := json.Marshal(map[string]json.RawMessage(a))
			r.Extra.Set(Name, "audio", b)
		}
	}
	return r, nil
}

func (codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, shared.DecodeError(w)
	}
	return decodeResponse(w.Body)
}

// EncodeResponse writes a whole answer (Seconds as output.audio.duration); what of it the dialect does not
// carry back is reported to opt.Diag. The page marks no member of the answer required (its answer table
// has no such column: https://www.alibabacloud.com/help/en/model-studio/audio-generation-api, checked
// 2026-11-22), so a count left out is no loss.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	src := r
	if r.Seconds != nil && r.Seconds.Sign() >= 0 { // never a negative length
		cp := *r
		cp.Extra = neutral.Extra{}
		for k, v := range r.Extra {
			cp.Extra[k] = v
		}
		own := map[string]json.RawMessage{}
		for k, v := range r.Extra.Of(Name) {
			own[k] = v
		}
		a := wirejson.Object{}
		if raw, ok := own["audio"]; ok {
			if o, err := wirejson.Parse(raw); err == nil {
				a = o
			}
		}
		a["duration"] = json.RawMessage(*r.Seconds)
		own["audio"], _ = json.Marshal(map[string]json.RawMessage(a))
		cp.Extra[Name] = own
		r = &cp
	}
	if u := r.Usage; u != nil && u.Raw == nil && u.Extra == nil && u.Units == nil && len(u.Unread) > 0 &&
		!u.States(neutral.CountOf(neutral.UsageInputTokens)) && !u.States(neutral.CountOf(neutral.UsageOutputTokens)) {
		// a usage holding only unread counts read outside it (output.audio.duration, written back as it
		// came): the answer had no usage object
		cp := *r
		cp.Usage = nil
		r = &cp
	}
	w := wire.JSONResponse(dsspeech.EncodeResponse(Name, r))
	wire.Unread(Name, src, w, c.DecodeResponse, opt)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return shared.DecodeError(w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return shared.EncodeError(e) }

// ---------------------------------------------------------------- passthrough and audio bodies

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return shared.PatchBody(dst, body, p, add)
}

// durationCount is the count an unread output.audio.duration stands for: Seconds, which prices as the
// audio_out_duration meter (pricing.Settle).
var durationCount = neutral.CountIn(neutral.UsageUnits, "audio_out_duration")

// duration reads output.audio.duration (v, its value as written; nil where absent) as an exact length in
// seconds: "" where it states none (absent, null); ok false where it is no length (a string, a negative
// number).
func duration(v []byte) (neutral.Decimal, bool) {
	if v == nil {
		return "", true
	}
	d, _, ok := dsapi.Amount(v)
	return d, ok
}

// ScanBody reads the answer's usage object, and its audio's length (output.audio.duration, Seconds), as
// the decoder reads them: a length that is no number is named in the usage's Unread (the usage partial,
// its counts read).
func (codec) ScanBody(body []byte) (wire.BodyScan, error) {
	bs, err := shared.ScanBody(body)
	if err != nil {
		return bs, err
	}
	if v, ok := jsonscan.Path(body, "output", "audio", "duration"); ok {
		if v = bytes.TrimSpace(v); len(v) > 0 {
			if _, ok := duration(v); !ok {
				bs.AddUnread("output.audio.duration", v, durationCount)
			}
		}
	}
	return bs, nil
}

// ReportsModel: the answer names no model.
func (codec) ReportsModel() bool { return false }

// BodyReasoning: speech carries no reasoning.
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

// NewAudioBodyReader reads a whole answer: it carries the audio by URL (output.audio.data is empty), so
// Read yields no bytes unless an answer carries them inline after all; Format is the asked format with the
// documented defaults.
func (codec) NewAudioBodyReader(r io.Reader, ctx wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	return shared.NewAudioBodyReader(r, ctx, limits)
}
