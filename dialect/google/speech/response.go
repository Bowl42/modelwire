package speech

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Private markers of a response's Extra[Name].
const (
	markCandidate = "@candidate" // the candidate's members besides content
	markAnswer    = "@answer"    // the candidate content's members besides parts and role "model"
)

// DecodeResponse reads a GenerateContentResponse: the audio of its one candidate, its usage and model.
func (codec) DecodeResponse(wr *wire.Response) (*neutral.SpeechResponse, error) {
	return decodeResponse(wr.Body, true)
}

// decodeResponse reads an answer; with data false, an inlineData's data is not decoded (AudioBodies has
// read it as it arrived).
func decodeResponse(body []byte, data bool) (*neutral.SpeechResponse, error) {
	top, err := gc.Parse(body, Name+" response")
	if err != nil {
		return nil, err
	}
	resp := &neutral.SpeechResponse{Origin: Name}
	if m, ok, err := top.String("modelVersion"); err != nil {
		return nil, err
	} else if ok {
		resp.Model = m
	}
	if uraw, ok := top.Take("usageMetadata"); ok {
		u, _, err := gc.ReadUsage(Name, uraw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", Name, err)
		}
		u.Raw = append(json.RawMessage(nil), uraw...)
		resp.Usage = u
	}
	if craw, ok := top.Take("candidates"); ok {
		if err := decodeCandidates(craw, resp, data); err != nil {
			return nil, err
		}
	}
	for k, v := range top.Rest() {
		resp.Extra.Set(Name, k, append(json.RawMessage(nil), v...))
	}
	return resp, nil
}

// decodeCandidates reads the one candidate of an answer.
func decodeCandidates(raw json.RawMessage, resp *neutral.SpeechResponse, data bool) error {
	var list []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' {
		return errors.New(Name + ": candidates is not an array")
	}
	if _, err := jsonscan.Elements(raw, 0, func(a, b int) bool {
		list = append(list, raw[a:b:b])
		return true
	}); err != nil {
		return fmt.Errorf("%s: candidates: %w", Name, err)
	}
	switch len(list) {
	case 0:
		return nil
	case 1:
	default:
		return errors.New(Name + ": an answer of several candidates is not a speech answer")
	}
	c, err := gc.Parse(list[0], "candidates[0]")
	if err != nil {
		return err
	}
	if craw, ok := c.Take("content"); ok {
		co, err := gc.Parse(craw, "candidates[0].content")
		if err != nil {
			return err
		}
		if praw, ok := co.Take("parts"); ok {
			if err := decodeParts(praw, resp, data); err != nil {
				return err
			}
		}
		rest := co.Rest()
		if role, ok := rest["role"]; ok && string(role) == `"model"` {
			delete(rest, "role")
		}
		if len(rest) > 0 {
			resp.Extra.Set(Name, markAnswer, object(rest))
		}
	}
	if rest := c.Rest(); rest != nil {
		resp.Extra.Set(Name, markCandidate, object(rest))
	}
	return nil
}

// decodeParts reads the audio part of a candidate: one inlineData (or fileData) part.
func decodeParts(raw json.RawMessage, resp *neutral.SpeechResponse, data bool) error {
	if len(raw) == 0 || raw[0] != '[' {
		return errors.New(Name + ": parts is not an array")
	}
	n := 0
	var perr error
	if _, err := jsonscan.Elements(raw, 0, func(a, b int) bool {
		p, err := gc.Parse(raw[a:b:b], "a part")
		if err != nil {
			perr = err
			return false
		}
		var media *gc.Object
		file := false
		if v, ok := p.Take("inlineData"); ok {
			media, err = gc.Parse(v, "inlineData")
		} else if v, ok := p.Take("fileData"); ok {
			media, err = gc.Parse(v, "fileData")
			file = true
		} else {
			perr = errors.New(Name + ": a part that is not audio: not documented for a speech answer")
			return false
		}
		if err != nil {
			perr = err
			return false
		}
		if n++; n > 1 {
			perr = errors.New(Name + ": an answer of several audio parts: not documented")
			return false
		}
		if p.Rest() != nil {
			perr = errors.New(Name + ": an audio part with members besides its media: not read")
			return false
		}
		mime, _, err := media.String("mimeType")
		if err != nil {
			perr = err
			return false
		}
		resp.Audio.MIMEType = mime
		if f, ok := formatOfMediaType(mime); ok {
			resp.Format = f
		}
		if file {
			if resp.Audio.URL, _, err = media.String("fileUri"); err != nil {
				perr = err
				return false
			}
		} else if d, ok := media.Take("data"); ok && data {
			s, good := jsonscan.String(d)
			if !good {
				perr = errors.New(Name + ": inlineData.data is not a string")
				return false
			}
			if resp.Audio.Data, err = base64.StdEncoding.DecodeString(s); err != nil {
				perr = fmt.Errorf("%s: inlineData.data: %w", Name, err)
				return false
			}
		}
		media.Take("data")
		if names := media.RestNames(); len(names) > 0 {
			perr = fmt.Errorf("%s: %s of an audio part: not read", Name, names[0])
			return false
		}
		return true
	}); err != nil {
		return fmt.Errorf("%s: parts: %w", Name, err)
	}
	return perr
}

