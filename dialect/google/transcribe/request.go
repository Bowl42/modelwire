package transcribe

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patchcore"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Extra[Name] keeps a body's members the neutral request does not model by their names, with two
// exceptions: generation_config holds the members of generation_config other than transcription_config,
// and transcription_config those of transcription_config the request does not model (smart mode,
// source_text, an empty language_codes: what the catalog's parameter transcription_config.mode reads).
// The private markers (markModelPrefix, ...) are never written as members.

// viewMembers are the top-level members of a create-interaction body a transcription keeps in its own
// Extra without changing what it is (DecodeStrict reports no issue for them): request settings, not a
// conversation, tools, an agent or another kind of generation.
var viewMembers = map[string]bool{"store": true, "service_tier": true, "labels": true, "webhook_config": true, "safety_settings": true}

// ---------------------------------------------------------------- encode

// EncodeRequest renders the request (CheckRequest says what it must hold). The audio's bytes are a Base64
// segment of the body: the body aliases r.Audio.Data (wire.Outbound's ownership rule).
func (codec) EncodeRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, errors.New(Name + ": no model")
	}
	ex := r.Extra.Of(Name)
	model := r.Model
	if ex[markModelPrefix] != nil {
		model = "models/" + model
	}
	b := make([]byte, 0, 256+len(model)+len(r.Audio.MIMEType)+len(r.Audio.URL)+len(r.Audio.FileID))
	b = append(b, `{"model":`...)
	b = patchcore.Quote(b, model)
	b = append(b, `,"input":`...)
	object := ex[markInputObject] != nil
	if !object {
		b = append(b, '[')
	}
	b, cut, err := appendAudio(b, r, ex)
	if err != nil {
		return nil, err
	}
	if !object {
		b = append(b, ']')
	}
	if b, err = appendGenerationConfig(b, r, ex); err != nil {
		return nil, err
	}
	skip := []string{"generation_config", "transcription_config"}
	if r.Stream != neutral.FramingNone {
		b = append(b, `,"stream":true`...)
		skip = append(skip, "stream")
	}
	b = appendKept(b, ex, skip...)
	b = append(b, '}')
	var bd body.Body
	if cut < 0 {
		bd = body.Bytes(b)
	} else {
		bd = body.New(body.Raw(b[:cut]), body.Base64(r.Audio.Data), body.Raw(b[cut:]))
	}
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(), Body: bd}, nil
}

// appendAudio appends the audio content; cut is where the base64 of inline bytes goes (-1: none).
func appendAudio(b []byte, r *neutral.TranscriptionRequest, ex map[string]json.RawMessage) ([]byte, int, error) {
	a := &r.Audio
	uri := a.FileID
	if uri == "" {
		uri = a.URL
	}
	cut := -1
	if ex[markFile] != nil {
		if a.Data != nil || uri == "" {
			return nil, 0, errors.New(Name + ": audio: a file object carries a URI")
		}
		b = append(b, `{"type":"file","file_uri":`...)
		b = patchcore.Quote(b, uri)
		if a.MIMEType != "" {
			b = append(b, `,"mime_type":`...)
			b = patchcore.Quote(b, a.MIMEType)
		}
	} else {
		b = append(b, `{"type":"audio"`...)
		switch {
		case a.Data != nil:
			b = append(b, `,"mime_type":`...)
			b = patchcore.Quote(b, a.MIMEType)
			b = append(b, `,"data":"`...)
			cut = len(b)
			b = append(b, '"')
		case uri != "":
			b = append(b, `,"uri":`...)
			b = patchcore.Quote(b, uri)
			if a.MIMEType != "" {
				b = append(b, `,"mime_type":`...)
				b = patchcore.Quote(b, a.MIMEType)
			}
		default:
			return nil, 0, errors.New(Name + ": audio: neither bytes nor a URI")
		}
		if v := r.Input.SampleRate; v != nil {
			b = append(b, `,"sample_rate":`...)
			b = strconv.AppendInt(b, int64(*v), 10)
		}
		if v := r.Input.Channels; v != nil {
			b = append(b, `,"channels":`...)
			b = strconv.AppendInt(b, int64(*v), 10)
		}
	}
	if rest := ex[markAudio]; len(rest) > 0 {
		b = appendMembers(b, rest, nil)
	}
	return append(b, '}'), cut, nil
}

