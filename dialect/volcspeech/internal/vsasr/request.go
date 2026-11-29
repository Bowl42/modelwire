// Package vsasr is what Doubao Speech's two recognition APIs share: the request body, the same for flash
// recognition (less callback, callback_data and the customer-service fields, per its page) and the
// recorded-file recognition it refers to, and the recognition result.
//
// Request (https://www.volcengine.com/docs/6561/1354868, its field table; read 2026-11-20):
//   - audio.url ("required" on the file API) is the neutral Audio's URL; audio.data (flash only: "base64 of
//     the audio", one of url and data) its bytes, written as a lazy base64 segment.
//   - audio.format ("container: raw / wav / mp3 / ogg", required on the file API), audio.codec ("raw /
//     opus, default raw (pcm)"), audio.rate (default 16000), audio.bits (default 16, "only 16 bits") and
//     audio.channel (1 or 2, default 1) are the neutral Input: raw is no container (samples), mp3 an MP3
//     stream, codec raw PCM; bits is the PCM layout's bit depth (the page states no sample encoding or byte
//     order, so a layout naming them is not representable).
//   - audio.language is the one neutral language (zh-CN, en-US, ...).
//   - request.model_name ("required; only bigmodel for now") is written as bigmodel, the one value the page
//     allows, unless the request was read with another (kept).
//   - request.enable_speaker_info (speaker clustering, default false) is Diarize; request.show_utterances
//     true ("output pauses, sentences and words") is Timestamps (["segment", "word"]); a false one is kept.
//   - request.corpus.context holding only hot words ("{\"hotwords\":[{\"word\":...}]}", a JSON string,
//     "up to 5000 words") is Keywords, without weights; another context (a dialogue context) is kept.
//   - user.uid is User.
//   - enable_itn, enable_punc, enable_ddc, enable_channel_split, enable_lid, vad_segment, end_window_size,
//     sensitive_words_filter, corpus.boosting_table_name and the rest stay in Extra under the dialect's name
//     (nested members under the private markers "@user", "@audio", "@request", "@corpus").
//
// Result: audio_info.duration (milliseconds) is the exact Seconds (one that is no integer of 0 or more is
// no Seconds: it stays in Extra as it came, the answer's Usage holding only its Unread entry,
// "audio_info.duration"); result.text the Text; result.utterances the Segments (ID s0, s1, ...;
// start_time and end_time in milliseconds; definite and additions kept in the segment's Extra) and their
// words (confidence, blank_duration kept in the word's Extra). Nothing else in the result names the model
// or reports usage. Members not known are kept in Extra ("@audio_info", "@result").
package vsasr

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Dialect is one recognition API's rules.
type Dialect struct {
	Name, Title string
	// Data: the audio may come as data (flash); else by URL only.
	Data bool
	// FormatRequired: audio.format is required (the file API's table).
	FormatRequired bool
}

// ModelName is the one request.model_name value the pages give.
const ModelName = "bigmodel"

// The private markers kept in Extra.
const (
	markUser      = "@user"
	markAudio     = "@audio"
	markRequest   = "@request"
	markCorpus    = "@corpus"
	markModelName = "model_name"
)

// Takes are the request fields the body carries.
var takes = []string{"model", "audio", "input", "languages", "keywords", "timestamps", "diarize", "deferred", "stream", "user", "extra"}

// containers and codecs are the audio.format and audio.codec words and what each is.
var containers = [...][2]string{{"raw", "none"}, {"wav", "wav"}, {"mp3", "mpeg_audio"}, {"ogg", "ogg"}}
var codecs = [...][2]string{{"raw", "pcm"}, {"opus", "opus"}}

func wordOf(table [][2]string, v string) string {
	for _, x := range table {
		if x[1] == v {
			return x[0]
		}
	}
	return ""
}

func valueOf(table [][2]string, w string) string {
	for _, x := range table {
		if x[0] == w {
			return x[1]
		}
	}
	return ""
}

