package wire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// What a translation lost is found by comparing neutral values: Leaves walks a value by reflection and
// lists every value set in it, by path, so a field added to the neutral types is compared without a list
// to keep; Differences compares two values that way. Encoders use them to report what of a value their
// dialect does not carry (Unread); the cross-dialect test matrix uses them to find losses no warning
// names.

// Ignored are the fields, by neutral type and JSON name, that Leaves leaves out: they carry no data of their own: provenance
// (Origin), what a usage's wire stated (Usage.Reported, InputSplit, Calls), the API's own handles of parts and calls (IDs: tool calls are compared by how they pair
// instead), how the wire grouped parts, the registry control a decoder read thinking settings from and on which dialect, and a
// citation's raw form (its fields are compared).
var Ignored = map[reflect.Type]map[string]bool{
	reflect.TypeOf(neutral.Part{}):                  {"origin": true, "id": true, "group": true},
	reflect.TypeOf(neutral.Thinking{}):              {"control": true, "origin": true},
	reflect.TypeOf(neutral.Citation{}):              {"raw": true},
	reflect.TypeOf(neutral.ToolCall{}):              {"id": true},
	reflect.TypeOf(neutral.ToolResult{}):            {"call_id": true},
	reflect.TypeOf(neutral.ServerToolCall{}):        {"id": true},
	reflect.TypeOf(neutral.ServerToolResult{}):      {"call_id": true},
	reflect.TypeOf(neutral.Response{}):              {"origin": true},
	reflect.TypeOf(neutral.Error{}):                 {"origin": true},
	reflect.TypeOf(neutral.ImageResponse{}):         {"origin": true},
	reflect.TypeOf(neutral.VideoJob{}):              {"origin": true},
	reflect.TypeOf(neutral.SpeechResponse{}):        {"origin": true},
	reflect.TypeOf(neutral.TranscriptionResponse{}): {"origin": true},
	reflect.TypeOf(neutral.EmbeddingResponse{}):     {"origin": true},
	// what is known of a voice beside its id (provenance, whether an account made it) is no wire's to send
	reflect.TypeOf(neutral.VoiceRef{}): {"origin": true, "provider": true, "site": true, "custom": true},
	// what the wire stated (and what of it no reader could read, what its dialect noted of it) and how
	// many calls a usage adds up describe the report, not its counts: each dialect states its own
	reflect.TypeOf(neutral.Usage{}): {"reported": true, "calls": true, "input_split": true, "unread": true, "marks": true},
}

var extraType = reflect.TypeOf(neutral.Extra{})

// Leaf is one set value inside a neutral value.
type Leaf struct {
	// Path names the value by JSON field names, [i] for list elements and [key] for map entries.
	Path string
	// Value is the value's canonical text (JSON compared by value, bytes by digest).
	Value string
}

// Leaves lists the values set in v (zero values are not set, unless behind a pointer), by path.
func Leaves(v any) []Leaf {
	var out []Leaf
	walk("", reflect.ValueOf(v), &out)
	return out
}

func join(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

var rawType = reflect.TypeOf(json.RawMessage{})

func walk(path string, v reflect.Value, out *[]Leaf) {
	if !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return
		}
		e := v.Elem()
		if isScalar(e) {
			*out = append(*out, Leaf{path, fmt.Sprint(e.Interface())})
			return
		}
		walk(path, e, out)
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if f.Anonymous && name == "" {
				walk(path, v.Field(i), out) // an embedded struct's fields are the outer's
				continue
			}
			if name == "" {
				name = f.Name
			}
			if name == "-" || Ignored[t][name] {
				continue
			}
			walk(join(path, name), v.Field(i), out)
		}
	case reflect.Slice:
		if v.Len() == 0 {
			return
		}
		if v.Type() == rawType {
			*out = append(*out, Leaf{path, canonJSON(v.Bytes())})
			return
		}
		if v.Type().Elem().Kind() == reflect.Uint8 {
			sum := sha256.Sum256(v.Bytes())
			*out = append(*out, Leaf{path, fmt.Sprintf("bytes:%d:%s", v.Len(), hex.EncodeToString(sum[:8]))})
			return
		}
		for i := 0; i < v.Len(); i++ {
			walk(fmt.Sprintf("%s[%d]", path, i), v.Index(i), out)
		}
	case reflect.Map:
		if v.Type() == extraType {
			// a dialect's fields, without the codecs' private markers
			for _, d := range sortedMapKeys(v) {
				fs := v.MapIndex(d)
				for _, k := range sortedMapKeys(fs) {
					if !wirejson.Private(k.String()) {
						walk(fmt.Sprintf("%s[%s][%s]", path, d, k), fs.MapIndex(k), out)
					}
				}
			}
			return
		}
		for _, k := range sortedMapKeys(v) {
			walk(fmt.Sprintf("%s[%v]", path, k.Interface()), v.MapIndex(k), out)
		}
	default:
		if v.IsZero() {
			return
		}
		if v.Kind() == reflect.String {
			// a text that is a JSON object or array compares as its value: dialects carry tool output as
			// JSON values, whose layout is not kept
			if t := strings.TrimSpace(v.String()); (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) && json.Valid([]byte(t)) {
				*out = append(*out, Leaf{path, canonJSON([]byte(t))})
				return
			}
		}
		*out = append(*out, Leaf{path, fmt.Sprint(v.Interface())})
	}
}

