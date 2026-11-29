package speech

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"unsafe"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Private markers in Extra[Name] (never written as members).
const (
	markPart       = "@part"       // the members of a Text request's part besides text and speechMetadata
	markMetadata   = "@metadata"   // the members of its speechMetadata besides style
	markContent    = "@content"    // the members of the one content besides role and parts
	markNoRole     = "@no_role"    // the content names no role
	markModalities = "@modalities" // "absent": the body names no responseModalities
	markVoice      = "@voice"      // a preset named in voiceConfig.voice (in Voice.Extra)
	markEntry      = "@entry"      // a speakerVoiceConfig's members besides speaker and voiceConfig (in Voice.Extra)
	keptGen        = "generationConfig"
	keptMetadata   = "speechMetadata" // a turn's speechMetadata members besides speaker and style (in SpeechTurn.Extra)
)

// ---------------------------------------------------------------- encoding

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, errors.New(Name + ": generateContent names the model in the path")
	}
	ex := r.Extra.Of(Name)
	w := gc.WriterOn(make([]byte, 0, 256+len(r.Text)))
	w.S(`{"contents":[{`)
	if _, ok := ex[markNoRole]; !ok {
		w.S(`"role":"user"`)
	}
	w.Key("parts")
	w.S("[")
	if len(r.Turns) == 0 {
		writePart(&w, r.Text, "", r.Instructions, members(ex[markMetadata]), members(ex[markPart]))
	}
	for i := range r.Turns {
		t := &r.Turns[i]
		if i > 0 {
			w.S(",")
		}
		te := t.Extra.Of(Name)
		writePart(&w, t.Text, t.Speaker, t.Style, members(te[keptMetadata]), te)
	}
	w.S("]")
	w.Merge(members(ex[markContent]), "role", "parts")
	w.S("}]")
	if err := writeGeneration(&w, r, opt, ex); err != nil {
		return nil, err
	}
	w.Merge(ex, "contents", keptGen)
	w.S("}")
	return &wire.Outbound{Method: "POST", Path: path(r.Model, r.Stream), Headers: wire.JSONHeader(), Body: w.Body()}, nil
}

// writePart writes one part: its text, its speechMetadata (speaker, style, kept members), its kept
// members.
func writePart(w *gc.Writer, text, speaker, style string, meta, kept map[string]json.RawMessage) {
	w.S(`{"text":`)
	w.Str(text)
	if speaker != "" || style != "" || hasMembers(meta) {
		w.Key("speechMetadata")
		w.S("{")
		if speaker != "" {
			w.Key("speaker")
			w.Str(speaker)
		}
		if style != "" {
			w.Key("style")
			w.Str(style)
		}
		w.Merge(meta, "speaker", "style")
		w.S("}")
	}
	w.Merge(kept, "text", "speechMetadata", keptMetadata)
	w.S("}")
}

// hasMembers reports whether kept members hold one that is written (not a private marker).
func hasMembers(m map[string]json.RawMessage) bool {
	for k := range m {
		if k != "" && k[0] != '@' && k[0] != '$' {
			return true
		}
	}
	return false
}

