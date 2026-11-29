// Package vstts is what Doubao Speech's speech synthesis APIs share: the request body {user, req_params
// {text|ssml, speaker, audio_params, additions, ...}} of TTS v3 over HTTP (volcspeech.tts) and of
// asynchronous long-text synthesis (volcspeech.tts_async), its reading into the neutral request and back,
// the sentence objects of their answers, and the usage object. Each codec's package doc states the
// mapping for its dialect; the rules are the same.
package vstts

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Params is one dialect's form of the body.
type Params struct {
	Name, Title string
	// Formats are the audio_params.format values the dialect's page lists, each with what it is.
	Formats []wire.AudioFormatValue
	// TimestampFields gives the timestamp field (FieldTimestamp, FieldSubtitle) of a resource;
	// DefaultTimestampField the field of a resource not listed ("": unknown).
	TimestampFields       map[string]string
	DefaultTimestampField string
	// Deliver is how the dialect's answer carries the audio (inline data, or a link).
	Deliver neutral.Delivery
	// Takes are the neutral request fields the codec carries (UnsentFields reports the others).
	Takes []string
}

// The timestamp fields of audio_params.
const (
	FieldTimestamp = "enable_timestamp"
	FieldSubtitle  = "enable_subtitle"
)

// The private markers kept in Extra.
const (
	markUser        = "@user"
	markReqParams   = "@req_params"
	markAudioParams = "@audio_params"
	markAdditions   = "@additions"
	markTimestamp   = "timestamp_field" // the timestamp field read (mediawire marker)
	markUsageReturn = "usage_return"    // the usage header as it came
)

func (p Params) timestampFieldOf(model string) string {
	if f, ok := p.TimestampFields[model]; ok {
		return f
	}
	return p.DefaultTimestampField
}

// FormatOf is what a format value is in the table (def where v is empty); ok false for a value it does
// not list.
func (p Params) FormatOf(v, def string) (neutral.AudioFormat, bool) {
	if v == "" {
		v = def
	}
	return wire.AudioFormatValueOf(v, p.Formats)
}

// FieldPaths are the request fields whose defaults the pages state: the format (as the format it
// describes, def its default), the sample rate and the speech rate (as the speed it is).
func (p Params) FieldPaths(def string) []wire.FieldPath {
	return []wire.FieldPath{
		{Path: "output", Field: "req_params.audio_params.format", Format: true,
			Value: wire.OutputFormatValue(func(v string) (neutral.AudioFormat, bool) { return p.FormatOf(v, def) })},
		{Path: "output.sample_rate", Field: "req_params.audio_params.sample_rate", Format: true, Value: intValue},
		{Path: "speed", Field: "req_params.audio_params.speech_rate", Value: speedValue},
	}
}

// Decode reads a request body and its headers (the resource id is the model; the request id and the
// usage header are kept) into r; a member named twice is an error.
func (p Params) Decode(w *wire.Inbound, r *neutral.SpeechRequest) error {
	o, err := vsapi.Parse(w.Body)
	if err != nil {
		return err
	}
	if w.Headers != nil {
		vsapi.ReadHeader(w.Headers, &r.Model, &r.Extra, p.Name)
		if v := w.Headers.Get(vsapi.UsageReturnHeader); v != "" {
			mediawire.SetMark(&r.Extra, p.Name, markUsageReturn, v)
		}
	}
	if raw, ok := o.TakeRaw("user"); ok {
		u, err := vsapi.Parse(raw)
		if err != nil {
			return fmt.Errorf("user: %w", err)
		}
		if _, err := u.Take("uid", &r.User); err != nil {
			return fmt.Errorf("user.uid: %w", err)
		}
		p.keep(&r.Extra, markUser, u)
	}
	raw, ok := o.TakeRaw("req_params")
	if !ok {
		return fmt.Errorf("no req_params")
	}
	if err := p.readParams(raw, r); err != nil {
		return fmt.Errorf("req_params.%w", err)
	}
	mediawire.Keep(&r.Extra, p.Name, o.Rest())
	return nil
}

func intValue(v any, _ *catalog.Model) (any, bool) {
	if x, ok := v.(float64); ok && x == float64(int(x)) {
		return int(x), true
	}
	return nil, false
}

func speedValue(v any, _ *catalog.Model) (any, bool) {
	x, ok := v.(float64)
	if !ok {
		return nil, false
	}
	s, ok := speedOf(strconv.FormatFloat(x, 'f', -1, 64))
	return s, ok
}

