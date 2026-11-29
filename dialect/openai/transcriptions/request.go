package transcriptions

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/Bowl42/modelwire/dialect/openai/internal/audiowire"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// The codec's private markers in Extra (never sent): how the request was written, where the neutral form
// leaves it open.
const (
	markForm      = "form"            // "json": OpenRouter's JSON form
	markFile      = "file"            // "file_base64": Zhipu's base64 field carried the audio
	markInFormat  = "input_format"    // the JSON form's input_audio.format word
	markLanguages = "languages"       // "list": languages[] carried the languages (one or more)
	markKeywords  = "keywords"        // the field the keywords came in, where not keywords[]
	markFormat    = "response_format" // verbose_json or diarized_json, as asked
	markDiarize   = "diarize"         // "field": OpenRouter's diarize member carried Diarize
	markUser      = "user"            // "user_id": Zhipu's field carried User
	markStream    = "stream"          // "false": the request said stream false
)

// responseFormat is the response_format a request asks for: Format, a json answer as verbose_json or
// diarized_json where the request asks for timings or speaker labels (or was decoded so); "" where it
// names none.
func (c codec) responseFormat(r *neutral.TranscriptionRequest) string {
	if r.Format != "json" {
		return r.Format
	}
	if m := mark(r.Extra, c.Name(), markFormat); m != "" {
		return m
	}
	if r.Diarize != nil && *r.Diarize && mark(r.Extra, c.Name(), markDiarize) != "field" {
		return "diarized_json"
	}
	if len(r.Timestamps) > 0 {
		return "verbose_json"
	}
	return "json"
}

// keywordField is the field the keywords go in: keywords[] unless the request came with another.
func (c codec) keywordField(r *neutral.TranscriptionRequest) string {
	if f := mark(r.Extra, c.Name(), markKeywords); f != "" {
		return f
	}
	return fieldKeywords
}

// EncodeRequest writes the multipart form (or OpenRouter's JSON form, where the request was decoded from
// one): the audio, model, language or languages[], prompt, response_format, temperature,
// timestamp_granularities[], the keywords, the known speakers, stream, diarize, user, then the dialect's
// Extra in name order (a JSON array as one part per element).
func (c codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if !c.translate && mark(r.Extra, Name, markForm) == "json" {
		return c.encodeJSON(r)
	}
	name := c.Name()
	var f form.Form
	switch a := &r.Audio; {
	case a.Data != nil && mark(r.Extra, name, markFile) == "file_base64":
		f.AddBase64("file_base64", "", a.Data)
	case a.Data != nil:
		f.AddFile("file", mediawire.FileName(*a, "audio"), a.MIMEType, a.Data)
	case a.URL != "":
		f.Add("source_url", a.URL)
	default:
		return nil, fmt.Errorf("%s: the request has no audio", name)
	}
	if r.Model != "" {
		f.Add("model", r.Model)
	}
	if len(r.Languages) == 1 && mark(r.Extra, name, markLanguages) != "list" {
		f.Add("language", r.Languages[0])
	} else {
		for _, l := range r.Languages {
			f.Add(fieldLanguages, l)
		}
	}
	if r.Prompt != "" {
		f.Add("prompt", r.Prompt)
	}
	if rf := c.responseFormat(r); rf != "" {
		f.Add("response_format", rf)
	}
	if r.Temperature != nil {
		f.Add("temperature", strconv.FormatFloat(*r.Temperature, 'f', -1, 64))
	}
	for _, t := range r.Timestamps {
		f.Add(fieldTimestamps, t)
	}
	kw := c.keywordField(r)
	for _, k := range r.Keywords {
		f.Add(kw, k.Text)
	}
	if s := r.Speakers; s != nil {
		for _, k := range s.Known {
			f.Add(fieldNames, k.Name)
		}
		for _, k := range s.Known {
			f.AddBase64(fieldRefs, "data:"+k.Reference.MIMEType+";base64,", k.Reference.Data)
		}
	}
	switch {
	case r.Stream == neutral.FramingEvents:
		f.Add("stream", "true")
	case mark(r.Extra, name, markStream) == "false":
		f.Add("stream", "false")
	}
	if r.Diarize != nil && mark(r.Extra, name, markDiarize) == "field" {
		f.Add("diarize", strconv.FormatBool(*r.Diarize))
	}
	if r.User != "" {
		if mark(r.Extra, name, markUser) == "user_id" {
			f.Add("user_id", r.User)
		} else {
			f.Add("user", r.User)
		}
	}
	extra := mediawire.Wire(r.Extra, name)
	for _, k := range mediawire.SortedKeys(extra) {
		if err := addExtra(&f, k, extra[k]); err != nil {
			return nil, fmt.Errorf("%s: extra %s: %w", name, k, err)
		}
	}
	b, ct, err := f.Encode()
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: http.MethodPost, Path: c.path(), Headers: http.Header{wire.HeaderContentType: {ct}}, Body: b}, nil
}