// writeGeneration writes generationConfig: responseModalities, responseFormat, speechConfig, seed, then
// its kept members; nothing where it holds none.
func writeGeneration(w *gc.Writer, r *neutral.SpeechRequest, opt wire.EncodeOptions, ex map[string]json.RawMessage) error {
	gen := members(ex[keptGen])
	_, absent := ex[markModalities]
	_, keptModalities := gen["responseModalities"]
	sc := members(gen["speechConfig"])
	rf := members(gen["responseFormat"])
	au := members(rf["audio"])
	mime := ""
	if v, fit, _ := pickValue(r.Output, opt.Model); fit != wire.AudioFitNone {
		mime = v.Value
	}
	audio := mime != "" || r.Output.SampleRate != nil || r.Output.Bitrate != nil || r.Deliver != "" || len(au) > 0
	speech := r.Voice != nil && r.Voice.Ref != nil || len(r.Voices) > 0 || r.Language != "" || len(sc) > 0
	if absent && !audio && !speech && r.Seed == nil && len(gen) == 0 {
		return nil
	}
	w.Key("generationConfig")
	w.S("{")
	if !absent && !keptModalities {
		w.S(`"responseModalities":["AUDIO"]`)
	}
	if audio || len(rf) > 0 {
		w.Key("responseFormat")
		w.S("{")
		if audio {
			w.Key("audio")
			w.S("{")
			if mime != "" {
				w.Key("mimeType")
				w.Str(mime)
			}
			if d := r.Deliver; d != "" {
				w.Key("delivery")
				switch d {
				case neutral.DeliverURL:
					w.Str("URI")
				case neutral.DeliverData:
					w.Str("INLINE")
				default:
					return fmt.Errorf("%s: no delivery is %q", Name, d)
				}
			}
			if n := r.Output.SampleRate; n != nil {
				w.Key("sampleRate")
				w.Int(*n)
			}
			if n := r.Output.Bitrate; n != nil {
				w.Key("bitRate")
				w.Int(*n)
			}
			w.Merge(au, "mimeType", "delivery", "sampleRate", "bitRate")
			w.S("}")
		}
		w.Merge(rf, "audio")
		w.S("}")
	}
	if speech {
		w.Key("speechConfig")
		w.S("{")
		if v := r.Voice; v != nil && v.Ref != nil {
			w.Key("voiceConfig")
			writeVoice(w, v)
		}
		if len(r.Voices) > 0 {
			ms := members(sc["multiSpeakerVoiceConfig"])
			w.Key("multiSpeakerVoiceConfig")
			w.S(`{"speakerVoiceConfigs":[`)
			for i := range r.Voices {
				sv := &r.Voices[i]
				if i > 0 {
					w.S(",")
				}
				w.S(`{"speaker":`)
				w.Str(sv.Speaker)
				w.Key("voiceConfig")
				writeVoice(w, &sv.Voice)
				w.Merge(members(sv.Voice.Extra.Of(Name)[markEntry]), "speaker", "voiceConfig")
				w.S("}")
			}
			w.S("]")
			w.Merge(ms, "speakerVoiceConfigs")
			w.S("}")
		}
		if r.Language != "" {
			w.Key("languageCode")
			w.Str(r.Language)
		}
		built := []string{"languageCode"}
		if r.Voice != nil && r.Voice.Ref != nil {
			built = append(built, "voiceConfig")
		}
		if len(r.Voices) > 0 {
			built = append(built, "multiSpeakerVoiceConfig")
		}
		w.Merge(sc, built...)
		w.S("}")
	}
	if r.Seed != nil {
		w.Key("seed")
		w.B(strconv.AppendInt(nil, *r.Seed, 10))
	}
	built := []string{"responseFormat", "speechConfig", "seed"}
	if !keptModalities {
		built = append(built, "responseModalities")
	}
	w.Merge(gen, built...)
	w.S("}")
	return nil
}

// writeVoice writes a voiceConfig: voice for a custom voice (or a preset read from voice), else
// prebuiltVoiceConfig.voiceName; then the voice's kept members.
func writeVoice(w *gc.Writer, v *neutral.Voice) {
	ex := v.Extra.Of(Name)
	_, marked := ex[markVoice]
	id := ""
	if v.Ref != nil {
		id = v.Ref.ID
	}
	if v.Ref != nil && (v.Ref.Custom || gc.CustomVoice(id) || marked) {
		w.S(`{"voice":`)
		w.Str(id)
		w.Merge(ex, "voice", "prebuiltVoiceConfig")
	} else {
		w.S(`{"prebuiltVoiceConfig":{"voiceName":`)
		w.Str(id)
		w.S("}")
		w.Merge(ex, "voice", "prebuiltVoiceConfig")
	}
	w.S("}")
}

// members reads a kept object's members (nil for none or a value that is not an object).
func members(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	o, err := gc.Parse(raw, "a kept object")
	if err != nil {
		return nil
	}
	return o.Rest()
}

// ---------------------------------------------------------------- decoding

// DecodeRequest reads a generateContent request as speech; what the view does not model is kept in Extra
// (DecodeStrict tells which of it the view has no place for). A body that is not one user content of text
// parts is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	return decode(w, nil)
}

// DecodeStrict reads a body as this view (wire.StrictDecoder): the members it has no place for are
// issues, in the body's order.
func (codec) DecodeStrict(w *wire.Inbound) ([]wire.Issue, error) {
	s := &strict{body: w.Body}
	if _, err := decode(w, s); err != nil {
		return nil, err
	}
	return s.sorted(), nil
}

