package predictembeddings

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/google/internal/gcpwire"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patchcore"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- encoding

// writer builds a body of JSON text and lazy base64 segments: media bytes are never encoded into a copy.
type writer struct {
	b    []byte
	from int // the start of the JSON not yet cut into a segment
	segs []ibody.Segment
}

func (w *writer) raw(s string) { w.b = append(w.b, s...) }

func (w *writer) str(s string) { w.b = patchcore.Quote(w.b, s) }

// key writes a member's name and colon, after a comma unless the object has just opened.
func (w *writer) key(name string) {
	if c := w.b[len(w.b)-1]; c != '{' && c != '[' {
		w.b = append(w.b, ',')
	}
	w.b = patchcore.Quote(w.b, name)
	w.b = append(w.b, ':')
}

// base64 writes data as a JSON string, its base64 a segment of the body made while it is read.
func (w *writer) base64(data []byte) {
	w.b = append(w.b, '"')
	w.segs = append(w.segs, ibody.Raw(w.b[w.from:len(w.b):len(w.b)]), ibody.Base64(data))
	w.from = len(w.b)
	w.b = append(w.b, '"')
}

// extra writes the members of a kept Extra (sorted, private markers left out) for which keep says yes.
func (w *writer) extra(x map[string]json.RawMessage, keep func(k string) (string, bool)) {
	for _, k := range mediawire.SortedKeys(x) {
		if wirejson.Private(k) {
			continue
		}
		name, ok := keep(k)
		if !ok {
			continue
		}
		w.key(name)
		w.b = append(w.b, x[k]...)
	}
}

func (w *writer) body() ibody.Body {
	if len(w.segs) == 0 {
		return ibody.Bytes(w.b)
	}
	return ibody.New(append(w.segs, ibody.Raw(w.b[w.from:]))...)
}

func same(k string) (string, bool) { return k, true }

// EncodeRequest writes the request in the shape the package doc says, as CheckRequest allows it.
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model for the path", Name)
	}
	multi := multimodal(r, opt.Model)
	purpose := ""
	if r.Purpose != "" && !multi {
		v, ok := purposeValue(r.Purpose, opt.Model)
		if !ok {
			return nil, fmt.Errorf("%s: task_type has no value for the purpose %s", Name, r.Purpose)
		}
		purpose = v
	}
	w := &writer{b: make([]byte, 0, 256)}
	w.raw(`{"instances":[`)
	for i := range r.Inputs {
		if i > 0 {
			w.raw(",")
		}
		var err error
		if multi {
			err = w.multiInstance(&r.Inputs[i], i)
		} else {
			err = w.textInstance(&r.Inputs[i], i, purpose)
		}
		if err != nil {
			return nil, err
		}
	}
	w.raw("]")
	x := r.Extra.Of(Name)
	start := len(w.b)
	w.key("parameters")
	w.raw("{")
	open := len(w.b)
	if !multi {
		switch r.Truncate {
		case "auto":
			w.key("autoTruncate")
			w.raw("true")
		case "none":
			w.key("autoTruncate")
			w.raw("false")
		case "":
		default:
			return nil, fmt.Errorf("%s: autoTruncate has no truncation %s", Name, r.Truncate)
		}
	}
	if r.Dimensions != nil {
		if multi {
			w.key("dimension")
		} else {
			w.key("outputDimensionality")
		}
		w.b = strconv.AppendInt(w.b, int64(*r.Dimensions), 10)
	}
	w.extra(x, func(k string) (string, bool) {
		p, ok := strings.CutPrefix(k, paramPrefix)
		return p, ok && p != ""
	})
	if len(w.b) == open {
		w.b = w.b[:start] // no parameters
	} else {
		w.raw("}")
	}
	w.extra(x, func(k string) (string, bool) {
		return k, !strings.HasPrefix(k, paramPrefix) && k != "instances" && k != "parameters"
	})
	w.raw("}")
	return &wire.Outbound{Method: "POST", Path: gcpwire.ModelPath(r.Model, method), Headers: wire.JSONHeader(), Body: w.body()}, nil
}

// textInstance writes {content, task_type, title} and the input's kept members.
func (w *writer) textInstance(in *neutral.EmbeddingInput, i int, purpose string) error {
	if len(in.Parts) != 1 || in.Parts[0].Type != neutral.PartText || len(in.Tokens) > 0 {
		return fmt.Errorf("%s: %s: a text instance is one text", Name, wire.InputPath(i))
	}
	x := in.Extra.Of(Name)
	w.raw("{")
	w.key("content")
	w.str(in.Parts[0].Text)
	if _, own := x["task_type"]; purpose != "" && !own {
		w.key("task_type")
		w.str(purpose)
	}
	if in.Title != "" {
		w.key("title")
		w.str(in.Title)
	}
	w.extra(x, same)
	w.raw("}")
	return nil
}