// appendGenerationConfig appends generation_config, where the request sets anything in it.
func appendGenerationConfig(b []byte, r *neutral.TranscriptionRequest, ex map[string]json.RawMessage) ([]byte, error) {
	tc, err := transcriptionConfig(r, ex["transcription_config"])
	if err != nil {
		return nil, err
	}
	rest := ex["generation_config"]
	if tc == nil && len(rest) == 0 {
		return b, nil
	}
	b = append(b, `,"generation_config":{`...)
	if tc != nil {
		b = append(b, `"transcription_config":`...)
		b = append(b, tc...)
	}
	if len(rest) > 0 {
		at := len(b)
		b = appendMembers(b, rest, nil)
		if tc == nil && len(b) > at {
			b = append(b[:at], b[at+1:]...) // no comma after the brace
		}
	}
	return append(b, '}'), nil
}

// transcriptionConfig is the transcription_config object; nil where the request sets nothing in it.
func transcriptionConfig(r *neutral.TranscriptionRequest, kept json.RawMessage) ([]byte, error) {
	var keptMembers map[string]json.RawMessage
	if len(kept) > 0 {
		var err error
		if keptMembers, err = objectMap(kept); err != nil {
			return nil, fmt.Errorf("%s: kept transcription_config: %w", Name, err)
		}
	}
	diarize := r.Diarize != nil && *r.Diarize
	verbatim := len(r.Timestamps) > 0 || diarize
	if len(r.Languages) == 0 && len(r.Keywords) == 0 && !verbatim && len(keptMembers) == 0 {
		return nil, nil
	}
	b := []byte{'{'}
	sep := func() {
		if len(b) > 1 {
			b = append(b, ',')
		}
	}
	skip := []string{}
	if len(r.Languages) > 0 {
		b = append(b, `"language_codes":`...)
		b = appendStrings(b, r.Languages)
		skip = append(skip, "language_codes")
	}
	if len(r.Keywords) > 0 {
		sep()
		b = append(b, `"custom_vocabulary":[`...)
		for i, k := range r.Keywords {
			if i > 0 {
				b = append(b, ',')
			}
			b = patchcore.Quote(b, k.Text)
		}
		b = append(b, ']')
		skip = append(skip, "custom_vocabulary")
	}
	if verbatim {
		km := keptMembers["mode"]
		kind, modeRest, err := keptMode(kept)
		if err != nil {
			return nil, fmt.Errorf("%s: kept transcription_config.mode: %w", Name, err)
		}
		if kind == "smart" {
			return nil, errors.New(Name + ": smart mode takes no timestamps or diarization")
		}
		sep()
		b = append(b, `"mode":{"type":"verbatim"`...)
		if len(r.Timestamps) > 0 {
			b = append(b, `,"timestamp_granularities":`...)
			b = appendStrings(b, r.Timestamps)
		}
		if diarize {
			b = append(b, `,"diarization_mode":"speaker"`...)
		}
		if km != nil && modeRest != nil {
			for _, k := range sortedKeys(modeRest) {
				if k == "type" || k == "timestamp_granularities" && len(r.Timestamps) > 0 || k == "diarization_mode" && diarize {
					continue
				}
				b = append(b, ',')
				b = appendMember(b, k, modeRest[k])
			}
		}
		b = append(b, '}')
		skip = append(skip, "mode")
	}
	for _, k := range sortedKeys(keptMembers) {
		if contains(skip, k) {
			continue
		}
		sep()
		b = appendMember(b, k, keptMembers[k])
	}
	return append(b, '}'), nil
}

