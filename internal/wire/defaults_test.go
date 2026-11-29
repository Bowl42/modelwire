package wire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// A test dialect's documented response_format table, as a speech codec states one.
var testFormats = map[string]neutral.AudioFormat{
	"mp3": {Container: "mpeg_audio", Codec: "mp3"},
	"pcm": {Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}, SampleRate: ptrTo(24000)},
	"raw": {Container: "none", Codec: "pcm"},
}

var testPaths = []FieldPath{
	{Path: "output", Field: "response_format", Format: true, Value: OutputFormatValue(func(v string) (neutral.AudioFormat, bool) {
		f, ok := testFormats[v]
		return f, ok
	})},
	{Path: "speed", Field: "speed"},
}

func endpoint(t *testing.T, js string) *catalog.Endpoint {
	t.Helper()
	var e catalog.Endpoint
	if err := json.Unmarshal([]byte(js), &e); err != nil {
		t.Fatal(err)
	}
	return &e
}

func registry(dialect string, defaults ...catalog.FieldDefault) *catalog.Registry {
	return &catalog.Registry{Dialects: map[string]catalog.DialectEntry{dialect: {Kind: catalog.KindSpeech, FieldDefaults: defaults}}}
}

func compare(req *neutral.SpeechRequest, target, source DefaultSide) *Diagnosis {
	d := &Diagnosis{Check: true}
	target.Attrs = RequestAttrs(req, EncodeOptions{Model: target.Model, Dialect: target.Dialect})
	source.Attrs = RequestAttrs(req, EncodeOptions{Model: source.Model, Dialect: source.Dialect})
	CompareDefaults(req, target, source, d)
	return d
}

func noteAt(d *Diagnosis, path string) (Note, bool) {
	for _, n := range d.Notes {
		if n.Path == path {
			return n, true
		}
	}
	return Note{}, false
}

// The three outcomes: an OpenAI-shaped source whose dialect defaults to mp3 against an endpoint whose
// default is pcm differs (set the source's mp3); the same default on both is a note of equivalence; a
// side with no default stated is a note naming the side.
func TestCompareDefaults(t *testing.T) {
	src := DefaultSide{Dialect: "test.speech", Paths: testPaths, Registry: registry("test.speech", catalog.FieldDefault{Field: "response_format", Value: "mp3"})}
	target := DefaultSide{Dialect: "test.speech", Paths: testPaths, Registry: src.Registry,
		Endpoint: endpoint(t, `{"base_url": "https://reseller.example/v1", "dialects": ["test.speech"], "dialect_behavior": [
			{"dialect": "test.speech", "field_defaults": [{"field": "response_format", "value": "pcm", "source": {"ref": "speech_api"}}]}]}`)}
	req := &neutral.SpeechRequest{Text: "hi", Speed: ptrTo(1.0)}
	d := compare(req, target, src)
	is := want(t, d, "output", "default_differs", Differs, ScopeEndpoint, "set:changes_output_format")
	if is.Source.Fact != "dialect_behavior.field_defaults.response_format" || is.Source.Ref != "speech_api" {
		t.Errorf("source: %+v", is.Source)
	}
	out, err := ApplyEdits(req, is.Actions[0].Edits)
	if err != nil || out.Output.Container != "mpeg_audio" || out.Output.Codec != "mp3" || !req.Output.IsZero() {
		t.Errorf("set the source's default: %+v %v", out.Output, err)
	}
	if len(d.Issues) != 1 {
		t.Errorf("speed is set, output the only field compared: %v", codes(d))
	}

	// equal on both sides
	same := target
	same.Endpoint = nil
	d = compare(req, same, src)
	if n, ok := noteAt(d, "output"); !ok || n.Code != "defaults_equivalent" || len(d.Issues) != 0 {
		t.Errorf("equivalent: %+v %v", d.Notes, codes(d))
	}

	// unknown: the target states no default
	none := same
	none.Registry = registry("test.speech")
	d = compare(req, none, src)
	if n, ok := noteAt(d, "output"); !ok || n.Code != "defaults_unknown" || !strings.Contains(n.Message, "on the target") || len(d.Issues) != 0 {
		t.Errorf("unknown: %+v", d.Notes)
	}

	// a format one side states only in part: the descriptions agree on what both state, so unknown
	partial := same
	partial.Registry = registry("test.speech", catalog.FieldDefault{Field: "response_format", Value: "raw"})
	srcPCM := src
	srcPCM.Registry = registry("test.speech", catalog.FieldDefault{Field: "response_format", Value: "pcm"})
	d = compare(req, partial, srcPCM)
	if n, ok := noteAt(d, "output"); !ok || n.Code != "defaults_unknown" || !strings.Contains(n.Message, "pcm") || len(d.Issues) != 0 {
		t.Errorf("partly stated: %+v", d.Notes)
	}

	// a field the source's dialect has no field for
	noField := src
	noField.Paths = testPaths[1:]
	d = compare(req, target, noField)
	if n, ok := noteAt(d, "output"); !ok || n.Code != "defaults_unknown" || !strings.Contains(n.Message, "no field") {
		t.Errorf("no source field: %+v", d.Notes)
	}

	// a request that sets the field: nothing compared
	set := &neutral.SpeechRequest{Text: "hi", Speed: ptrTo(1.0), Output: neutral.AudioFormat{Codec: "opus"}}
	if d := compare(set, target, src); len(d.Issues)+len(d.Notes) != 0 {
		t.Errorf("set fields: %v %v", codes(d), d.Notes)
	}
}

