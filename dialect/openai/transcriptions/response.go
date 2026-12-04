package transcriptions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/transcript"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// UnitAudioIn is the registry unit an answer's billed audio seconds are counted in.
const UnitAudioIn = "audio_in_duration"

// Response markers in Extra.
const (
	markBody     = "body"     // "text": the answer was a text body (text, srt or vtt)
	markLanguage = "language" // "string": the language came as verbose_json's language string
	markIDString = "id"       // on a segment: "string" for an id of digits written as a string
)

// The marks of a usage this dialect read (neutral.Usage.Marks): usageNo(i), requiredUsage's member i of
// the usage's kind left out (written again without it, not reported); usageNoType, no type member
// (OpenRouter's).
const usageNoType uint32 = 1 << 31

func usageNo(i int) uint32 { return 1 << i }

// isJSON reports whether a response body is JSON: its Content-Type says so, or, without one, it is an
// object.
func isJSON(w *wire.Response) bool {
	switch wire.MediaType(w.Headers) {
	case "application/json":
		return true
	case "":
		i := jsonscan.SkipSpace(w.Body, 0)
		return i < len(w.Body) && w.Body[i] == '{'
	}
	return false
}

// DecodeResponse reads a whole answer: a JSON answer member by member, a text body (text, srt, vtt) as
// Text.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	name := c.Name()
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	r := &neutral.TranscriptionResponse{Origin: name}
	if !isJSON(w) {
		r.Text = string(w.Body)
		mediawire.SetMark(&r.Extra, name, markBody, "text")
		return r, nil
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", name, err)
	}
	if err := c.decodeFields(o, r); err != nil {
		return nil, fmt.Errorf("%s response: %w", name, err)
	}
	return r, nil
}

// decodeFields takes the members of a JSON answer (or a done event's) into r; the rest go to Extra.
func (c codec) decodeFields(o wirejson.Object, r *neutral.TranscriptionResponse) error {
	name := c.Name()
	if _, err := o.Take("text", &r.Text); err != nil {
		return fmt.Errorf("text: %w", err)
	}
	r.Model = o.String("model")
	if raw, ok := o["language"]; ok {
		var l string
		if err := json.Unmarshal(raw, &l); err != nil {
			return fmt.Errorf("language: %w", err)
		}
		delete(o, "language")
		r.Languages = []string{l}
		mediawire.SetMark(&r.Extra, name, markLanguage, "string")
	} else if raw, ok := o["languages"]; ok {
		var ls []struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(raw, &ls); err != nil {
			return fmt.Errorf("languages: %w", err)
		}
		if hasOnly(raw, "code") {
			delete(o, "languages")
			r.Languages = make([]string, len(ls))
			for i, l := range ls {
				r.Languages[i] = l.Code
			}
		}
	}
	// the audio's length: one that is no length is left out (Seconds nil), kept as it came and named in
	// the usage's Unread
	badDuration := o["duration"]
	if d, ok := seconds(badDuration); ok {
		delete(o, "duration")
		r.Seconds, badDuration = &d, nil
	} else if jsonscan.IsNull(badDuration) {
		delete(o, "duration")
		badDuration = nil
	}
	if raw, ok := o.TakeRaw("segments"); ok && !jsonscan.IsNull(raw) {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return fmt.Errorf("segments: %w", err)
		}
		r.Segments = make([]neutral.Segment, len(items))
		for i, it := range items {
			if err := c.decodeSegment(it, &r.Segments[i]); err != nil {
				return fmt.Errorf("segments[%d]: %w", i, err)
			}
		}
	}
	if raw, ok := o.TakeRaw("words"); ok && !jsonscan.IsNull(raw) {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return fmt.Errorf("words: %w", err)
		}
		r.Words = make([]neutral.Word, len(items))
		for i, it := range items {
			if err := c.decodeWord(it, &r.Words[i]); err != nil {
				return fmt.Errorf("words[%d]: %w", i, err)
			}
		}
	}
	if raw, ok := o.TakeRaw("usage"); ok && !jsonscan.IsNull(raw) {
		u, err := c.decodeUsage(raw)
		if err != nil {
			return fmt.Errorf("usage: %w", err)
		}
		r.Usage = u
	}
	if badDuration != nil {
		if r.Usage == nil {
			r.Usage = &neutral.Usage{}
		}
		r.Usage.AddUnread("duration", badDuration, neutral.CountIn(neutral.UsageUnits, UnitAudioIn))
	}
	mediawire.Keep(&r.Extra, name, o.Rest())
	return nil
}