// keptMode reads the mode kept in a transcription_config remainder: its kind (verbatim, smart, another
// word, or "" where there is none) and, for an object, its members.
func keptMode(tc json.RawMessage) (string, map[string]json.RawMessage, error) {
	v, ok := jsonscan.Find(tc, "mode")
	if !ok {
		return "", nil, nil
	}
	v = bytes.TrimSpace(v)
	if len(v) > 0 && v[0] == '"' {
		s, ok := jsonscan.String(v)
		if !ok {
			return "", nil, errors.New("not a string")
		}
		return s, nil, nil
	}
	m, err := objectMap(v)
	if err != nil {
		return "", nil, err
	}
	var kind string
	if t, ok := m["type"]; ok {
		kind, _ = jsonscan.String(t)
	}
	return kind, m, nil
}

// appendKept appends the kept top-level members (sorted, private markers and skip left out).
func appendKept(b []byte, ex map[string]json.RawMessage, skip ...string) []byte {
	for _, k := range sortedKeys(ex) {
		if strings.HasPrefix(k, "@") || strings.HasPrefix(k, "$") || contains(skip, k) {
			continue
		}
		b = append(b, ',')
		b = appendMember(b, k, ex[k])
	}
	return b
}

// appendMembers appends the members of a JSON object, each after a comma, in the object's order (skip
// left out).
func appendMembers(b []byte, obj json.RawMessage, skip []string) []byte {
	it := jsonscan.Open(obj)
	for {
		m, ok := it.Next()
		if !ok {
			return b
		}
		if contains(skip, m.Name()) {
			continue
		}
		b = append(b, ',')
		b = appendMember(b, m.Name(), obj[m.Start:m.End])
	}
}

func appendMember(b []byte, k string, v json.RawMessage) []byte {
	b = patchcore.Quote(b, k)
	b = append(b, ':')
	return append(b, v...)
}

func appendStrings(b []byte, ss []string) []byte {
	b = append(b, '[')
	for i, s := range ss {
		if i > 0 {
			b = append(b, ',')
		}
		b = patchcore.Quote(b, s)
	}
	return append(b, ']')
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]json.RawMessage) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// ---------------------------------------------------------------- JSON objects read strictly

type member struct {
	name string
	raw  json.RawMessage
}

// members reads a JSON object's members in order; a member named twice is an error.
func members(b []byte) ([]member, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return nil, errors.New("not an object")
	}
	var out []member
	it := jsonscan.Open(b)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		for _, x := range out {
			if x.name == name {
				return nil, fmt.Errorf("member %q named twice", name)
			}
		}
		out = append(out, member{name, json.RawMessage(b[m.Start:m.End:m.End])})
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func objectMap(b []byte) (map[string]json.RawMessage, error) {
	ms, err := members(b)
	if err != nil {
		return nil, err
	}
	m := make(map[string]json.RawMessage, len(ms))
	for _, x := range ms {
		m[x.name] = x.raw
	}
	return m, nil
}

// objectOf writes members as one JSON object, sorted by name (nil for none).
func objectOf(m map[string]json.RawMessage) json.RawMessage {
	if len(m) == 0 {
		return nil
	}
	b := []byte{'{'}
	for i, k := range sortedKeys(m) {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendMember(b, k, m[k])
	}
	return append(b, '}')
}

func str(raw json.RawMessage) (string, error) {
	s, ok := jsonscan.String(bytes.TrimSpace(raw))
	if !ok {
		return "", errors.New("not a string")
	}
	return s, nil
}

func stringList(raw json.RawMessage) ([]string, error) {
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errors.New("not an array of strings")
	}
	return out, nil
}

func integer(raw json.RawMessage) (int, error) {
	n, ok := jsonscan.Int(bytes.TrimSpace(raw))
	if !ok {
		return 0, errors.New("not an integer")
	}
	return n, nil
}