// The model's default comes first, then the endpoint's, then the dialect's; a conditional default the
// request cannot decide leaves the side unknown, with no fall-through to the endpoint's; one whose
// condition certainly fails falls through.
func TestDefaultPrecedence(t *testing.T) {
	src := DefaultSide{Dialect: "test.speech", Paths: testPaths, Registry: registry("test.speech", catalog.FieldDefault{Field: "response_format", Value: "mp3"})}
	ep := endpoint(t, `{"base_url": "https://x", "dialects": ["test.speech"], "dialect_behavior": [
		{"dialect": "test.speech", "field_defaults": [{"field": "response_format", "value": "pcm"}]}]}`)
	m := &catalog.Model{ID: "tts", Dialect: "test.speech", RequestFieldDefaults: []catalog.RequestFieldDefault{{Field: "response_format", Value: "mp3"}}}
	target := DefaultSide{Dialect: "test.speech", Paths: testPaths, Registry: registry("test.speech"), Endpoint: ep, Model: m}
	req := &neutral.SpeechRequest{Text: "hi", Speed: ptrTo(1.0)}
	if n, ok := noteAt(compare(req, target, src), "output"); !ok || n.Code != "defaults_equivalent" {
		t.Errorf("the model's default first: %+v", n)
	}

	// a condition on the site, which the request leaves unknown: unresolved, the endpoint's pcm not used
	m.RequestFieldDefaults = []catalog.RequestFieldDefault{{Field: "response_format", Value: "mp3", When: []catalog.Condition{{Attr: "site", Op: "is", String: "intl"}}}}
	d := compare(req, target, src)
	if n, ok := noteAt(d, "output"); !ok || n.Code != "defaults_unknown" || !strings.Contains(n.Message, "unresolved") || len(d.Issues) != 0 {
		t.Errorf("unresolved: %+v %v", d.Notes, codes(d))
	}

	// a condition on a parameter the request does not send certainly fails: the endpoint's pcm applies
	m.RequestFieldDefaults = []catalog.RequestFieldDefault{{Field: "response_format", Value: "mp3", When: []catalog.Condition{{Attr: "parameters.voice", Op: "is", String: "ash"}}}}
	d = compare(req, target, src)
	want(t, d, "output", "default_differs", Differs, ScopeEndpoint, "set:changes_output_format")

	// a condition met at a boundary the sources leave open: unresolved
	n := json.Number("1")
	m.RequestFieldDefaults = []catalog.RequestFieldDefault{{Field: "response_format", Value: "mp3",
		When: []catalog.Condition{{Attr: "parameters.speed", Op: ">", Number: &n, Boundary: "unstated"}}}}
	m.Parameters = []catalog.Parameter{{Name: "speed", Min: &n}}
	d = compare(req, target, src)
	if n, ok := noteAt(d, "output"); !ok || n.Code != "defaults_unknown" || len(d.Issues) != 0 {
		t.Errorf("open boundary: %+v %v", d.Notes, codes(d))
	}
}

// A numeric default compares as a number, whatever its JSON spelling.
func TestCompareNumberDefaults(t *testing.T) {
	src := DefaultSide{Dialect: "a", Paths: testPaths, Registry: registry("a", catalog.FieldDefault{Field: "speed", Value: 1.0})}
	target := DefaultSide{Dialect: "a", Paths: testPaths, Registry: registry("a", catalog.FieldDefault{Field: "speed", Value: json.Number("1.0")})}
	d := compare(&neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "mp3"}}, target, src)
	if n, ok := noteAt(d, "speed"); !ok || n.Code != "defaults_equivalent" {
		t.Errorf("1 and 1.0: %+v %v", d.Notes, codes(d))
	}
	target.Registry = registry("a", catalog.FieldDefault{Field: "speed", Value: 1.5})
	d = compare(&neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "mp3"}}, target, src)
	is := want(t, d, "speed", "default_differs", Differs, ScopeEndpoint, "set:changes_representation")
	out, err := ApplyEdits(&neutral.SpeechRequest{}, is.Actions[0].Edits)
	if err != nil || out.Speed == nil || *out.Speed != 1 {
		t.Errorf("set speed: %v %v", out, err)
	}
}

// The endpoint a request goes to: the one opt.Endpoint names, else the one serving the dialect.
func TestTargetEndpoint(t *testing.T) {
	p := &catalog.Provider{Key: "p", Sites: []catalog.Site{{Key: "s", Endpoints: []catalog.Endpoint{
		{Key: "a", BaseURL: "https://a", Dialects: []string{"x"}}, {Key: "b", BaseURL: "https://b", Dialects: []string{"x", "y"}}}}}}
	m := &catalog.Model{ID: "m", Provider: p}
	if e := TargetEndpoint(EncodeOptions{Model: m}, "y"); e == nil || e.Key != "b" {
		t.Errorf("by dialect: %+v", e)
	}
	if e := TargetEndpoint(EncodeOptions{Model: m, Endpoint: "b"}, "x"); e == nil || e.Key != "b" {
		t.Errorf("by key: %+v", e)
	}
	if e := TargetEndpoint(EncodeOptions{Model: m, Endpoint: "a"}, "y"); e != nil {
		t.Errorf("a key not serving the dialect: %+v", e)
	}
	if e := TargetEndpoint(EncodeOptions{}, "x"); e != nil {
		t.Error("no model")
	}
}