// seconds reads a length in seconds (the answer's duration, the usage's seconds) as the literal it is:
// ok false for null (or none), and for a value that is no length (not a number, or negative).
func seconds(v []byte) (d neutral.Decimal, ok bool) {
	if jsonscan.IsNull(v) || v[0] == '-' {
		return "", false
	}
	d, err := neutral.ParseDecimal(string(v))
	return d, err == nil
}

// hasOnly reports whether every object of a JSON array has no member but name.
func hasOnly(raw []byte, name string) bool {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return false
	}
	for _, it := range items {
		if _, ok := it[name]; !ok || len(it) != 1 {
			return false
		}
	}
	return true
}

// decodeSegment reads a segment: verbose_json's {id (a number), seek, start, end, text, tokens, ...},
// diarized_json's {type, id, start, end, text, speaker}, OpenRouter's with a channel and a speaker index.
// A speaker that is not a string, and every member besides id, start, end, text and channel, stay in the
// segment's Extra.
func (c codec) decodeSegment(raw json.RawMessage, s *neutral.Segment) error {
	name := c.Name()
	o, err := wirejson.Parse(raw)
	if err != nil {
		return err
	}
	if id, ok := o.TakeRaw("id"); ok {
		id = bytes.TrimSpace(id)
		switch {
		case len(id) > 0 && id[0] == '"':
			if err := json.Unmarshal(id, &s.ID); err != nil {
				return fmt.Errorf("id: %w", err)
			}
			if isDigits(s.ID) {
				mediawire.SetMark(&s.Extra, name, markIDString, "string")
			}
		default:
			if _, ok := jsonscan.Int(id); !ok {
				return fmt.Errorf("id %s", id)
			}
			s.ID = string(id)
		}
	}
	if err := takeFloat(o, "start", &s.Start); err != nil {
		return err
	}
	if err := takeFloat(o, "end", &s.End); err != nil {
		return err
	}
	if _, err := o.Take("text", &s.Text); err != nil {
		return fmt.Errorf("text: %w", err)
	}
	if sp, ok := o["speaker"]; ok && len(sp) > 0 && sp[0] == '"' {
		s.Speaker = o.String("speaker")
	}
	var ch int
	if ok, err := o.Take("channel", &ch); err != nil {
		return fmt.Errorf("channel: %w", err)
	} else if ok {
		s.Channel = &ch
	}
	mediawire.Keep(&s.Extra, name, o.Rest())
	return nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func takeFloat(o wirejson.Object, k string, f *float64) error {
	if _, err := o.Take(k, f); err != nil {
		return fmt.Errorf("%s: %w", k, err)
	}
	return nil
}

// decodeWord reads a word {word, start, end}; a string speaker is its Speaker, the rest stays in Extra.
func (c codec) decodeWord(raw json.RawMessage, w *neutral.Word) error {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return err
	}
	if _, err := o.Take("word", &w.Text); err != nil {
		return fmt.Errorf("word: %w", err)
	}
	if err := takeFloat(o, "start", &w.Start); err != nil {
		return err
	}
	if err := takeFloat(o, "end", &w.End); err != nil {
		return err
	}
	if sp, ok := o["speaker"]; ok && len(sp) > 0 && sp[0] == '"' {
		w.Speaker = o.String("speaker")
	}
	mediawire.Keep(&w.Extra, c.Name(), o.Rest())
	return nil
}

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder).
func (c codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := c.decodeUsage(raw)
	return u, "", err
}