// multiInstance writes {text, image, video} and the input's kept members.
func (w *writer) multiInstance(in *neutral.EmbeddingInput, i int) error {
	if len(in.Tokens) > 0 || in.Title != "" {
		return fmt.Errorf("%s: %s: a multimodal instance takes no token ids and no title", Name, wire.InputPath(i))
	}
	var text, image, video *neutral.Part
	for j := range in.Parts {
		p := &in.Parts[j]
		slot := &text
		switch p.Type {
		case neutral.PartText:
		case neutral.PartImage:
			slot = &image
		case neutral.PartVideo:
			slot = &video
		default:
			return fmt.Errorf("%s: %s.parts[%d]: a multimodal instance takes no %s", Name, wire.InputPath(i), j, p.Type)
		}
		if *slot != nil {
			return fmt.Errorf("%s: %s: a multimodal instance has one %s at most", Name, wire.InputPath(i), p.Type)
		}
		*slot = p
	}
	w.raw("{")
	if text != nil {
		w.key("text")
		w.str(text.Text)
	}
	for _, p := range [...]*neutral.Part{image, video} {
		if p == nil {
			continue
		}
		if !writable(p.Media) {
			return fmt.Errorf("%s: %s: an instance takes media as base64 bytes or a gs:// URI", Name, wire.InputPath(i))
		}
		w.key(string(p.Type))
		w.raw("{")
		if p.Media.Data != nil {
			w.key("bytesBase64Encoded")
			w.base64(p.Media.Data)
		} else {
			w.key("gcsUri")
			w.str(p.Media.URL)
		}
		if p.Type == neutral.PartImage && p.Media.MIMEType != "" {
			w.key("mimeType")
			w.str(p.Media.MIMEType)
		}
		w.extra(p.Extra.Of(Name), same)
		w.raw("}")
	}
	w.extra(in.Extra.Of(Name), same)
	w.raw("}")
	return nil
}

// ---------------------------------------------------------------- decoding

// member is one member of a JSON object.
type member struct {
	name string
	raw  json.RawMessage
}

// members reads a JSON object's members in order; a member named twice is an error, as is a value that
// is not an object.
func members(b []byte) ([]member, error) {
	b = trim(b)
	if len(b) == 0 || b[0] != '{' {
		return nil, fmt.Errorf("not an object")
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
				return nil, fmt.Errorf("%s named twice", name)
			}
		}
		out = append(out, member{name, json.RawMessage(b[m.Start:m.End:m.End])})
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func trim(b []byte) []byte {
	i, j := 0, len(b)
	for i < j && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	for j > i && (b[j-1] == ' ' || b[j-1] == '\t' || b[j-1] == '\n' || b[j-1] == '\r') {
		j--
	}
	return b[i:j]
}

// elements reads a JSON array's elements.
func elements(b []byte) ([]json.RawMessage, error) {
	b = trim(b)
	if len(b) == 0 || b[0] != '[' {
		return nil, fmt.Errorf("not an array")
	}
	var out []json.RawMessage
	_, err := jsonscan.Elements(b, 0, func(s, e int) bool {
		out = append(out, json.RawMessage(b[s:e:e]))
		return true
	})
	return out, err
}

func str(raw json.RawMessage) (string, error) {
	s, ok := jsonscan.String(trim(raw))
	if !ok {
		return "", fmt.Errorf("not a string")
	}
	return s, nil
}

func has(ms []member, name string) bool {
	for _, m := range ms {
		if m.name == name {
			return true
		}
	}
	return false
}

// DecodeRequest reads a predict request: the model from the path, the shape from the first instance (a
// content member: text; else multimodal). A member named twice is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	model, m, ok := gcpwire.SplitPath(w.Path)
	if !ok || m != method {
		return nil, fmt.Errorf("%s: not a %s path: %s", Name, method, w.Path)
	}
	top, err := members(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.EmbeddingRequest{Model: model}
	var insts []json.RawMessage
	var params []member
	for _, t := range top {
		switch t.name {
		case "instances":
			if insts, err = elements(t.raw); err != nil {
				return nil, fmt.Errorf("%s request: instances: %w", Name, err)
			}
		case "parameters":
			if jsonscan.IsNull(trim(t.raw)) {
				continue
			}
			if params, err = members(t.raw); err != nil {
				return nil, fmt.Errorf("%s request: parameters: %w", Name, err)
			}
		default:
			r.Extra.Set(Name, t.name, t.raw)
		}
	}
	multi := false
	r.Inputs = make([]neutral.EmbeddingInput, len(insts))
	types := make([]string, len(insts))
	for i, raw := range insts {
		ms, err := members(raw)
		if err != nil {
			return nil, fmt.Errorf("%s request: instances[%d]: %w", Name, i, err)
		}
		if i == 0 {
			multi = !has(ms, "content")
		}
		if multi {
			err = decodeMulti(ms, &r.Inputs[i])
		} else {
			types[i], err = decodeText(ms, &r.Inputs[i])
		}
		if err != nil {
			return nil, fmt.Errorf("%s request: instances[%d]: %w", Name, i, err)
		}
	}
	shape := shapeText
	if multi {
		shape = shapeMulti
	} else {
		purposeOf(r, types)
	}
	if len(insts) > 0 {
		mediawire.SetMark(&r.Extra, Name, shapeMark, shape)
	}
	for _, p := range params {
		switch {
		case !multi && p.name == "autoTruncate":
			switch string(trim(p.raw)) {
			case "true":
				r.Truncate = "auto"
			case "false":
				r.Truncate = "none"
			default:
				return nil, fmt.Errorf("%s request: autoTruncate is not a boolean", Name)
			}
		case !multi && p.name == "outputDimensionality", multi && p.name == "dimension":
			n, ok := jsonscan.Int(trim(p.raw))
			if !ok {
				return nil, fmt.Errorf("%s request: %s is not an integer", Name, p.name)
			}
			r.Dimensions = &n
		default:
			r.Extra.Set(Name, paramPrefix+p.name, p.raw)
		}
	}
	return r, nil
}