// EncodeResponse writes an answer: the audio as the candidate's one inlineData part (fileData for a
// URL), its finish reason (STOP for an answer of another dialect), usageMetadata and modelVersion. What
// the answer has no member for (seconds, timings, subtitles, a job) is a loss (response_field).
func (codec) EncodeResponse(resp *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	lostFields(resp, opt)
	ex := resp.Extra.Of(Name)
	mime := audioMediaType(resp)
	if resp.Audio.Data != nil || resp.Audio.URL != "" {
		if mime == "" {
			opt.Lost("audio_format", "format", "no inlineData media type describes the audio's format")
		} else if resp.Origin != Name {
			for _, p := range unstated(resp.Format, mime) {
				opt.Lost("audio_format", "format."+p, "the media type %s states no %s", mime, p)
			}
		}
	}
	b := make([]byte, 0, 256+base64.StdEncoding.EncodedLen(len(resp.Audio.Data)))
	b = append(b, `{"candidates":[{`...)
	cand := members(ex[markCandidate])
	sep := ""
	if resp.Audio.Data != nil || resp.Audio.URL != "" || ex[markAnswer] != nil {
		b = append(b, `"content":{"parts":[`...)
		switch {
		case resp.Audio.URL != "":
			b = append(b, `{"fileData":{`...)
			if mime != "" {
				b = append(b, `"mimeType":`...)
				b = wire.AppendJSONString(b, []byte(mime))
				b = append(b, ',')
			}
			b = append(b, `"fileUri":`...)
			b = wire.AppendJSONString(b, []byte(resp.Audio.URL))
			b = append(b, `}}`...)
		case resp.Audio.Data != nil:
			b = append(b, `{"inlineData":{`...)
			if mime != "" {
				b = append(b, `"mimeType":`...)
				b = wire.AppendJSONString(b, []byte(mime))
				b = append(b, ',')
			}
			b = append(b, `"data":"`...)
			b = base64.StdEncoding.AppendEncode(b, resp.Audio.Data)
			b = append(b, `"}}`...)
		}
		b = append(b, `],"role":"model"`...)
		w := gc.WriterOn(b)
		w.Merge(members(ex[markAnswer]), "parts", "role")
		b = append(w.Bytes(), '}')
		sep = ","
	}
	if _, ok := cand["finishReason"]; !ok && resp.Origin != Name {
		b = append(b, sep...)
		b = append(b, `"finishReason":"STOP"`...)
		sep = ","
	}
	if len(cand) > 0 {
		w := gc.WriterOn(b)
		w.Merge(cand, "content")
		b = w.Bytes()
	}
	b = append(b, "}]"...)
	if resp.Usage != nil {
		b = append(b, `,"usageMetadata":`...)
		b = gc.AppendUsage(b, Name, resp.Usage, "")
	}
	if resp.Model != "" {
		b = append(b, `,"modelVersion":`...)
		b = wire.AppendJSONString(b, []byte(resp.Model))
	}
	w := gc.WriterOn(b)
	w.Merge(ex, "candidates", "usageMetadata", "modelVersion")
	b = append(w.Bytes(), '}')
	return wire.JSONResponse(b), nil
}