// strict collects the issues of a strict reading, each at the offset of its member's value in the body.
type strict struct {
	body []byte
	list []struct {
		at int
		is wire.Issue
	}
}

func (s *strict) add(path string, v []byte, msg string) {
	at := offset(s.body, v)
	s.list = append(s.list, struct {
		at int
		is wire.Issue
	}{at, wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
		Message: msg}})
}

// offset is where v, a part of body, begins in it (0 for a value that is not).
func offset(body, v []byte) int {
	if len(v) == 0 || len(body) == 0 {
		return 0
	}
	d := uintptr(unsafe.Pointer(unsafe.SliceData(v))) - uintptr(unsafe.Pointer(unsafe.SliceData(body)))
	if d < uintptr(len(body)) {
		return int(d)
	}
	return 0
}

func (s *strict) sorted() []wire.Issue {
	slices.SortStableFunc(s.list, func(a, b struct {
		at int
		is wire.Issue
	}) int {
		return a.at - b.at
	})
	out := make([]wire.Issue, len(s.list))
	for i, x := range s.list {
		out[i] = x.is
	}
	return out
}

// restIssues reports each member of o not read as an issue, under prefix.
func (s *strict) restIssues(o *gc.Object, prefix, msg string) {
	if s == nil {
		return
	}
	rest := o.Rest()
	for _, n := range o.RestNames() {
		s.add(prefix+gc.Camel(n), rest[n], msg)
	}
}

// topOwn are the top-level members the view keeps in Extra without an issue: the request's model and
// how it is served, which do not change what is said.
var topOwn = []string{"model", "serviceTier", "store", "labels"}

// decode reads a request; with s, it reads strictly, collecting what the view has no place for.
func decode(w *wire.Inbound, s *strict) (*neutral.SpeechRequest, error) {
	top, err := gc.Parse(w.Body, Name+" request")
	if err != nil {
		return nil, err
	}
	r := &neutral.SpeechRequest{}
	r.Model, r.Stream = parsePath(w.Path)
	if r.Model == "" {
		if m, ok, err := top.String("model"); err != nil {
			return nil, err
		} else if ok {
			r.Model = trimModels(m)
			r.Extra.Set(Name, "model", mustQuote(m))
		}
	}
	keep := func(name string, v json.RawMessage) { r.Extra.Set(Name, name, v) }
	contents, ok := top.Take("contents")
	if !ok {
		return nil, errors.New(Name + ": the request has no contents")
	}
	if err := decodeContents(contents, r, s); err != nil {
		return nil, err
	}
	if g, ok := top.Take("generationConfig"); ok {
		if err := decodeGeneration(g, r, s); err != nil {
			return nil, err
		}
	} else {
		keep(markModalities, json.RawMessage(`"absent"`))
		if s != nil {
			s.add("generationConfig", contents, "the body does not ask for audio (generationConfig.responseModalities)")
		}
	}
	rest := top.Rest()
	for _, n := range top.RestNames() {
		v := rest[n]
		if s != nil && !slices.Contains(topOwn, gc.Camel(n)) {
			s.add(gc.Camel(n), v, "a speech request has no "+gc.Camel(n))
		}
		keep(n, v)
	}
	return r, nil
}

func trimModels(m string) string {
	if len(m) > 7 && m[:7] == "models/" {
		return m[7:]
	}
	return m
}

func mustQuote(s string) json.RawMessage { return wire.AppendJSONString(nil, []byte(s)) }