// addExtra writes a member kept in Extra as form fields: a JSON array of strings as one part per element
// (a list field given several times), any other value as FormValue writes it.
func addExtra(f *form.Form, k string, raw json.RawMessage) error {
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] == '[' && strings.HasSuffix(k, "[]") || k == fieldHotwords || k == fieldKeytermsOR {
		var items []string
		if err := json.Unmarshal(raw, &items); err == nil {
			for _, it := range items {
				f.Add(k, it)
			}
			return nil
		}
	}
	f.Add(k, mediawire.FormValue(raw))
	return nil
}

// encodeJSON writes OpenRouter's JSON form: model, input_audio (data written lazily as base64, or url,
// with its format word), language, prompt, response_format, temperature, timestamp_granularities,
// keyterms, diarize, user, then Extra in name order.
func (c codec) encodeJSON(r *neutral.TranscriptionRequest) (*wire.Outbound, error) {
	var b wirejson.Builder
	var lazy audiowire.Lazy
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	var ia wirejson.Builder
	switch a := &r.Audio; {
	case a.Data != nil:
		ia.Set("data", lazy.Media("", a.Data))
	case a.URL != "":
		ia.Set("url", a.URL)
	default:
		return nil, fmt.Errorf("%s: the request has no audio", Name)
	}
	if f := mark(r.Extra, Name, markInFormat); f != "" {
		ia.Set("format", f)
	}
	b.Set("input_audio", json.RawMessage(ia.Bytes()))
	if len(r.Languages) > 0 {
		b.Set("language", r.Languages[0])
	}
	if r.Prompt != "" {
		b.Set("prompt", r.Prompt)
	}
	if rf := c.responseFormat(r); rf != "" {
		b.Set("response_format", rf)
	}
	if r.Temperature != nil {
		b.Set("temperature", *r.Temperature)
	}
	if len(r.Timestamps) > 0 {
		b.Set("timestamp_granularities", r.Timestamps)
	}
	if len(r.Keywords) > 0 {
		kw := make([]string, len(r.Keywords))
		for i, k := range r.Keywords {
			kw[i] = k.Text
		}
		b.Set("keyterms", kw)
	}
	if r.Diarize != nil {
		b.Set("diarize", *r.Diarize)
	}
	if r.User != "" {
		b.Set("user", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	body, err := lazy.Body(b.Bytes())
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body}, nil
}

// DecodeRequest reads the multipart form (or, on transcriptions, OpenRouter's JSON form) strictly: a
// field given twice that the dialect does not declare repeatable, or a JSON member named twice, is an
// error. The audio file's bytes alias w.Body; base64 audio is decoded.
func (c codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	ct := w.Headers.Get(wire.HeaderContentType)
	if !c.translate && !form.IsMultipart(ct) {
		return c.decodeJSON(w.Body)
	}
	name := c.Name()
	parts, err := form.Scan(nil, ct, w.Body, c.formOptions())
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", name, err)
	}
	r := &neutral.TranscriptionRequest{}
	if c.translate {
		r.Task = neutral.TaskTranslate
	}
	var (
		file, haveLang   bool
		lang, b64, url   string
		haveB64, haveURL bool
		langs, names     []string
		refs             []neutral.Media
		kws              = map[string][]string{}
		lists            = map[string][]string{}
		rf               string
	)
	for i := range parts {
		x := &parts[i]
		key := string(x.Name)
		if x.File() {
			if key != "file" {
				return nil, fmt.Errorf("%s request: unexpected file field %q", name, key)
			}
			r.Audio = neutral.Media{MIMEType: string(x.ContentType), Data: x.Value, Filename: x.BaseName()}
			file = true
			continue
		}
		v, err := x.Text()
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", name, err)
		}
		if c.translate {
			switch key {
			case "model", "prompt", "response_format", "temperature":
			default:
				r.Extra.Set(name, key, mediawire.FormJSON(v))
				continue
			}
		}
		switch key {
		case "model":
			r.Model = v
		case "prompt":
			r.Prompt = v
		case "response_format":
			rf = v
		case "temperature":
			t, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil, fmt.Errorf("%s request: temperature: %w", name, err)
			}
			r.Temperature = &t
		case "file_base64":
			b64, haveB64 = v, true
		case "source_url":
			url, haveURL = v, true
		case "language":
			lang, haveLang = v, true
		case fieldLanguages:
			langs = append(langs, v)
		case fieldKeywords, fieldKeyterms, fieldKeytermsOR, fieldHotwords:
			kws[key] = append(kws[key], v)
		case fieldTimestamps:
			r.Timestamps = append(r.Timestamps, v)
		case fieldNames:
			names = append(names, v)
		case fieldRefs:
			m := dataurl.Parse(v)
			if m.Data == nil {
				return nil, fmt.Errorf("%s request: %s is not a base64 data URL", name, fieldRefs)
			}
			refs = append(refs, m)
		case "stream":
			switch v {
			case "true":
				r.Stream = neutral.FramingEvents
			case "false":
				mediawire.SetMark(&r.Extra, name, markStream, "false")
			default:
				return nil, fmt.Errorf("%s request: stream is not true or false: %.64q", name, v)
			}
		case "diarize":
			d, err := strconv.ParseBool(v)
			if err != nil || v != "true" && v != "false" {
				return nil, fmt.Errorf("%s request: diarize is not true or false: %.64q", name, v)
			}
			r.Diarize = &d
			mediawire.SetMark(&r.Extra, name, markDiarize, "field")
		case "user":
			r.User = v
		case "user_id":
			if r.User != "" {
				r.Extra.Set(name, key, mediawire.JSON(v))
				continue
			}
			r.User = v
			mediawire.SetMark(&r.Extra, name, markUser, "user_id")
		case fieldInclude:
			lists[key] = append(lists[key], v)
		default:
			r.Extra.Set(name, key, mediawire.FormJSON(v))
		}
	}
	// the audio: the file, else file_base64, else source_url; what else came stays in Extra
	switch {
	case file:
	case haveB64:
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("%s request: file_base64: %w", name, err)
		}
		r.Audio = neutral.Media{Data: data}
		mediawire.SetMark(&r.Extra, name, markFile, "file_base64")
		haveB64 = false
	case haveURL:
		r.Audio = neutral.Media{URL: url}
		haveURL = false
	}
	if haveB64 {
		r.Extra.Set(name, "file_base64", mediawire.JSON(b64))
	}
	if haveURL {
		r.Extra.Set(name, "source_url", mediawire.JSON(url))
	}
	switch {
	case haveLang:
		r.Languages = []string{lang}
		if len(langs) > 0 {
			lists[fieldLanguages] = langs
		}
	case len(langs) > 0:
		r.Languages = langs
		mediawire.SetMark(&r.Extra, name, markLanguages, "list")
	}
	took := false
	for _, k := range [...]string{fieldKeywords, fieldKeyterms, fieldKeytermsOR, fieldHotwords} {
		vs, ok := kws[k]
		switch {
		case !ok:
		case !took:
			took = true
			for _, v := range vs {
				r.Keywords = append(r.Keywords, neutral.Keyword{Text: v})
			}
			if k != fieldKeywords {
				mediawire.SetMark(&r.Extra, name, markKeywords, k)
			}
		default:
			lists[k] = vs
		}
	}
	for _, k := range [...]string{fieldInclude, fieldLanguages, fieldKeywords, fieldKeyterms, fieldKeytermsOR, fieldHotwords} {
		if vs, ok := lists[k]; ok {
			r.Extra.Set(name, k, mediawire.JSON(vs))
		}
	}
	c.setFormat(r, rf)
	if len(names) != len(refs) {
		return nil, fmt.Errorf("%s request: %d known speaker names, %d references", name, len(names), len(refs))
	}
	if len(names) > 0 {
		r.Speakers = &neutral.SpeakerHints{}
		for i := range names {
			r.Speakers.Known = append(r.Speakers.Known, neutral.KnownSpeaker{Name: names[i], Reference: refs[i]})
		}
	}
	return r, nil
}