// decodeText reads {content, task_type, title}; the task_type is returned raw for purposeOf.
func decodeText(ms []member, in *neutral.EmbeddingInput) (string, error) {
	tt := ""
	content := false
	for _, m := range ms {
		switch m.name {
		case "content":
			s, err := str(m.raw)
			if err != nil {
				return "", fmt.Errorf("content: %w", err)
			}
			in.Parts = []neutral.Part{{Type: neutral.PartText, Text: s}}
			content = true
		case "task_type":
			tt = string(m.raw)
		case "title":
			s, err := str(m.raw)
			if err != nil {
				return "", fmt.Errorf("title: %w", err)
			}
			in.Title = s
		default:
			in.Extra.Set(Name, m.name, m.raw)
		}
	}
	if !content {
		return "", fmt.Errorf("a text instance without content")
	}
	return tt, nil
}

// purposeOf sets the request's purpose where every instance names the same task_type of the dialect's,
// else keeps each instance's task_type in its Extra.
func purposeOf(r *neutral.EmbeddingRequest, types []string) {
	word := ""
	for i, t := range types {
		w := ""
		if s, err := str(json.RawMessage(t)); err == nil {
			w, _ = purposeWord(s)
		}
		if w == "" || i > 0 && w != word {
			word = ""
			break
		}
		word = w
	}
	if word != "" {
		r.Purpose = word
		return
	}
	for i, t := range types {
		if t != "" {
			r.Inputs[i].Extra.Set(Name, "task_type", json.RawMessage(t))
		}
	}
}

// decodeMulti reads {text, image, video}.
func decodeMulti(ms []member, in *neutral.EmbeddingInput) error {
	for _, m := range ms {
		switch m.name {
		case "text":
			s, err := str(m.raw)
			if err != nil {
				return fmt.Errorf("text: %w", err)
			}
			in.Parts = append(in.Parts, neutral.Part{Type: neutral.PartText, Text: s})
		case "image", "video":
			p, err := decodeMedia(m.raw, neutral.PartType(m.name))
			if err != nil {
				return fmt.Errorf("%s: %w", m.name, err)
			}
			in.Parts = append(in.Parts, p)
		default:
			in.Extra.Set(Name, m.name, m.raw)
		}
	}
	return nil
}

// decodeMedia reads {bytesBase64Encoded | gcsUri, mimeType (image)}; other members (videoSegmentConfig)
// stay in the part's Extra.
func decodeMedia(raw json.RawMessage, t neutral.PartType) (neutral.Part, error) {
	ms, err := members(raw)
	if err != nil {
		return neutral.Part{}, err
	}
	p := neutral.Part{Type: t, Media: &neutral.Media{}}
	for _, m := range ms {
		switch {
		case m.name == "bytesBase64Encoded":
			s := trim(m.raw)
			if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
				return p, fmt.Errorf("bytesBase64Encoded is not a string")
			}
			s = s[1 : len(s)-1]
			if bytes.IndexByte(s, '\\') >= 0 { // escaped (as \/): read as a JSON string first
				u, err := str(m.raw)
				if err != nil {
					return p, fmt.Errorf("bytesBase64Encoded: %w", err)
				}
				s = []byte(u)
			}
			p.Media.Data = make([]byte, base64.StdEncoding.DecodedLen(len(s)))
			n, err := base64.StdEncoding.Decode(p.Media.Data, s)
			if err != nil {
				return p, fmt.Errorf("bytesBase64Encoded: %w", err)
			}
			p.Media.Data = p.Media.Data[:n]
		case m.name == "gcsUri":
			if p.Media.URL, err = str(m.raw); err != nil {
				return p, fmt.Errorf("gcsUri: %w", err)
			}
		case m.name == "mimeType" && t == neutral.PartImage:
			if p.Media.MIMEType, err = str(m.raw); err != nil {
				return p, fmt.Errorf("mimeType: %w", err)
			}
		default:
			p.Extra.Set(Name, m.name, m.raw)
		}
	}
	if p.Media.Data != nil && p.Media.URL != "" {
		return p, fmt.Errorf("both bytesBase64Encoded and gcsUri")
	}
	return p, nil
}

// Peek reads the model from the path: the body names none.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, _, ok := gcpwire.SplitPath(w.Path)
	if !ok {
		return wire.Peek{}, fmt.Errorf("%s: no model in the path %s", Name, w.Path)
	}
	return wire.Peek{Model: model}, nil
}