// decodeContents reads contents: one user content of text parts.
func decodeContents(raw json.RawMessage, r *neutral.SpeechRequest, s *strict) error {
	var list []json.RawMessage
	if _, err := jsonscan.Elements(raw, 0, func(a, b int) bool {
		list = append(list, raw[a:b:b])
		return true
	}); err != nil || len(raw) == 0 || raw[0] != '[' {
		return errors.New(Name + ": contents is not an array")
	}
	if len(list) == 0 {
		return errors.New(Name + ": contents is empty")
	}
	if len(list) > 1 {
		if s == nil {
			return errors.New(Name + ": a speech request is one content; the body holds a conversation")
		}
		for i := 1; i < len(list); i++ {
			s.add("contents["+strconv.Itoa(i)+"]", list[i], "a speech request is one content, not a conversation")
		}
	}
	c, err := gc.Parse(list[0], "contents[0]")
	if err != nil {
		return err
	}
	switch role, ok, err := c.String("role"); {
	case err != nil:
		return err
	case !ok:
		r.Extra.Set(Name, markNoRole, json.RawMessage("true"))
	case role != "user":
		if s == nil {
			return fmt.Errorf("%s: a speech request is the user's content, not the %s's", Name, role)
		}
		v, _ := jsonscan.Find(list[0], "role")
		s.add("contents[0].role", v, "a speech request is the user's content")
	}
	praw, ok := c.Take("parts")
	if !ok || len(praw) == 0 || praw[0] != '[' {
		return errors.New(Name + ": contents[0] has no parts")
	}
	type part struct {
		text, speaker, style string
		meta, rest           map[string]json.RawMessage
	}
	var parts []part
	i := 0
	var perr error
	if _, err := jsonscan.Elements(praw, 0, func(a, b int) bool {
		at := "contents[0].parts[" + strconv.Itoa(i) + "]"
		i++
		po, err := gc.Parse(praw[a:b:b], at)
		if err != nil {
			perr = err
			return false
		}
		var p part
		text, ok, err := po.String("text")
		if err != nil {
			perr = fmt.Errorf("%s.text: %w", at, err)
			return false
		}
		if !ok {
			if s == nil {
				perr = fmt.Errorf("%s: %s has no text: a speech request's parts are text", Name, at)
				return false
			}
			s.add(at, praw[a:b], "a speech request's parts are text")
			return true
		}
		p.text = text
		if mraw, ok := po.Take("speechMetadata"); ok {
			mo, err := gc.Parse(mraw, at+".speechMetadata")
			if err != nil {
				perr = err
				return false
			}
			if p.speaker, _, err = mo.String("speaker"); err != nil {
				perr = fmt.Errorf("%s.speechMetadata.speaker: %w", at, err)
				return false
			}
			if p.style, _, err = mo.String("style"); err != nil {
				perr = fmt.Errorf("%s.speechMetadata.style: %w", at, err)
				return false
			}
			p.meta = mo.Rest()
		}
		s.restIssues(po, at+".", "a speech request's part is its text and speech metadata")
		p.rest = po.Rest()
		parts = append(parts, p)
		return true
	}); err != nil {
		return fmt.Errorf("%s: contents[0].parts: %w", Name, err)
	}
	if perr != nil {
		return perr
	}
	s.restIssues(c, "contents[0].", "a speech request's content is its role and parts")
	if rest := c.Rest(); rest != nil {
		r.Extra.Set(Name, markContent, object(rest))
	}
	if len(parts) == 1 && parts[0].speaker == "" {
		p := parts[0]
		r.Text, r.Instructions = p.text, p.style
		if p.meta != nil {
			r.Extra.Set(Name, markMetadata, object(p.meta))
		}
		if p.rest != nil {
			r.Extra.Set(Name, markPart, object(p.rest))
		}
		return nil
	}
	r.Turns = make([]neutral.SpeechTurn, len(parts))
	for i, p := range parts {
		t := &r.Turns[i]
		t.Text, t.Speaker, t.Style = p.text, p.speaker, p.style
		for k, v := range p.rest {
			t.Extra.Set(Name, k, v)
		}
		if p.meta != nil {
			t.Extra.Set(Name, keptMetadata, object(p.meta))
		}
	}
	return nil
}

// object writes members as one JSON object, in name order.
func object(m map[string]json.RawMessage) json.RawMessage {
	w := gc.WriterOn(nil)
	w.S("{")
	w.Merge(m)
	w.S("}")
	return w.Bytes()
}