// formatWords are the audio.format and audio.codec words of an input format; ok false where it has no
// form: a container or codec without a word, or an MP3 container with another codec.
func formatWords(f neutral.AudioFormat) (format, codec string, ok bool) {
	if f.Container != "" {
		if format = wordOf(containers[:], f.Container); format == "" {
			return "", "", false
		}
	}
	switch f.Codec {
	case "":
	case "mp3":
		if f.Container != "" && f.Container != "mpeg_audio" {
			return "", "", false
		}
		format = "mp3"
	default:
		if f.Container == "mpeg_audio" {
			return "", "", false
		}
		if codec = wordOf(codecs[:], f.Codec); codec == "" {
			return "", "", false
		}
	}
	return format, codec, true
}

// Check states the dialect's rules for a request.
func (x Dialect) Check(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, x.Name, opt.Dialect)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: x.Title + " requires the resource id (X-Api-Resource-Id)"})
	}
	a := &r.Audio
	switch {
	case a.URL == "" && a.Data == nil && a.FileID == "":
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "audio", Message: x.Title + " requires the audio"})
	case a.URL == "" && (!x.Data || a.Data == nil):
		msg := x.Title + " takes the audio by URL only"
		if x.Data {
			msg = x.Title + " takes the audio by URL or as data, not by file id"
		}
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio", Message: msg})
	case a.URL != "" && a.Data != nil:
		d.Add(wire.Unrep("media_source_unrepresentable", "audio.data", wire.ImpactRemovesInput, "%s takes the audio by URL or as data, one of them", x.Title))
	}
	wire.UnsentMediaAt(d, func() string { return "audio" }, x.Title+" audio", a, "url", "data")
	if f, ok := x.inputFormat(r.Input); !ok {
		d.Add(wire.Unrep("value_unrepresentable", "input", wire.ImpactRemovesSetting, "audio.format and audio.codec have no word for the input's container or codec"))
	} else if x.FormatRequired && f == "" && object(r.Extra, x.Name, markAudio)["format"] == nil {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "input.container",
			Message: x.Title + " requires the audio's container (audio.format: raw, wav, mp3, ogg)"})
	}
	if p := r.Input.PCM; p != nil && (p.Encoding != "" || p.Endian != "") {
		d.Add(wire.Unrep("field_unrepresentable", "input.pcm", wire.ImpactRemovesSetting, "%s takes the bit depth of samples only (audio.bits)", x.Title))
	}
	if r.Input.Bitrate != nil {
		d.Add(wire.Unrep("field_unrepresentable", "input.bitrate", wire.ImpactRemovesSetting, "%s has no bitrate", x.Title))
	}
	if r.Task == neutral.TaskTranslate {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "task",
			Message: x.Title + " transcribes; it does not translate"})
	}
	if len(r.Languages) > 1 {
		d.Add(wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "languages",
			Message: "audio.language takes one language", Actions: []wire.Action{
				wire.Set("keep_first", wire.ImpactChangesGenerationControl, "languages", r.Languages[:1]),
				wire.Remove(wire.ImpactChangesGenerationControl, "languages")}})
	}
	for i, k := range r.Keywords {
		if k.Weight != nil {
			d.Add(wire.Unrep("field_unrepresentable", "keywords["+strconv.Itoa(i)+"].weight", wire.ImpactChangesGenerationControl,
				"hot words have no weight"))
		}
	}
	if len(r.Keywords) > 0 {
		if _, kept := object(r.Extra, x.Name, markCorpus)["context"]; kept {
			d.Add(wire.Unrep("field_unrepresentable", "keywords", wire.ImpactChangesGenerationControl,
				"corpus.context holds the context kept in Extra; hot words go in it only alone"))
		}
	}
	together := len(r.Timestamps) == 2 && r.Timestamps[0] == "segment" && r.Timestamps[1] == "word"
	for _, ts := range r.Timestamps {
		if ts != "segment" && ts != "word" {
			d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting, "%s gives utterances with their words only", x.Title))
			together = true // reported: no note besides
			break
		}
	}
	if len(r.Timestamps) > 0 && !together {
		// show_utterances turns on both: an answer has utterances (segments) and their words
		d.Note("timestamps_together", "timestamps", "%s gives utterances and their words together (show_utterances): asked as segment and word", x.Title)
	}
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: x.Title + " answers whole, not as a stream", Actions: []wire.Action{wire.Remove(wire.ImpactChangesRepresentation, "stream")}})
	}
	if r.Speakers != nil {
		d.Add(wire.Unrep("field_unrepresentable", "speakers", wire.ImpactRemovesSetting, "%s takes no speaker count or known speakers", x.Title))
	}
	skip := []string{"deferred"}
	wire.UnsentFields(d, x.Title, r, takes, skip...)
}

