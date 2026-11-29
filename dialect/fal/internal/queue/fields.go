package queue

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/catalog"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// What the speech and transcription codecs (fal.queue_speech, fal.queue_transcriptions) add: a strict
// object reader, the choice of a scalar request field among an endpoint's spellings, readers of one JSON
// type, the check of a value against the endpoint's parameter, and a body that carries inline media as
// a data URL whose base64 is written lazily.

// ParseStrict reads a JSON object as wirejson.Parse does; a member named twice is an error.
func ParseStrict(b []byte) (wirejson.Object, error) {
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

// Pick picks the input field a request value goes in: the field it came in (kept in x under the private
// mark name by the decoder) unless the catalog model states parameters that do not name it (the request
// goes to another endpoint), else among the candidates the first the model's parameters name, else, where
// the model states parameters but none of the candidates, none (""), else the first candidate.
func Pick(dialectName string, m *catalog.Model, x neutral.Extra, mark string, candidates ...string) string {
	stated := m != nil && len(m.Parameters) > 0
	if raw, ok := x.Of(dialectName)["@"+mark]; ok {
		if s, ok := jsonscan.String(raw); ok && s != "" && (!stated || Param(m, s) != nil) {
			return s
		}
	}
	if !stated {
		return candidates[0]
	}
	for _, c := range candidates {
		if Param(m, c) != nil {
			return c
		}
	}
	return ""
}

// Remember keeps the field a value was read from under the private mark name, for Pick.
func Remember(x *neutral.Extra, dialectName, mark, field string) {
	mediawire.SetMark(x, dialectName, mark, field)
}

// TakeString removes a member that is a non-empty JSON string and returns its text; any other value (null,
// "", another type) stays in o.
func TakeString(o wirejson.Object, name string) (string, bool) {
	s, ok := jsonscan.String(o[name])
	if !ok || s == "" {
		return "", false
	}
	delete(o, name)
	return s, true
}

// TakeFloat removes a member that is a JSON number and returns it; any other value stays in o.
func TakeFloat(o wirejson.Object, name string) (float64, bool) {
	raw := o[name]
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return 0, false
	}
	delete(o, name)
	return f, true
}

// TakeInt removes a member that is a JSON integer and returns it; any other value stays in o.
func TakeInt(o wirejson.Object, name string) (int64, bool) {
	raw := o[name]
	if len(raw) == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return 0, false
	}
	delete(o, name)
	return n, true
}

// TakeBool removes a member that is true or false and returns it; any other value stays in o.
func TakeBool(o wirejson.Object, name string) (bool, bool) {
	switch string(o[name]) {
	case "true":
		delete(o, name)
		return true, true
	case "false":
		delete(o, name)
		return false, true
	}
	return false, false
}

// TakeStrings removes a member that is a non-empty JSON array of strings and returns them; any other
// value (null, [], another type) stays in o.
func TakeStrings(o wirejson.Object, name string) ([]string, bool) {
	raw := o[name]
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var l []string
	if json.Unmarshal(raw, &l) != nil || len(l) == 0 {
		return nil, false
	}
	delete(o, name)
	return l, true
}

// CheckValue reports a value the model's parameter field does not take, by the values or the range the
// endpoint's input schema states (value_unsupported, model scope; remove with impact). A parameter whose
// facts hold under conditions is not read: the codec does not evaluate them.
func CheckValue(d *wire.Diagnosis, m *catalog.Model, path, field, value string, impact wire.Impact) {
	p := Param(m, field)
	if p == nil || len(p.When) > 0 || value == "" {
		return
	}
	if takes, known := p.Takes(value); known && !takes {
		d.Add(wire.Issue{Code: "value_unsupported", Kind: wire.Unsupported, Scope: wire.ScopeModel, Path: path,
			Message: fmt.Sprintf("%s does not take %s %q", m.ID, field, value), Source: wire.FactSource(m, "parameters."+field, nil),
			Actions: []wire.Action{wire.Remove(impact, path)}})
	}
}

// TakesText reports whether the model's parameter field takes a string: false where the endpoint's input
// schema makes it an object or an array (catalog input json); true where the model does not say.
func TakesText(m *catalog.Model, field string) bool {
	p := Param(m, field)
	return p == nil || p.Input != "json"
}

// DataURLPrefix is what a data URL of media holds before its base64.
func DataURLPrefix(m neutral.Media) string { return "data:" + m.MIMEType + ";base64," }

// Lazy is the request body of a JSON object whose member field was written as DataURLPrefix(m) (the
// first member of that name): the media's bytes complete it as base64 written while the body is sent,
// never held encoded. Without inline bytes it is the object's bytes.
func Lazy(obj []byte, field string, m neutral.Media) ibody.Body {
	if m.URL != "" || m.Data == nil {
		return ibody.Bytes(obj)
	}
	key, _ := json.Marshal(field)
	val, _ := json.Marshal(DataURLPrefix(m))
	needle := append(append(key, ':'), val...)
	i := bytes.Index(obj, needle)
	if i < 0 {
		return ibody.Bytes(obj)
	}
	cut := i + len(needle) - 1 // before the closing quote
	return ibody.New(ibody.Raw(obj[:cut:cut]), ibody.Base64(m.Data), ibody.Raw(obj[cut:]))
}