func sortedMapKeys(m reflect.Value) []reflect.Value {
	keys := m.MapKeys()
	sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i].Interface()) < fmt.Sprint(keys[j].Interface()) })
	return keys
}

func isScalar(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint,
		reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64, reflect.String:
		return true
	}
	return false
}

// canonJSON is JSON text with object keys sorted and numbers as written, or the text itself when it is
// not JSON.
func canonJSON(b []byte) string {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return string(b)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// Difference is a value of one neutral value another does not carry as it was: Got is empty when the
// value is missing there.
type Difference struct {
	Path, Want, Got string
}

func (l Difference) String() string {
	if l.Got == "" {
		return fmt.Sprintf("%s: %s lost", l.Path, clip(l.Want))
	}
	return fmt.Sprintf("%s: %s became %s", l.Path, clip(l.Want), clip(l.Got))
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:77] + "..."
	}
	return s
}

// Differences compares the values set in a with those at the same paths in b, the paths prefixed with
// prefix. A JSON object of a is carried by one of b that has all its members (a decoder keeps a dialect's
// whole tool entry where the encoder was given its settings).
func Differences(prefix string, a, b any) []Difference {
	got := map[string]string{}
	for _, l := range Leaves(b) {
		got[l.Path] = l.Value
	}
	var out []Difference
	for _, l := range Leaves(a) {
		if g, ok := got[l.Path]; !ok || g != l.Value && !within(l.Value, g) {
			out = append(out, Difference{Path: join(prefix, l.Path), Want: l.Value, Got: g})
		}
	}
	return out
}

// within reports whether JSON text a is an object whose members b, an object, all has with equal values.
func within(a, b string) bool {
	var x, y map[string]json.RawMessage
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil || x == nil || y == nil {
		return false
	}
	for k, v := range x {
		if w, ok := y[k]; !ok || canonJSON(v) != canonJSON(w) {
			return false
		}
	}
	return true
}

// WithoutFetchedTypes is a deep copy of a neutral value without the media types of files fetched by URL
// or file id: the API reads them from the file, so a dialect that does not carry them loses nothing.
func WithoutFetchedTypes[T any](v *T) *T {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var c T
	if json.Unmarshal(b, &c) != nil {
		return v
	}
	clearFetched(reflect.ValueOf(&c).Elem())
	return &c
}

var mediaType = reflect.TypeOf(neutral.Media{})

func clearFetched(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			clearFetched(v.Elem())
		}
	case reflect.Struct:
		if v.Type() == mediaType && v.FieldByName("Data").Len() == 0 {
			v.FieldByName("MIMEType").SetString("")
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				clearFetched(v.Field(i))
			}
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() != reflect.Uint8 {
			for i := 0; i < v.Len(); i++ {
				clearFetched(v.Index(i))
			}
		}
	}
}

// Unread reports, through opt.Lost (code not_read_back), what of an answer the dialect's own decoder does not read back from the
// encoder's output (w): what the dialect has no place for, or writes otherwise. The image and video
// codecs report their losses this way rather than by a list of what they write: their answers are small,
// and the decoder is the one statement of what the dialect carries.
func Unread[T any](dialectName string, src *T, w *Response, decode func(*Response) (*T, error), opt ResponseOptions) {
	if opt.Diag == nil || w == nil {
		return
	}
	back, err := decode(w)
	if err != nil {
		return // an answer the codec cannot read back is the codec's error, not a loss
	}
	for _, d := range Differences("", WithoutFetchedTypes(src), WithoutFetchedTypes(back)) {
		opt.Lost("not_read_back", d.Path, "%s does not carry it as it was: %s", dialectName, d)
	}
}