// inputFormat is the audio.format word of an input format ("" for none); ok false where it has none.
func (x Dialect) inputFormat(f neutral.AudioFormat) (string, bool) {
	w, _, ok := formatWords(f)
	return w, ok
}

// object is a kept object marker's members, nil where absent.
func object(x neutral.Extra, dialect, mark string) map[string]json.RawMessage {
	raw, ok := x.Of(dialect)[mark]
	if !ok {
		return nil
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil
	}
	return o
}

// keep keeps the members of a nested object the codec did not take, under a private marker.
func keep(x *neutral.Extra, dialect, mark string, o wirejson.Object) {
	if len(o) == 0 {
		return
	}
	var b wirejson.Builder
	b.Merge(o)
	x.Set(dialect, mark, b.Bytes())
}

// sentinel is the JSON string written where the audio's base64 goes, split there for a lazy segment (it
// cannot come from a caller's text: JSON escapes NUL).
var sentinel = []byte(`"\u0000modelwire-audio\u0000"`)

// Body renders a request's body (Check says what it must hold): the audio's data as a lazy base64
// segment.
func (x Dialect) Body(r *neutral.TranscriptionRequest) body.Body {
	var b wirejson.Builder
	if u := object(r.Extra, x.Name, markUser); r.User != "" || u != nil {
		var ub wirejson.Builder
		if r.User != "" {
			ub.Set("uid", r.User)
		}
		ub.Merge(u)
		b.Set("user", json.RawMessage(ub.Bytes()))
	}
	var a wirejson.Builder
	switch {
	case r.Audio.URL != "":
		a.Set("url", r.Audio.URL)
	case r.Audio.Data != nil:
		a.Set("data", json.RawMessage(sentinel))
	}
	if len(r.Languages) > 0 {
		a.Set("language", r.Languages[0])
	}
	if format, codec, ok := formatWords(r.Input); ok {
		if format != "" {
			a.Set("format", format)
		}
		if codec != "" {
			a.Set("codec", codec)
		}
	}
	if r.Input.SampleRate != nil {
		a.Set("rate", *r.Input.SampleRate)
	}
	if r.Input.PCM != nil && r.Input.PCM.BitDepth != 0 {
		a.Set("bits", r.Input.PCM.BitDepth)
	}
	if r.Input.Channels != nil {
		a.Set("channel", *r.Input.Channels)
	}
	a.Merge(object(r.Extra, x.Name, markAudio))
	b.Set("audio", json.RawMessage(a.Bytes()))
	var q wirejson.Builder
	name := mediawire.Mark(r.Extra, x.Name, markModelName)
	if name == "" {
		name = ModelName
	}
	q.Set("model_name", name)
	if r.Diarize != nil {
		q.Set("enable_speaker_info", *r.Diarize)
	}
	if len(r.Timestamps) > 0 {
		q.Set("show_utterances", true)
	}
	if c := object(r.Extra, x.Name, markCorpus); len(r.Keywords) > 0 || c != nil {
		var cb wirejson.Builder
		if len(r.Keywords) > 0 {
			cb.Set("context", string(appendHotwords(nil, r.Keywords)))
		}
		cb.Merge(c)
		q.Set("corpus", json.RawMessage(cb.Bytes()))
	}
	q.Merge(object(r.Extra, x.Name, markRequest))
	b.Set("request", json.RawMessage(q.Bytes()))
	b.Merge(mediawire.Wire(r.Extra, x.Name))
	js := b.Bytes()
	if i := bytes.Index(js, sentinel); i >= 0 && r.Audio.URL == "" {
		return body.New(body.Raw(js[:i+1]), body.Base64(r.Audio.Data), body.Raw(js[i+len(sentinel)-1:]))
	}
	return body.Bytes(js)
}