// setFormat reads response_format: text, json, srt and vtt are Format; verbose_json and diarized_json are
// Format json (diarized_json with Diarize, where no diarize field says otherwise), the word kept; another
// value stays in Extra.
func (c codec) setFormat(r *neutral.TranscriptionRequest, rf string) {
	name := c.Name()
	switch rf {
	case "":
	case "text", "json", "srt", "vtt":
		r.Format = rf
	case "verbose_json":
		r.Format = "json"
		if len(r.Timestamps) == 0 || mark(r.Extra, name, markDiarize) == "field" {
			mediawire.SetMark(&r.Extra, name, markFormat, rf)
		}
	case "diarized_json":
		r.Format = "json"
		if r.Diarize == nil {
			t := true
			r.Diarize = &t
		} else {
			mediawire.SetMark(&r.Extra, name, markFormat, rf)
		}
	default:
		r.Extra.Set(name, "response_format", mediawire.JSON(rf))
	}
}

// decodeJSON reads OpenRouter's JSON form.
func (c codec) decodeJSON(body []byte) (*neutral.TranscriptionRequest, error) {
	o, err := audiowire.Parse(Name+" request", body)
	if err != nil {
		return nil, err
	}
	r := &neutral.TranscriptionRequest{Model: o.String("model"), Prompt: o.String("prompt"), User: o.String("user")}
	mediawire.SetMark(&r.Extra, Name, markForm, "json")
	raw, ok := o.TakeRaw("input_audio")
	if !ok {
		return nil, fmt.Errorf("%s request: no input_audio", Name)
	}
	ia, err := audiowire.Parse(Name+" request: input_audio", raw)
	if err != nil {
		return nil, err
	}
	var s string
	switch {
	case ia["data"] != nil:
		if _, err := ia.Take("data", &s); err != nil {
			return nil, fmt.Errorf("%s request: input_audio.data: %w", Name, err)
		}
		if r.Audio.Data, err = base64.StdEncoding.DecodeString(s); err != nil {
			return nil, fmt.Errorf("%s request: input_audio.data: %w", Name, err)
		}
	case ia["url"] != nil:
		if _, err := ia.Take("url", &r.Audio.URL); err != nil {
			return nil, fmt.Errorf("%s request: input_audio.url: %w", Name, err)
		}
	default:
		return nil, fmt.Errorf("%s request: input_audio has neither data nor url", Name)
	}
	if ok, err := ia.Take("format", &s); err != nil {
		return nil, fmt.Errorf("%s request: input_audio.format: %w", Name, err)
	} else if ok {
		mediawire.SetMark(&r.Extra, Name, markInFormat, s)
	}
	if len(ia) > 0 {
		return nil, fmt.Errorf("%s request: input_audio has members other than data, url and format", Name)
	}
	if l := o.String("language"); l != "" {
		r.Languages = []string{l}
	}
	var t float64
	if ok, err := o.Take("temperature", &t); err != nil {
		return nil, fmt.Errorf("%s request: temperature: %w", Name, err)
	} else if ok {
		r.Temperature = &t
	}
	if _, err := o.Take("timestamp_granularities", &r.Timestamps); err != nil {
		return nil, fmt.Errorf("%s request: timestamp_granularities: %w", Name, err)
	}
	var kws []string
	if _, err := o.Take("keyterms", &kws); err != nil {
		return nil, fmt.Errorf("%s request: keyterms: %w", Name, err)
	}
	for _, k := range kws {
		r.Keywords = append(r.Keywords, neutral.Keyword{Text: k})
	}
	var diarize bool
	if ok, err := o.Take("diarize", &diarize); err != nil {
		return nil, fmt.Errorf("%s request: diarize: %w", Name, err)
	} else if ok {
		r.Diarize = &diarize
		mediawire.SetMark(&r.Extra, Name, markDiarize, "field")
	}
	var rf string
	if _, err := o.Take("response_format", &rf); err != nil {
		return nil, fmt.Errorf("%s request: response_format: %w", Name, err)
	}
	c.setFormat(r, rf)
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// Peek reads the model and the stream flag: of a form, in one scan allocating nothing for a form of up to
// 16 fields (the model shares memory with w.Body); of OpenRouter's JSON form, its members. A model or
// stream given twice is an error.
func (c codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	ct := w.Headers.Get(wire.HeaderContentType)
	name := c.Name()
	var p wire.Peek
	if !c.translate && !form.IsMultipart(ct) {
		var model, stream bool
		it := jsonscan.Open(w.Body)
		for {
			m, ok := it.Next()
			if !ok {
				break
			}
			switch {
			case m.Is("model"):
				if model {
					return p, fmt.Errorf("%s request: model named twice", name)
				}
				model = true
				p.Model, _ = jsonscan.String(w.Body[m.Start:m.End])
			case m.Is("stream"):
				if stream {
					return p, fmt.Errorf("%s request: stream named twice", name)
				}
				stream = true
				p.Stream = string(w.Body[m.Start:m.End]) == "true"
			}
		}
		if err := it.Err(); err != nil {
			return p, fmt.Errorf("%s request: %w", name, err)
		}
		return p, nil
	}
	var buf [16]form.Part
	parts, err := form.Scan(buf[:0], ct, w.Body, c.formOptions())
	if err != nil {
		return p, fmt.Errorf("%s request: %w", name, err)
	}
	for i := range parts {
		x := &parts[i]
		switch {
		case x.Is("model") && !x.File():
			if !utf8.Valid(x.Value) {
				return p, fmt.Errorf("%s request: model: %w", name, form.ErrText)
			}
			if len(x.Value) > 0 {
				p.Model = unsafe.String(&x.Value[0], len(x.Value))
			}
		case x.Is("stream") && !x.File() && !c.translate:
			switch string(x.Value) {
			case "true":
				p.Stream = true
			case "false":
			default:
				return p, fmt.Errorf("%s request: stream is not true or false: %.64q", name, x.Value)
			}
		}
	}
	return p, nil
}