// decodeUsage reads a usage object: the tokens kind {type, input_tokens, output_tokens, total_tokens,
// input_token_details}, the duration kind {type, seconds}, or OpenRouter's {cost, input_tokens,
// output_tokens, seconds, total_tokens}. The token counts are integers
// (https://platform.openai.com/docs/api-reference/audio/json-object, usage): a fraction, 5.0 too, is no
// count. Counts present are Reported; seconds are Units["audio_in_duration"],
// exact from the literal; a cost is Cost in USD (OpenRouter's spec); a total other than input plus output,
// and members it does not know, stay in Extra. Raw is the object.
func (c codec) decodeUsage(raw []byte) (*neutral.Usage, error) {
	name := c.Name()
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Raw: raw}
	t, typed := o["type"]
	if !typed {
		u.Marks.Set(name, usageNoType)
	}
	// a count that is no count is left out and kept as it came (written back so), named in Unread
	// (null too: no count of 0, written back so)
	if typed {
		// a member the usage's kind requires that the usage leaves out is marked, so that it is not
		// reported when the usage is written again (requiredUsage)
		for i, m := range requiredUsage(string(t)) {
			if _, ok := o[m]; !ok {
				u.Marks.Set(name, usageNo(i))
			}
		}
	}
	if v, ok := o["input_tokens"]; ok && wire.ReadCount(u, "input_tokens", v, &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens)) {
		delete(o, "input_tokens")
	}
	if v, ok := o["output_tokens"]; ok && wire.ReadCount(u, "output_tokens", v, &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens)) {
		delete(o, "output_tokens")
	}
	if raw, ok := o["input_token_details"]; ok && !jsonscan.IsNull(raw) {
		if rest := modalityTokens(u, name, raw); rest == nil {
			delete(o, "input_token_details")
		} else {
			o["input_token_details"] = rest
		}
	}
	if raw, ok := o["seconds"]; ok && !jsonscan.IsNull(raw) {
		if s, ok := seconds(raw); ok {
			delete(o, "seconds")
			u.Units = map[string]neutral.Decimal{UnitAudioIn: s}
		} else {
			u.AddUnread("seconds", raw, neutral.CountIn(neutral.UsageUnits, UnitAudioIn))
		}
	}
	if raw, ok := o["cost"]; ok && string(raw) != "null" {
		if d, err := neutral.ParseDecimal(string(raw)); err != nil {
			u.AddUnread("cost", raw, neutral.CountIn(neutral.UsageCost, "")) // a charge written otherwise is none
		} else {
			delete(o, "cost")
			u.Cost = &neutral.Cost{Amount: string(d), Currency: "USD"}
		}
	}
	// the total is written again from the counts where both are read and agree with it, nothing unread
	if raw, ok := o["total_tokens"]; ok {
		const both = neutral.UsageInputTokens | neutral.UsageOutputTokens
		if n, ok := jsonscan.Int(raw); ok && n == u.InputTokens+u.OutputTokens && u.Reported&both == both && len(u.Unread) == 0 {
			delete(o, "total_tokens")
		}
	}
	// the kind is written again from the counts read, where they give it; with a count unread, or none
	// that gives it, it stays as it came
	tokens := u.Reported&(neutral.UsageInputTokens|neutral.UsageOutputTokens) != 0
	if typed && len(u.Unread) == 0 && (string(t) == `"tokens"` && tokens || string(t) == `"duration"` && !tokens && u.Units != nil) {
		delete(o, "type")
	}
	mediawire.Keep(&u.Extra, name, o.Rest())
	return u, nil
}

// modalityTokens reads input_token_details d (audio_tokens, text_tokens) into u.InputByModality (made
// where d is an object, a count stated a key, 0 too); a count stated as null is marked, to be written back
// so. It returns the members left (those it does not know, counts that are none) as an object, nil where
// none are; a d that is no object is unread whole, and returned.
func modalityTokens(u *neutral.Usage, name string, d []byte) json.RawMessage {
	if d[0] != '{' {
		u.AddUnread("input_token_details", d, neutral.UsageCount{})
		return d
	}
	byModality := map[string]int{}
	var nulls []string
	left := false
	it := jsonscan.Open(d)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		k := ""
		switch {
		case m.Is("audio_tokens"):
			k = "audio"
		case m.Is("text_tokens"):
			k = "text"
		default:
			left = true
			continue
		}
		v := d[m.Start:m.End]
		var n int
		switch {
		case jsonscan.IsNull(v):
			nulls = append(nulls, k+"_tokens") // a count stated as null is no count of 0: kept to be written back
		case wire.ReadCountIn(u, "input_token_details", k+"_tokens", v, &n, neutral.CountIn(neutral.UsageInputByModality, k)):
			byModality[k] = n
		default:
			left = true
		}
	}
	if it.Err() != nil {
		u.AddUnread("input_token_details", d, neutral.UsageCount{})
		return d
	}
	u.InputByModality = byModality
	if nulls != nil {
		u.Extra.Set(name, "@input_token_details_null", mediawire.JSON(nulls))
	}
	if !left {
		return nil
	}
	o, _ := wirejson.Parse(d)
	for k := range byModality {
		delete(o, k+"_tokens")
	}
	for _, k := range nulls {
		delete(o, k)
	}
	return mediawire.JSON(map[string]json.RawMessage(o))
}