// appendHotwords appends the hot words context {"hotwords":[{"word":...},...]}.
func appendHotwords(b []byte, ks []neutral.Keyword) []byte {
	b = append(b, `{"hotwords":[`...)
	for i, k := range ks {
		if i > 0 {
			b = append(b, ',')
		}
		w, _ := json.Marshal(k.Text)
		b = append(append(append(b, `{"word":`...), w...), '}')
	}
	return append(b, "]}"...)
}

// hotwords reads a context that holds hot words only; ok false for any other.
func hotwords(s string) ([]neutral.Keyword, bool) {
	o, err := vsapi.Parse([]byte(s))
	if err != nil || len(o) != 1 || o["hotwords"] == nil {
		return nil, false
	}
	var ws []map[string]json.RawMessage
	if json.Unmarshal(o["hotwords"], &ws) != nil || len(ws) == 0 {
		return nil, false
	}
	out := make([]neutral.Keyword, 0, len(ws))
	for _, w := range ws {
		var t string
		if len(w) != 1 || w["word"] == nil || json.Unmarshal(w["word"], &t) != nil {
			return nil, false
		}
		out = append(out, neutral.Keyword{Text: t})
	}
	return out, true
}

// Decode reads a request body into r (whose Model and request id the codec read from the headers): a
// member named twice is an error.
func (x Dialect) Decode(b []byte, r *neutral.TranscriptionRequest) error {
	o, err := vsapi.Parse(b)
	if err != nil {
		return err
	}
	if raw, ok := o.TakeRaw("user"); ok {
		u, err := vsapi.Parse(raw)
		if err != nil {
			return fmt.Errorf("user: %w", err)
		}
		if _, err := u.Take("uid", &r.User); err != nil {
			return fmt.Errorf("user.uid: %w", err)
		}
		keep(&r.Extra, x.Name, markUser, u)
	}
	raw, ok := o.TakeRaw("audio")
	if !ok {
		return fmt.Errorf("no audio")
	}
	if err := x.decodeAudio(raw, r); err != nil {
		return fmt.Errorf("audio.%w", err)
	}
	raw, ok = o.TakeRaw("request")
	if !ok {
		return fmt.Errorf("no request")
	}
	if err := x.decodeParams(raw, r); err != nil {
		return fmt.Errorf("request.%w", err)
	}
	mediawire.Keep(&r.Extra, x.Name, o.Rest())
	return nil
}

func (x Dialect) decodeAudio(raw []byte, r *neutral.TranscriptionRequest) error {
	a, err := vsapi.Parse(raw)
	if err != nil {
		return err
	}
	if _, err := a.Take("url", &r.Audio.URL); err != nil {
		return fmt.Errorf("url: %w", err)
	}
	if v, ok := a["data"]; ok && x.Data {
		s, isStr := jsonscan.String(v)
		if !isStr {
			return fmt.Errorf("data: not a string")
		}
		if r.Audio.Data, err = base64.StdEncoding.DecodeString(s); err != nil {
			return fmt.Errorf("data: %w", err)
		}
		delete(a, "data")
	}
	var lang string
	if ok, err := a.Take("language", &lang); err != nil {
		return fmt.Errorf("language: %w", err)
	} else if ok && lang != "" {
		r.Languages = []string{lang}
	}
	if v, ok := a["format"]; ok {
		if s, _ := jsonscan.String(v); valueOf(containers[:], s) != "" {
			r.Input.Container = valueOf(containers[:], s)
			if s == "mp3" {
				r.Input.Codec = "mp3"
			}
			delete(a, "format")
		}
	}
	if v, ok := a["codec"]; ok && r.Input.Codec == "" {
		if s, _ := jsonscan.String(v); valueOf(codecs[:], s) != "" {
			r.Input.Codec = valueOf(codecs[:], s)
			delete(a, "codec")
		}
	}
	for _, f := range [...]struct {
		name string
		v    **int
	}{{"rate", &r.Input.SampleRate}, {"channel", &r.Input.Channels}} {
		if v, ok := a[f.name]; ok {
			if n, isInt := jsonscan.Int(v); isInt {
				*f.v = &n
				delete(a, f.name)
			}
		}
	}
	if v, ok := a["bits"]; ok {
		if n, isInt := jsonscan.Int(v); isInt && n > 0 {
			r.Input.PCM = &neutral.PCMLayout{BitDepth: n}
			delete(a, "bits")
		}
	}
	keep(&r.Extra, x.Name, markAudio, a)
	return nil
}