// audioMediaType is the inlineData media type an answer's audio is written with: the one it was read
// with, for an answer of this dialect; else the type the format's description is, else the media's own.
func audioMediaType(resp *neutral.SpeechResponse) string {
	if resp.Origin == Name && resp.Audio.MIMEType != "" {
		return resp.Audio.MIMEType
	}
	if t := mediaTypeFor(resp.Format); t != "" {
		return t
	}
	if f, ok := formatOfMediaType(resp.Audio.MIMEType); ok && f.Conflict(resp.Format) == "" {
		return resp.Audio.MIMEType
	}
	return ""
}

// lostFields reports what of an answer the dialect has no member for.
func lostFields(resp *neutral.SpeechResponse, opt wire.ResponseOptions) {
	if resp.Seconds != nil {
		opt.Lost("response_field", "seconds", "a generateContent answer states no audio length")
	}
	if len(resp.Words) > 0 {
		opt.Lost("response_field", "words", "a generateContent answer carries no word timings")
	}
	if len(resp.Sentences) > 0 {
		opt.Lost("response_field", "sentences", "a generateContent answer carries no sentence timings")
	}
	if resp.Subtitles != nil {
		opt.Lost("response_field", "subtitles", "a generateContent answer carries no subtitles")
	}
	for _, f := range [...]struct {
		path string
		set  bool
	}{{"audio.file_id", resp.Audio.FileID != ""}, {"audio.filename", resp.Audio.Filename != ""}, {"audio.title", resp.Audio.Title != ""},
		{"audio.context", resp.Audio.Context != ""}, {"audio.detail", resp.Audio.Detail != ""}, {"audio.citations", resp.Audio.Citations}} {
		if f.set {
			opt.Lost("response_field", f.path, "an inlineData part carries the audio's media type and bytes only")
		}
	}
	if resp.Job != nil {
		opt.Lost("response_field", "job", "generateContent answers whole, never with a job")
	}
	if u := resp.Usage; u != nil {
		for _, k := range wire.SortedKeys(u.Units) {
			opt.Lost("usage_field", "usage.units["+k+"]", "usageMetadata counts tokens only")
		}
		if u.Cost != nil {
			opt.Lost("usage_field", "usage.cost", "usageMetadata states no cost")
		}
		if len(u.CacheWriteTokens) > 0 {
			opt.Lost("usage_field", "usage.cache_write_tokens", "usageMetadata counts no cache writes")
		}
		if len(u.ToolUses) > 0 {
			opt.Lost("usage_field", "usage.tool_uses", "a speech answer's usageMetadata counts no tool uses")
		}
		if u.Calls > 1 {
			opt.Lost("usage_field", "usage.calls", "usageMetadata is one call's")
		}
		for _, f := range gc.UsagePartsLeftOut(u, Name) {
			opt.Lost("usage_field", f, "usageMetadata states it only beside the sum it is a part of, which the usage does not state")
		}
		lostExtra(opt, "usage.", u.Extra)
	}
	lostExtra(opt, "", resp.Extra)
}

// lostExtra reports the members another dialect keeps in an Extra, which this one does not write.
func lostExtra(opt wire.ResponseOptions, path string, x neutral.Extra) {
	for _, d := range wire.SortedKeys(x) {
		if d == Name {
			continue
		}
		for _, k := range wire.SortedKeys(x[d]) {
			if k != "" && k[0] != '@' && k[0] != '$' {
				opt.Lost("foreign_field", path+"extra["+d+"]["+k+"]", "%s is a field of %s", k, d)
			}
		}
	}
}

// ---------------------------------------------------------------- errors

func (codec) DecodeError(wr *wire.Response) *neutral.Error {
	return gc.DecodeError(Name, wr.Status, wr.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(gc.EncodeError(Name, e))
}

// isError reports whether a chunk is an error object ({"error": ...}).
func isError(d []byte) bool {
	v, ok := jsonscan.Find(d, "error")
	return ok && len(bytes.TrimSpace(v)) > 0 && v[0] == '{'
}