// requiredUsage are the members a usage of the kind typ (its type, as JSON) requires besides its type, as
// the API's schema states them (https://github.com/openai/openai-openapi, components.schemas.
// TranscriptTextUsageTokens: type, input_tokens, output_tokens and total_tokens, integers;
// TranscriptTextUsageDuration: type and seconds, a number; checked 2026-11-22). The usage is optional in
// the answers and the done event; OpenRouter's, which has no type, is not of these schemas.
func requiredUsage(typ string) []string {
	switch typ {
	case `"tokens"`:
		return tokenMembers
	case `"duration"`:
		return durationMembers
	}
	return nil
}

var (
	tokenMembers    = []string{"input_tokens", "output_tokens", "total_tokens"}
	durationMembers = []string{"seconds"}
)

// unstated reports, to opt (wire.UsageUnstated), the members the usage written (has says which it has)
// lacks of those its kind typ requires (requiredUsage), but those the usage it was read from left out
// (its usageNo marks, of the dialect name); the error is the first refused, for a stream encoder to return.
func unstated(opt wire.ResponseOptions, kept map[string]json.RawMessage, marks neutral.UsageMarks, name, typ string, has func(string) bool) error {
	var lost error
	for i, m := range requiredUsage(typ) {
		if !has(m) && kept[m] == nil && !marks.Has(name, usageNo(i)) {
			if err := wire.UsageUnstated(opt, "usage."+m); err != nil && lost == nil {
				lost = err
			}
		}
	}
	return lost
}

// encodeUsage writes a usage object: type (tokens where a token count is stated, else duration where
// Units has seconds; none where the usage came without one), input_tokens, input_token_details,
// output_tokens, total_tokens, seconds, cost (USD), then the members kept in Extra. A member its kind
// requires that it does not write is left out and reported (unstated); a usage of no kind, that came with
// one, reports its type.
func (c codec) encodeUsage(u *neutral.Usage, opt wire.ResponseOptions) json.RawMessage {
	name := c.Name()
	var b wirejson.Builder
	secs, hasSecs := u.Units[UnitAudioIn]
	in, out := u.States(neutral.CountOf(neutral.UsageInputTokens)), u.States(neutral.CountOf(neutral.UsageOutputTokens))
	tokens := in || out || u.Unstated(neutral.CountOf(neutral.UsageInputTokens)) || u.Unstated(neutral.CountOf(neutral.UsageOutputTokens))
	extra := u.Extra.Of(name)
	if !u.Marks.Has(name, usageNoType) {
		switch {
		case extra["type"] != nil:
			b.Set("type", extra["type"])
		case tokens:
			b.Set("type", "tokens")
		case hasSecs:
			b.Set("type", "duration")
		}
	}
	// a count the usage does not state is not written (an unread one is kept as it came, in Extra)
	if in {
		b.Set("input_tokens", u.InputTokens)
	}
	if nulls := u.Extra.Of(name)["@input_token_details_null"]; u.InputByModality != nil || nulls != nil {
		var det wirejson.Builder
		if n, ok := u.InputByModality["text"]; ok {
			det.Set("text_tokens", n)
		}
		if n, ok := u.InputByModality["audio"]; ok {
			det.Set("audio_tokens", n)
		}
		var names []string
		_ = json.Unmarshal(nulls, &names)
		for _, k := range names {
			// read as null, written back so, unless a count merged in later stands in its place
			if _, counted := u.InputByModality[strings.TrimSuffix(k, "_tokens")]; !counted {
				det.Set(k, json.RawMessage("null"))
			}
		}
		if kept := extra["input_token_details"]; kept != nil {
			if o, err := wirejson.Parse(kept); err == nil {
				det.Merge(o) // the members it does not read, and counts that came as none, as they came
			}
		}
		b.Set("input_token_details", json.RawMessage(det.Bytes()))
	}
	if out {
		b.Set("output_tokens", u.OutputTokens)
	}
	// the total only of counts both stated, nothing unread; else the one that came, if any
	if in && out && len(u.Unread) == 0 {
		b.Set("total_tokens", u.InputTokens+u.OutputTokens)
	}
	if hasSecs {
		b.Set("seconds", json.RawMessage(secs))
	}
	if u.Cost != nil && u.Cost.Currency == "USD" {
		b.Set("cost", json.RawMessage(u.Cost.Amount))
	}
	if t, ok := extra["total_tokens"]; ok {
		b.Set("total_tokens", t)
	}
	if !u.Marks.Has(name, usageNoType) {
		switch t, _ := b.Get("type"); {
		case t == nil:
			_ = wire.UsageUnstated(opt, "usage.type") // a usage stating neither kind's counts; refused from opt.Diag
		default:
			_ = unstated(opt, extra, u.Marks, name, string(t), b.Has)
		}
	}
	b.Merge(extra)
	return b.Bytes()
}