// decodeGeneration reads generationConfig.
func decodeGeneration(raw json.RawMessage, r *neutral.SpeechRequest, s *strict) error {
	g, err := gc.Parse(raw, "generationConfig")
	if err != nil {
		return err
	}
	kept := map[string]json.RawMessage{}
	if mraw, ok := g.Take("responseModalities"); ok {
		var ms []string
		if json.Unmarshal(mraw, &ms) != nil || len(ms) != 1 || ms[0] != "AUDIO" {
			kept["responseModalities"] = mraw
			if s != nil {
				s.add("generationConfig.responseModalities", mraw, "the speech view answers in audio only: responseModalities is [AUDIO]")
			}
		}
	} else {
		r.Extra.Set(Name, markModalities, json.RawMessage(`"absent"`))
		if s != nil {
			s.add("generationConfig", raw, "the body does not ask for audio (generationConfig.responseModalities)")
		}
	}
	if sraw, ok := g.Take("seed"); ok {
		n, err := strconv.ParseInt(string(sraw), 10, 64)
		if err != nil {
			return errors.New(Name + ": generationConfig.seed is not an integer")
		}
		r.Seed = &n
	}
	if sraw, ok := g.Take("speechConfig"); ok {
		rest, err := decodeSpeechConfig(sraw, r)
		if err != nil {
			return err
		}
		if rest != nil {
			kept["speechConfig"] = object(rest)
		}
	}
	if fraw, ok := g.Take("responseFormat"); ok {
		f, err := gc.Parse(fraw, "generationConfig.responseFormat")
		if err != nil {
			return err
		}
		var arest map[string]json.RawMessage
		if araw, ok := f.Take("audio"); ok {
			if arest, err = decodeAudioFormat(araw, r); err != nil {
				return err
			}
		}
		s.restIssues(f, "generationConfig.responseFormat.", "the speech view's answer is audio")
		frest := f.Rest()
		if arest != nil {
			if frest == nil {
				frest = map[string]json.RawMessage{}
			}
			frest["audio"] = object(arest)
		}
		if frest != nil {
			kept["responseFormat"] = object(frest)
		}
	}
	s.restIssues(g, "generationConfig.", "a speech request has no generation setting of this kind")
	for k, v := range g.Rest() {
		kept[k] = v
	}
	if len(kept) > 0 {
		r.Extra.Set(Name, keptGen, object(kept))
	}
	return nil
}

// decodeSpeechConfig reads speechConfig; its members not read are returned.
func decodeSpeechConfig(raw json.RawMessage, r *neutral.SpeechRequest) (map[string]json.RawMessage, error) {
	sc, err := gc.Parse(raw, "generationConfig.speechConfig")
	if err != nil {
		return nil, err
	}
	if lang, ok, err := sc.String("languageCode"); err != nil {
		return nil, fmt.Errorf("speechConfig.languageCode: %w", err)
	} else if ok {
		r.Language = lang
	}
	rest := map[string]json.RawMessage{}
	if vraw, ok := sc.Take("voiceConfig"); ok {
		v, err := decodeVoice(vraw, "generationConfig.speechConfig.voiceConfig")
		if err != nil {
			return nil, err
		}
		if v != nil {
			r.Voice = v
		} else {
			rest["voiceConfig"] = vraw
		}
	}
	if mraw, ok := sc.Take("multiSpeakerVoiceConfig"); ok {
		mo, err := gc.Parse(mraw, "speechConfig.multiSpeakerVoiceConfig")
		if err != nil {
			return nil, err
		}
		lraw, _ := mo.Take("speakerVoiceConfigs")
		var voices []neutral.SpeakerVoice
		good := true
		var verr error
		if len(lraw) > 0 {
			if lraw[0] != '[' {
				return nil, errors.New(Name + ": speakerVoiceConfigs is not an array")
			}
			i := 0
			if _, err := jsonscan.Elements(lraw, 0, func(a, b int) bool {
				at := "speakerVoiceConfigs[" + strconv.Itoa(i) + "]"
				i++
				eo, err := gc.Parse(lraw[a:b:b], at)
				if err != nil {
					verr = err
					return false
				}
				speaker, _, err := eo.String("speaker")
				if err != nil {
					verr = fmt.Errorf("%s.speaker: %w", at, err)
					return false
				}
				vraw, _ := eo.Take("voiceConfig")
				v, err := decodeVoice(vraw, at+".voiceConfig")
				if err != nil {
					verr = err
					return false
				}
				if v == nil {
					good = false
					return false
				}
				if er := eo.Rest(); er != nil {
					v.Extra.Set(Name, markEntry, object(er))
				}
				voices = append(voices, neutral.SpeakerVoice{Speaker: speaker, Voice: *v})
				return true
			}); err != nil {
				return nil, fmt.Errorf("%s: speakerVoiceConfigs: %w", Name, err)
			}
		}
		if verr != nil {
			return nil, verr
		}
		if good && len(voices) > 0 {
			r.Voices = voices
			if mr := mo.Rest(); mr != nil {
				rest["multiSpeakerVoiceConfig"] = object(mr)
			}
		} else {
			rest["multiSpeakerVoiceConfig"] = mraw
		}
	}
	for k, v := range sc.Rest() {
		rest[k] = v
	}
	if len(rest) == 0 {
		return nil, nil
	}
	return rest, nil
}