// decodeBase64 decodes a JSON string of base64 into a new buffer (escapes undone first, where there are
// any).
func decodeBase64(raw json.RawMessage) ([]byte, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil, errors.New("not a string")
	}
	src := raw[1 : len(raw)-1]
	if bytes.IndexByte(src, '\\') >= 0 {
		s, ok := jsonscan.String(raw)
		if !ok {
			return nil, errors.New("not a string")
		}
		src = []byte(s)
	}
	out := make([]byte, base64.StdEncoding.DecodedLen(len(src)))
	n, err := base64.StdEncoding.Decode(out, src)
	if err != nil {
		return nil, err
	}
	return out[:n], nil
}

// ---------------------------------------------------------------- decode

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.TranscriptionRequest, error) {
	r, _, err := decodeRequest(w.Body, false)
	return r, err
}

// DecodeStrict reads a create-interaction body as a transcription (wire.StrictDecoder): every member the
// view neither reads nor keeps as one of its own (viewMembers, the members of transcription_config and of
// the audio content) is an issue: a string input, inputs besides the one audio content, a content of
// another type, generation_config's other members, a stream, a background run, a system instruction,
// tools, an agent, a previous interaction.
func (codec) DecodeStrict(w *wire.Inbound) ([]wire.Issue, error) {
	_, issues, err := decodeRequest(w.Body, true)
	return issues, err
}

type decoder struct {
	strict bool
	issues []wire.Issue
}

// outside reports a member the view has no place for: an issue when strict, else an error (when fatal)
// or nothing (the member is kept).
func (d *decoder) outside(path string, fatal bool, msg string) error {
	if d.strict {
		d.issues = append(d.issues, wire.Issue{Code: "field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect,
			Path: path, Message: msg})
		return nil
	}
	if fatal {
		return fmt.Errorf("%s request: %s: %s", Name, path, msg)
	}
	return nil
}

func decodeRequest(bodyBytes []byte, strict bool) (*neutral.TranscriptionRequest, []wire.Issue, error) {
	top, err := members(bodyBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%s request: %w", Name, err)
	}
	d := &decoder{strict: strict}
	r := &neutral.TranscriptionRequest{}
	audio, input := false, false
	for _, m := range top {
		var err error
		switch m.name {
		case "model":
			var s string
			if s, err = str(m.raw); err == nil {
				if rest, ok := strings.CutPrefix(s, "models/"); ok {
					s = rest
					r.Extra.Set(Name, markModelPrefix, json.RawMessage("true"))
				}
				r.Model = s
			}
		case "input":
			input = true
			audio, err = d.input(m.raw, r)
		case "generation_config":
			err = d.generationConfig(m.raw, r)
		case "stream":
			switch string(bytes.TrimSpace(m.raw)) {
			case "true":
				r.Stream = neutral.FramingEvents
				err = d.outside("stream", false, "not documented: how a transcription streams over the Interactions API")
			case "false":
				r.Extra.Set(Name, "stream", m.raw)
			default:
				err = errors.New("not a boolean")
			}
		default:
			switch {
			case strings.HasPrefix(m.name, "@") || strings.HasPrefix(m.name, "$"):
				err = d.outside(m.name, true, "a member named like the codec's private markers")
			case !viewMembers[m.name]:
				err = d.outside(m.name, false, "a transcription has no place for "+m.name)
			}
			if err == nil {
				r.Extra.Set(Name, m.name, m.raw)
			}
		}
		if err != nil {
			if strings.HasPrefix(err.Error(), Name) {
				return nil, nil, err
			}
			return nil, nil, fmt.Errorf("%s request: %s: %w", Name, m.name, err)
		}
	}
	if !audio && !input {
		if err := d.outside("input", true, "no audio content"); err != nil {
			return nil, nil, err
		}
	} else if !audio && !strict {
		return nil, nil, fmt.Errorf("%s request: input: no audio content", Name)
	}
	return r, d.issues, nil
}