// speedOf is the speed a speech_rate literal is: 1 + rate/100.
func speedOf(lit string) (float64, bool) {
	r, ok := new(big.Rat).SetString(lit)
	if !ok {
		return 0, false
	}
	r.Quo(r, big.NewRat(100, 1))
	r.Add(r, big.NewRat(1, 1))
	f, _ := r.Float64()
	return f, true
}

// rateOf is the speech_rate a speed is, (speed - 1) * 100, exact in decimal from the speed's shortest
// decimal form.
func rateOf(speed float64) json.RawMessage {
	r, ok := new(big.Rat).SetString(strconv.FormatFloat(speed, 'f', -1, 64))
	if !ok {
		return json.RawMessage("0")
	}
	r.Sub(r, big.NewRat(1, 1))
	r.Mul(r, big.NewRat(100, 1))
	return json.RawMessage(neutral.RatDecimal(r))
}

// timestampField is the field a request's Timestamps go in: the one it was read with, else the
// resource's; "" where neither is known.
func (p Params) TimestampField(r *neutral.SpeechRequest) string {
	if f := mediawire.Mark(r.Extra, p.Name, markTimestamp); f == FieldTimestamp || f == FieldSubtitle {
		return f
	}
	return p.timestampFieldOf(r.Model)
}

// pick is the format value for a request's output (the format field states the container and codec; the
// rate and bitrate have fields of their own): "" where it asks for none (or none fits).
func (p Params) Pick(o neutral.AudioFormat, m *catalog.Model) (v string, fit wire.AudioFit, ambiguous bool) {
	o.SampleRate, o.Bitrate, o.Channels = nil, nil, nil
	if o.IsZero() {
		return "", wire.AudioFitExact, false
	}
	x, fit, amb := wire.PickAudioFormat(o, wire.OutputAudioFormats(m, p.Formats))
	if fit == wire.AudioFitNone {
		return "", fit, false
	}
	return x.Value, fit, amb
}

// languageTag reports whether s is one language tag as explicit_language takes one (a primary subtag of
// two or three letters, then subtags of letters and digits): not "crosslingual", not a comma list.
func languageTag(s string) bool {
	for i, p := range strings.Split(s, "-") {
		if p == "" || len(p) > 8 || i == 0 && (len(p) < 2 || len(p) > 3) {
			return false
		}
		for _, c := range p {
			letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
			if !letter && (i == 0 || c < '0' || c > '9') {
				return false
			}
		}
	}
	return true
}

// Check states the rules of req_params: the model (the resource id) and the text are required; the voice
// is one by id; the format is one audio_params.format describes, with no channel count; timings are
// sentences with their words, in the field the resource takes; what the body has no field for (beyond
// Takes) is not representable. The framing is the codec's to check.
func (p Params) Check(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, p.Name, opt.Dialect)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: p.Title + " requires the resource id (X-Api-Resource-Id)"})
	}
	if r.Text == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text", Message: p.Title + " requires the text"})
	}
	switch v := r.Voice; {
	case v == nil:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "voice", Message: p.Title + " requires a speaker"})
	case v.Reference != nil:
		d.Add(wire.VoiceUnrepresentable("voice.reference", false, "%s takes a speaker by id, not a recording", p.Title))
	case len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable("voice.mix", false, "%s mixes voices by fractions summing to 1 (mix_speaker, kept in Extra), not by whole-number weights", p.Title))
	case v.Ref == nil:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "voice.ref", Message: p.Title + " requires a speaker"})
	default:
		wire.ForeignExtra(d, "voice", v.Extra, p.Name)
	}
	if r.Language != "" && !languageTag(r.Language) {
		d.Add(wire.Unrep("value_unrepresentable", "language", wire.ImpactChangesGenerationControl, "explicit_language takes one language tag"))
	}
	if r.Output.Channels != nil {
		d.Add(wire.OutputFormatUnrepresentable("output.channels", "%s has no channel count", p.Title))
	}
	switch v, fit, amb := p.Pick(r.Output, opt.Model); {
	case fit == wire.AudioFitNone:
		d.Add(wire.OutputFormatUnrepresentable("output", "no audio_params.format value of %s is the format asked for", p.Title))
	case fit == wire.AudioFitPartial:
		d.Note("output_format_partial", "output", "format %s may be the format asked for: its description leaves open a part the request states", v)
	case amb && v != "":
		d.Note("output_format_ambiguous", "output", "several format values fit the format asked for; %s is sent", v)
	}
	if len(r.Timestamps) > 0 {
		for _, ts := range r.Timestamps {
			if ts != "sentence" && ts != "word" {
				d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting, "%s gives sentences with their words' times only", p.Title))
				break
			}
		}
		if p.TimestampField(r) == "" {
			d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting,
				"which timestamp field resource %q takes is not stated", r.Model))
		}
	}
	switch r.Deliver {
	case "":
	case p.Deliver:
		wire.AsAsked(d, "deliver", "the audio comes so")
	default:
		d.Add(wire.Unrep("field_unrepresentable", "deliver", wire.ImpactChangesRepresentation, "%s answers with the audio as %s only", p.Title, p.Deliver))
	}
	if (r.Language != "" || r.Instructions != "") && p.rawAdditions(r.Extra) {
		d.Add(wire.Unrep("field_unrepresentable", "extra", wire.ImpactRemovesSetting, "the additions kept are not a JSON object the language and instructions can go in"))
	}
	wire.UnsentFields(d, p.Title, r, p.Takes)
	if d.Checking() {
		wire.CheckSpeech(p.Name, r, opt, d)
	}
}