// decodeVoice reads a voiceConfig that names its voice in one of the two documented ways (its other
// members kept in Voice.Extra); nil for one that names none.
func decodeVoice(raw json.RawMessage, at string) (*neutral.Voice, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	vc, err := gc.Parse(raw, at)
	if err != nil {
		return nil, err
	}
	var v *neutral.Voice
	switch {
	case vc.Has("prebuiltVoiceConfig") && !vc.Has("voice"):
		praw, _ := vc.Take("prebuiltVoiceConfig")
		p, err := gc.Parse(praw, at+".prebuiltVoiceConfig")
		if err != nil {
			return nil, err
		}
		name, ok, err := p.String("voiceName")
		if err != nil || !ok || name == "" || p.Rest() != nil {
			return nil, nil
		}
		v = &neutral.Voice{Ref: &neutral.VoiceRef{ID: name, Origin: Name}}
	case vc.Has("voice") && !vc.Has("prebuiltVoiceConfig"):
		id, _, err := vc.String("voice")
		if err != nil || id == "" {
			return nil, nil
		}
		v = &neutral.Voice{Ref: &neutral.VoiceRef{ID: id, Custom: gc.CustomVoice(id), Origin: Name}}
		if !v.Ref.Custom {
			v.Extra.Set(Name, markVoice, json.RawMessage("true"))
		}
	default:
		return nil, nil
	}
	for k, x := range vc.Rest() {
		v.Extra.Set(Name, k, x)
	}
	return v, nil
}

// decodeAudioFormat reads responseFormat.audio; its members not read are returned.
func decodeAudioFormat(raw json.RawMessage, r *neutral.SpeechRequest) (map[string]json.RawMessage, error) {
	au, err := gc.Parse(raw, "generationConfig.responseFormat.audio")
	if err != nil {
		return nil, err
	}
	rest := map[string]json.RawMessage{}
	if mraw, ok := au.Take("mimeType"); ok {
		mime, _ := jsonscan.String(mraw)
		if f, ok := wire.AudioFormatValueOf(mime, gc.FormatTable()); ok && mime != "" {
			r.Output = f
		} else {
			rest["mimeType"] = mraw
		}
	}
	if draw, ok := au.Take("delivery"); ok {
		switch d, _ := jsonscan.String(draw); d {
		case "INLINE":
			r.Deliver = neutral.DeliverData
		case "URI":
			r.Deliver = neutral.DeliverURL
		default:
			rest["delivery"] = draw
		}
	}
	for _, f := range [...]struct {
		name string
		to   **int
	}{{"sampleRate", &r.Output.SampleRate}, {"bitRate", &r.Output.Bitrate}} {
		if v, ok := au.Take(f.name); ok {
			n, good := jsonscan.Int(v)
			if !good {
				return nil, fmt.Errorf("%s: responseFormat.audio.%s is not an integer", Name, f.name)
			}
			*f.to = &n
		}
	}
	for k, v := range au.Rest() {
		rest[k] = v
	}
	if len(rest) == 0 {
		return nil, nil
	}
	return rest, nil
}

// Peek reads the model and the framing from the path (the body's model where the path names none).
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, stream := parsePath(w.Path)
	if model == "" {
		var seen bool
		it := jsonscan.Open(w.Body)
		for {
			m, ok := it.Next()
			if !ok {
				break
			}
			if gc.Camel(m.Name()) != "model" {
				continue
			}
			if seen {
				return wire.Peek{}, errors.New(Name + ": the request names model twice")
			}
			seen = true
			s, _ := jsonscan.String(w.Body[m.Start:m.End])
			model = trimModels(s)
		}
		if err := it.Err(); err != nil {
			return wire.Peek{}, fmt.Errorf("%s: %w", Name, err)
		}
	}
	p := wire.Peek{Model: model, Stream: stream != neutral.FramingNone}
	if p.Stream {
		p.Framing = stream
	}
	return p, nil
}