// input reads input: one audio (or file) content, alone in an array or by itself.
func (d *decoder) input(raw json.RawMessage, r *neutral.TranscriptionRequest) (bool, error) {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) > 0 && raw[0] == '{':
		r.Extra.Set(Name, markInputObject, json.RawMessage("true"))
		return d.content("input", raw, r, false)
	case len(raw) > 0 && raw[0] == '[':
	default:
		return false, d.outside("input", true, "a transcription's input is its audio content, not text")
	}
	found := false
	var ferr error
	i := 0
	_, err := jsonscan.Elements(raw, 0, func(s, e int) bool {
		path := "input[" + strconv.Itoa(i) + "]"
		i++
		ok, err := d.content(path, raw[s:e], r, found)
		if err != nil {
			ferr = err
			return false
		}
		found = found || ok
		return true
	})
	if err == nil {
		err = ferr
	}
	return found, err
}

// content reads one item of input as the audio; another item (or a second audio) is outside the view.
func (d *decoder) content(path string, raw json.RawMessage, r *neutral.TranscriptionRequest, taken bool) (bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return false, d.outside(path, true, "a transcription's input is one audio content")
	}
	ms, err := members(raw)
	if err != nil {
		return false, fmt.Errorf("%s request: %s: %w", Name, path, err)
	}
	var typ string
	for _, m := range ms {
		if m.name == "type" {
			if typ, err = str(m.raw); err != nil {
				return false, fmt.Errorf("%s request: %s.type: %w", Name, path, err)
			}
		}
	}
	if typ != "audio" && typ != "file" || taken {
		what := "a " + typ + " content"
		if taken {
			what = "a second audio content"
		}
		return false, d.outside(path, true, what+": a transcription takes one audio content")
	}
	if typ == "file" {
		r.Extra.Set(Name, markFile, json.RawMessage("true"))
	}
	a := &r.Audio
	rest := map[string]json.RawMessage{}
	for _, m := range ms {
		var err error
		switch {
		case m.name == "type":
		case m.name == "mime_type":
			a.MIMEType, err = str(m.raw)
		case typ == "audio" && m.name == "data":
			a.Data, err = decodeBase64(m.raw)
		case typ == "audio" && m.name == "uri", typ == "file" && m.name == "file_uri":
			var u string
			if u, err = str(m.raw); err == nil {
				if filesAPI(u) {
					a.FileID = u
				} else {
					a.URL = u
				}
			}
		case typ == "audio" && m.name == "sample_rate":
			var n int
			if n, err = integer(m.raw); err == nil {
				r.Input.SampleRate = &n
			}
		case typ == "audio" && m.name == "channels":
			var n int
			if n, err = integer(m.raw); err == nil {
				r.Input.Channels = &n
			}
		default:
			rest[m.name] = m.raw
		}
		if err != nil {
			return false, fmt.Errorf("%s request: %s.%s: %w", Name, path, m.name, err)
		}
	}
	if o := objectOf(rest); o != nil {
		r.Extra.Set(Name, markAudio, o)
	}
	return true, nil
}

// generationConfig reads transcription_config; generation_config's other members stay in Extra (and are
// outside the view).
func (d *decoder) generationConfig(raw json.RawMessage, r *neutral.TranscriptionRequest) error {
	ms, err := members(raw)
	if err != nil {
		return err
	}
	rest := map[string]json.RawMessage{}
	for _, m := range ms {
		if m.name == "transcription_config" {
			if err := d.transcriptionConfig(m.raw, r); err != nil {
				return fmt.Errorf("transcription_config: %w", err)
			}
			continue
		}
		if err := d.outside("generation_config."+m.name, false, "a transcription has no place for generation_config."+m.name); err != nil {
			return err
		}
		rest[m.name] = m.raw
	}
	if o := objectOf(rest); o != nil {
		r.Extra.Set(Name, "generation_config", o)
	}
	return nil
}