// rawAdditions reports whether the request keeps an additions member as it came (not a string holding a
// JSON object).
func (p Params) rawAdditions(x neutral.Extra) bool {
	raw, ok := x.Of(p.Name)[markReqParams]
	if !ok {
		return false
	}
	_, has := jsonscan.Find(raw, "additions")
	return has
}

// usageReturn is the value of X-Control-Require-Usage-Tokens-Return: the request's own, else "*" where the
// caller asks for usage (or, not saying, the catalog model names the header in its request fields).
func (p Params) UsageReturn(r *neutral.SpeechRequest, opt wire.EncodeOptions) string {
	if v := mediawire.Mark(r.Extra, p.Name, markUsageReturn); v != "" {
		return v
	}
	asked := false
	switch {
	case opt.StreamUsage != nil:
		asked = *opt.StreamUsage
	case opt.Model != nil:
		asked = opt.Model.RequestFields[vsapi.UsageReturnHeader]
	}
	if asked {
		return "*"
	}
	return ""
}

// object is a kept object marker's members, nil where absent.
func (p Params) object(x neutral.Extra, mark string) map[string]json.RawMessage {
	raw, ok := x.Of(p.Name)[mark]
	if !ok {
		return nil
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil
	}
	return o
}

// Body renders a request body as it is (Check says what it must hold).
func (p Params) Body(r *neutral.SpeechRequest, opt wire.EncodeOptions) []byte {
	var b wirejson.Builder
	if u := p.object(r.Extra, markUser); r.User != "" || u != nil {
		var ub wirejson.Builder
		if r.User != "" {
			ub.Set("uid", r.User)
		}
		ub.Merge(u)
		b.Set("user", json.RawMessage(ub.Bytes()))
	}
	var q wirejson.Builder
	if r.SSML {
		q.Set("ssml", r.Text)
	} else if r.Text != "" {
		q.Set("text", r.Text)
	}
	if r.Voice != nil && r.Voice.Ref != nil {
		q.Set("speaker", r.Voice.Ref.ID)
	}
	var a wirejson.Builder
	if v, _, _ := p.Pick(r.Output, opt.Model); v != "" {
		a.Set("format", v)
	}
	if r.Output.SampleRate != nil {
		a.Set("sample_rate", *r.Output.SampleRate)
	}
	if r.Output.Bitrate != nil {
		a.Set("bit_rate", *r.Output.Bitrate)
	}
	if r.Speed != nil {
		a.Set("speech_rate", rateOf(*r.Speed))
	}
	if len(r.Timestamps) > 0 {
		if f := p.TimestampField(r); f != "" {
			a.Set(f, true)
		}
	}
	a.Merge(p.object(r.Extra, markAudioParams))
	if len(a.Bytes()) > 2 {
		q.Set("audio_params", json.RawMessage(a.Bytes()))
	}
	if add := p.object(r.Extra, markAdditions); r.Language != "" || r.Instructions != "" || add != nil {
		var x wirejson.Builder
		if r.Language != "" {
			x.Set("explicit_language", r.Language)
		}
		if r.Instructions != "" {
			x.Set("context_texts", []string{r.Instructions})
		}
		x.Merge(add)
		q.Set("additions", string(x.Bytes()))
	}
	q.Merge(p.object(r.Extra, markReqParams))
	b.Set("req_params", json.RawMessage(q.Bytes()))
	b.Merge(mediawire.Wire(r.Extra, p.Name))
	return b.Bytes()
}