func (x Dialect) decodeParams(raw []byte, r *neutral.TranscriptionRequest) error {
	q, err := vsapi.Parse(raw)
	if err != nil {
		return err
	}
	var name string
	if ok, err := q.Take("model_name", &name); err != nil {
		return fmt.Errorf("model_name: %w", err)
	} else if ok && name != ModelName {
		mediawire.SetMark(&r.Extra, x.Name, markModelName, name)
	}
	var on bool
	if ok, err := q.Take("enable_speaker_info", &on); err != nil {
		return fmt.Errorf("enable_speaker_info: %w", err)
	} else if ok {
		r.Diarize = &on
	}
	if v, ok := q["show_utterances"]; ok && string(v) == "true" {
		r.Timestamps = []string{"segment", "word"}
		delete(q, "show_utterances")
	}
	if raw, ok := q.TakeRaw("corpus"); ok {
		c, err := vsapi.Parse(raw)
		if err != nil {
			return fmt.Errorf("corpus: %w", err)
		}
		if v, ok := c["context"]; ok {
			if s, isStr := jsonscan.String(v); isStr {
				if ks, ok := hotwords(s); ok {
					r.Keywords = ks
					delete(c, "context")
				}
			}
		}
		if len(c) == 0 && r.Keywords == nil {
			q["corpus"] = raw // an empty corpus, kept as it came
		} else {
			keep(&r.Extra, x.Name, markCorpus, c)
		}
	}
	keep(&r.Extra, x.Name, markRequest, q)
	return nil
}

// FieldPaths are the request fields whose defaults the recorded-file page states: audio.codec (raw: PCM),
// audio.rate (16000), audio.bits (16), audio.channel (1) and request.enable_speaker_info (false).
var FieldPaths = []wire.FieldPath{
	{Path: "input.codec", Field: "audio.codec", Value: codecValue},
	{Path: "input.sample_rate", Field: "audio.rate", Value: intValue},
	{Path: "input.pcm.bit_depth", Field: "audio.bits", Value: intValue},
	{Path: "input.channels", Field: "audio.channel", Value: intValue},
	{Path: "diarize", Field: "request.enable_speaker_info"},
}

func intValue(v any, _ *catalog.Model) (any, bool) {
	if x, ok := v.(float64); ok && x == float64(int(x)) {
		return int(x), true
	}
	return nil, false
}

func codecValue(v any, _ *catalog.Model) (any, bool) {
	if s, ok := v.(string); ok {
		if c := valueOf(codecs[:], s); c != "" {
			return c, true
		}
	}
	return nil, false
}

// EncodeError writes an error as the status headers over an empty body, with the status of its kind.
func EncodeError(origin string, e *neutral.Error) *wire.Response {
	h := http.Header{}
	h.Set(vsapi.StatusHeader, strconv.Itoa(vsapi.CodeOf(origin, e)))
	h.Set(vsapi.MessageHeader, e.Message)
	return &wire.Response{Status: vsapi.HTTPStatus(origin, e), Headers: h}
}