func (d *decoder) transcriptionConfig(raw json.RawMessage, r *neutral.TranscriptionRequest) error {
	ms, err := members(raw)
	if err != nil {
		return err
	}
	rest := map[string]json.RawMessage{}
	for _, m := range ms {
		switch m.name {
		case "language_codes":
			ls, err := stringList(m.raw)
			if err != nil {
				return fmt.Errorf("language_codes: %w", err)
			}
			if len(ls) == 0 {
				rest[m.name] = m.raw
			}
			r.Languages = ls
		case "custom_vocabulary":
			ws, err := stringList(m.raw)
			if err != nil {
				return fmt.Errorf("custom_vocabulary: %w", err)
			}
			if len(ws) == 0 {
				rest[m.name] = m.raw
			}
			for _, w := range ws {
				r.Keywords = append(r.Keywords, neutral.Keyword{Text: w})
			}
		case "mode":
			kept, err := decodeMode(m.raw, r)
			if err != nil {
				return fmt.Errorf("mode: %w", err)
			}
			if kept != nil {
				rest[m.name] = kept
			}
		default:
			rest[m.name] = m.raw
		}
	}
	if len(r.Languages) == 0 {
		r.Languages = nil
	}
	if o := objectOf(rest); o != nil {
		r.Extra.Set(Name, "transcription_config", o)
	}
	return nil
}

// decodeMode reads a verbatim mode object into Timestamps and Diarize; what is left of it (another word,
// smart mode, members of its own) is kept (nil: nothing).
func decodeMode(raw json.RawMessage, r *neutral.TranscriptionRequest) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if _, err := str(raw); err != nil {
			return nil, err
		}
		return raw, nil
	}
	ms, err := members(raw)
	if err != nil {
		return nil, err
	}
	var typ string
	for _, m := range ms {
		if m.name == "type" {
			if typ, err = str(m.raw); err != nil {
				return nil, fmt.Errorf("type: %w", err)
			}
		}
	}
	if typ != "verbatim" {
		return raw, nil
	}
	rest := map[string]json.RawMessage{}
	read := false
	for _, m := range ms {
		switch m.name {
		case "type":
		case "timestamp_granularities":
			ts, err := stringList(m.raw)
			if err != nil {
				return nil, fmt.Errorf("timestamp_granularities: %w", err)
			}
			if len(ts) == 0 {
				rest[m.name] = m.raw
				continue
			}
			r.Timestamps, read = ts, true
		case "diarization_mode":
			s, err := str(m.raw)
			if err != nil {
				return nil, fmt.Errorf("diarization_mode: %w", err)
			}
			if s != "speaker" {
				rest[m.name] = m.raw
				continue
			}
			t := true
			r.Diarize, read = &t, true
		default:
			rest[m.name] = m.raw
		}
	}
	if read && len(rest) == 0 {
		return nil, nil
	}
	rest["type"] = json.RawMessage(`"verbatim"`)
	return objectOf(rest), nil
}

// Peek reads the model (without a models/ prefix) and the stream flag; a body naming either twice is an
// error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var p wire.Peek
	var model, stream bool
	it := jsonscan.Open(w.Body)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		v := w.Body[m.Start:m.End]
		switch {
		case m.Is("model"):
			if model {
				return p, fmt.Errorf("%s request: model named twice", Name)
			}
			model = true
			if s, ok := jsonscan.String(v); ok {
				p.Model = strings.TrimPrefix(s, "models/")
			}
		case m.Is("stream"):
			if stream {
				return p, fmt.Errorf("%s request: stream named twice", Name)
			}
			stream = true
			p.Stream = string(v) == "true"
		}
	}
	if err := it.Err(); err != nil {
		return p, fmt.Errorf("%s request: %w", Name, err)
	}
	return p, nil
}