// keep keeps the members of a nested object the codec did not take, under a private marker.
func (p Params) keep(x *neutral.Extra, mark string, o wirejson.Object) {
	if len(o) == 0 {
		return
	}
	var b wirejson.Builder
	b.Merge(o)
	x.Set(p.Name, mark, b.Bytes())
}

// readParams reads req_params into r.
func (p Params) readParams(raw []byte, r *neutral.SpeechRequest) error {
	q, err := vsapi.Parse(raw)
	if err != nil {
		return err
	}
	if _, ok := q["ssml"]; ok {
		if _, err := q.Take("ssml", &r.Text); err != nil {
			return fmt.Errorf("ssml: %w", err)
		}
		r.SSML = r.Text != ""
	} else if _, err := q.Take("text", &r.Text); err != nil {
		return fmt.Errorf("text: %w", err)
	}
	var speaker string
	if ok, err := q.Take("speaker", &speaker); err != nil {
		return fmt.Errorf("speaker: %w", err)
	} else if ok {
		r.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: speaker, Origin: p.Name}}
	}
	if raw, ok := q.TakeRaw("audio_params"); ok {
		if err := p.readAudioParams(raw, r); err != nil {
			return fmt.Errorf("audio_params.%w", err)
		}
	}
	if raw, ok := q["additions"]; ok {
		if s, isStr := jsonscan.String(raw); isStr {
			if a, err := vsapi.Parse([]byte(s)); err == nil {
				delete(q, "additions")
				p.readAdditions(a, r)
			}
		}
	}
	p.keep(&r.Extra, markReqParams, q)
	return nil
}

// readAudioParams reads audio_params into r: format (a value the table lists), sample rate, bitrate,
// speech rate, the timestamp fields when true.
func (p Params) readAudioParams(raw []byte, r *neutral.SpeechRequest) error {
	a, err := vsapi.Parse(raw)
	if err != nil {
		return err
	}
	if v, ok := a["format"]; ok {
		if s, isStr := jsonscan.String(v); isStr && s != "" {
			if f, ok := wire.AudioFormatValueOf(s, p.Formats); ok {
				r.Output = f
				delete(a, "format")
			}
		}
	}
	for _, f := range [...]struct {
		name string
		v    **int
	}{{"sample_rate", &r.Output.SampleRate}, {"bit_rate", &r.Output.Bitrate}} {
		if v, ok := a[f.name]; ok {
			if n, isInt := jsonscan.Int(v); isInt {
				*f.v = &n
				delete(a, f.name)
			}
		}
	}
	if v, ok := a["speech_rate"]; ok {
		if _, err := neutral.ParseDecimal(string(v)); err == nil {
			if s, ok := speedOf(string(v)); ok {
				r.Speed = &s
				delete(a, "speech_rate")
			}
		}
	}
	for _, f := range [...]string{FieldTimestamp, FieldSubtitle} {
		if v, ok := a[f]; ok && string(v) == "true" && r.Timestamps == nil {
			r.Timestamps = []string{"sentence", "word"}
			mediawire.SetMark(&r.Extra, p.Name, markTimestamp, f)
			delete(a, f)
		}
	}
	p.keep(&r.Extra, markAudioParams, a)
	return nil
}

// readAdditions reads the additions object into r: explicit_language where it is one language tag,
// context_texts where it holds one string; the rest is kept.
func (p Params) readAdditions(a wirejson.Object, r *neutral.SpeechRequest) {
	if v, ok := a["explicit_language"]; ok {
		if s, isStr := jsonscan.String(v); isStr && languageTag(s) {
			r.Language = s
			delete(a, "explicit_language")
		}
	}
	if v, ok := a["context_texts"]; ok {
		var l []string
		if json.Unmarshal(v, &l) == nil && len(l) == 1 && l[0] != "" {
			r.Instructions = l[0]
			delete(a, "context_texts")
		}
	}
	if len(a) > 0 || r.Language == "" && r.Instructions == "" { // an empty object is kept too
		var b wirejson.Builder
		b.Merge(a)
		r.Extra.Set(p.Name, markAdditions, b.Bytes())
	}
}