// EncodeResponse writes the answer: a text body where the response was one (decoded from a text, srt or
// vtt answer), else JSON (task and the members kept in Extra, language or languages, duration, text,
// segments, words, usage). What the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if r.Job != nil {
		return nil, fmt.Errorf("%s: the API answers at once, not with a job", c.Name())
	}
	var w *wire.Response
	if mark(r.Extra, c.Name(), markBody) == "text" {
		w = &wire.Response{Status: http.StatusOK, Headers: http.Header{wire.HeaderContentType: {"text/plain; charset=utf-8"}}, Body: []byte(r.Text)}
	} else {
		w = wire.JSONResponse(c.encodeAnswer(r, opt))
	}
	wire.Unread(c.Name(), r, w, c.DecodeResponse, opt)
	return w, nil
}

func (c codec) encodeAnswer(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) []byte {
	name := c.Name()
	var b wirejson.Builder
	extra := mediawire.Wire(r.Extra, name)
	if t, ok := extra["task"]; ok {
		b.Set("task", t)
	}
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	if len(r.Languages) > 0 {
		if mark(r.Extra, name, markLanguage) == "string" {
			b.Set("language", r.Languages[0])
		} else {
			ls := make([]json.RawMessage, len(r.Languages))
			for i, l := range r.Languages {
				ls[i] = json.RawMessage(`{"code":` + string(mediawire.JSON(l)) + `}`)
			}
			b.Set("languages", ls)
		}
	}
	if r.Seconds != nil {
		b.Set("duration", json.RawMessage(*r.Seconds))
	}
	b.Set("text", r.Text)
	if len(r.Segments) > 0 {
		segs := make([]json.RawMessage, len(r.Segments))
		for i := range r.Segments {
			segs[i] = c.encodeSegment(&r.Segments[i])
		}
		b.Set("segments", segs)
	}
	if len(r.Words) > 0 {
		words := make([]json.RawMessage, len(r.Words))
		for i := range r.Words {
			words[i] = c.encodeWord(&r.Words[i])
		}
		b.Set("words", words)
	}
	if r.Usage != nil {
		b.Set("usage", c.encodeUsage(r.Usage, opt))
	}
	b.Merge(extra)
	return b.Bytes()
}

func (c codec) encodeSegment(s *neutral.Segment) json.RawMessage {
	name := c.Name()
	var b wirejson.Builder
	x := s.Extra.Of(name)
	if t, ok := x["type"]; ok {
		b.Set("type", t)
	}
	if isDigits(s.ID) && mark(s.Extra, name, markIDString) != "string" {
		b.Set("id", json.RawMessage(s.ID))
	} else {
		b.Set("id", s.ID)
	}
	if v, ok := x["seek"]; ok {
		b.Set("seek", v)
	}
	b.Set("start", json.RawMessage(appendFloat(nil, s.Start)))
	b.Set("end", json.RawMessage(appendFloat(nil, s.End)))
	b.Set("text", s.Text)
	if s.Speaker != "" {
		b.Set("speaker", s.Speaker)
	}
	if s.Channel != nil {
		b.Set("channel", *s.Channel)
	}
	b.Merge(mediawire.Wire(s.Extra, name))
	return b.Bytes()
}

func (c codec) encodeWord(w *neutral.Word) json.RawMessage {
	var b wirejson.Builder
	b.Set("word", w.Text)
	b.Set("start", json.RawMessage(appendFloat(nil, w.Start)))
	b.Set("end", json.RawMessage(appendFloat(nil, w.End)))
	if w.Speaker != "" {
		b.Set("speaker", w.Speaker)
	}
	b.Merge(mediawire.Wire(w.Extra, c.Name()))
	return b.Bytes()
}

// appendFloat appends a presentation time as a JSON number.
func appendFloat(b []byte, f float64) []byte { return transcript.AppendFloat(b, f) }
