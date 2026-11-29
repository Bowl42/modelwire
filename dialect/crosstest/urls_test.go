package crosstest

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// Every catalog endpoint's base URL joined with the paths its dialects' codecs write repeats no
// segment of the base (no /v1/v1/): a codec's path is relative to the base the publisher documents.
// Every endpoint dialect has a registered codec, and every registered codec is checked under an endpoint.
func TestEndpointURLs(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, n := range dialect.Names() {
		registered[n] = true
	}
	checked := 0
	seen := map[string]bool{}
	for _, p := range cat.Providers {
		for _, s := range p.Sites {
			for _, ep := range s.Endpoints {
				for _, name := range ep.Dialects {
					if d, ok := catalog.Vocabulary().Dialects[name]; ok && d.NoCodec != nil {
						continue // catalogued without a codec (registry no_codec): no paths to check
					}
					if !registered[name] {
						t.Errorf("%s endpoint %s: dialect %s has no registered codec", p.Key, ep.BaseURL, name)
						continue
					}
					seen[name] = true
					paths := samplePaths(name)
					if len(paths) == 0 {
						t.Errorf("%s: no sample request encodes: %v", name, lastErr[name])
					}
					for _, path := range paths {
						checked++
						if seg, ok := dialect.DoubledSegment(ep.BaseURL, path); ok {
							t.Errorf("%s under %s: %s repeats %q", name, ep.BaseURL, dialect.JoinURL(ep.BaseURL, path), seg)
						}
					}
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no endpoint checked")
	}
	// Relay dialects (README, Relays and local servers) have no catalog endpoint: their paths are checked
	// under the /v1 base a relay documents.
	for name, base := range relayBases {
		if !registered[name] {
			t.Errorf("relay dialect %s has no registered codec", name)
			continue
		}
		if seen[name] {
			t.Errorf("relay dialect %s is served by a catalog endpoint", name)
		}
		seen[name] = true
		paths := samplePaths(name)
		if len(paths) == 0 {
			t.Errorf("%s: no sample request encodes: %v", name, lastErr[name])
		}
		for _, path := range paths {
			if seg, ok := dialect.DoubledSegment(base, path); ok {
				t.Errorf("%s under %s: %s repeats %q", name, base, dialect.JoinURL(base, path), seg)
			}
		}
	}
	for name := range registered {
		if !seen[name] {
			t.Errorf("%s: no catalog endpoint serves it", name)
		}
	}
}

// relayBases are the base URLs of the relay dialects, as the relays document them.
var relayBases = map[string]string{
	"newapi.videos": "https://relay.example.com/v1",
	"openai.videos": "https://relay.example.com/v1",
}

func TestURLJoin(t *testing.T) {
	for _, tc := range [][3]string{
		{"https://api.openai.com/v1", "chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.openai.com/v1/", "/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://api.deepseek.com/beta", "completions", "https://api.deepseek.com/beta/completions"},
		{"https://api.anthropic.com", "v1/messages", "https://api.anthropic.com/v1/messages"},
		{"https://api.x.ai/v1", "", "https://api.x.ai/v1"},
	} {
		if got := dialect.JoinURL(tc[0], tc[1]); got != tc[2] {
			t.Errorf("%s + %s = %s, want %s", tc[0], tc[1], got, tc[2])
		}
	}
	for _, tc := range []struct {
		base, path string
		seg        []string
	}{
		{"https://api.deepseek.com/beta", "v1/completions", nil},
		{"https://api.openai.com/v1", "v1/chat/completions", []string{"v1"}},
		{"https://api.openai.com/v1/", "/v1/chat/completions", []string{"v1"}},
		{"https://relay.example.com/v1/chat/completions", "chat/completions", []string{"chat", "completions"}},
		{"https://relay.example.com/v1/chat", "chat/completions", []string{"chat"}},
		{"https://api.anthropic.com", "v1/messages", nil},
		{"https://relay.example.com/{model}", "{model}/status", nil},
		{"https://relay.example.com/v1?x=1", "v1/x", []string{"v1"}},
		{"://bad", "v1", nil},
		// escapes stay within their segment
		{"https://relay.example.com/tenant%2Fv1", "v1/messages", nil},
		{"https://relay.example.com/a%2Fv1/v1", "v1/messages", []string{"v1"}},
		{"https://relay.example.com/my%20team", "my team/x", []string{"my team"}},
	} {
		seg, ok := dialect.DoubledSegment(tc.base, tc.path)
		if !slices.Equal(seg, tc.seg) || ok != (tc.seg != nil) {
			t.Errorf("DoubledSegment(%s, %s) = %q, %v; want %q", tc.base, tc.path, seg, ok, tc.seg)
		}
	}
	// JoinURL keeps the base's escapes as they are
	for _, tc := range [][3]string{
		{"https://relay.example.com/tenant%2Fblue/v1", "chat/completions", "https://relay.example.com/tenant%2Fblue/v1/chat/completions"},
		{"https://relay.example.com/a%3Fb/v1/", "models", "https://relay.example.com/a%3Fb/v1/models"},
		{"https://relay.example.com/a%23b%25c/v1", "models", "https://relay.example.com/a%23b%25c/v1/models"},
	} {
		got := dialect.JoinURL(tc[0], tc[1])
		r, err := http.NewRequest("GET", got, nil)
		if got != tc[2] || err != nil || r.URL.EscapedPath() != strings.TrimPrefix(tc[2], "https://relay.example.com") {
			t.Errorf("JoinURL(%s, %s) = %s (%v)", tc[0], tc[1], got, err)
		}
	}
}

// samplePaths encodes small requests of every kind the dialect's codec takes and returns their paths.
func samplePaths(name string) []string {
	var out []string
	add := func(w *wire.Outbound) {
		if w != nil {
			p, _, _ := strings.Cut(w.Path, "?")
			out = append(out, p)
		}
	}
	if c, err := wire.CodecOf[wire.Named](name); err == nil {
		add(sample(name, c))
	}
	if j, err := wire.CodecOf[wire.Jobs](name); err == nil {
		add(j.EncodePoll("id"))
	}
	if c, err := wire.CodecOf[wire.Contents](name); err == nil {
		add(c.EncodeContent("id", 0))
	}
	if r, err := wire.CodecOf[wire.Results](name); err == nil {
		add(r.EncodeResult("id"))
	}
	if c, err := wire.CodecOf[wire.Cancels](name); err == nil {
		add(c.EncodeCancel("id"))
	}
	return out
}

// sample encodes a small request of the kind the codec's EncodeRequest takes, whatever that kind is:
// a chat request (then with a video, for APIs that take one), or a request filled by fill, tried with
// its operation as the default one, then as a list, then as a create. Nil when every try is refused.
func sample(name string, c wire.Named) *wire.Outbound {
	m := reflect.ValueOf(c).MethodByName("EncodeRequest")
	if !m.IsValid() || m.Type().NumIn() != 2 || m.Type().In(0).Kind() != reflect.Pointer {
		return nil
	}
	kind := m.Type().In(0).Elem()
	var tries []reflect.Value
	if kind == reflect.TypeOf(neutral.Request{}) {
		withVideo := smallChat()
		withVideo.Messages[0].Parts = append(withVideo.Messages[0].Parts, neutral.Part{Type: neutral.PartVideo,
			Media: &neutral.Media{MIMEType: "video/mp4", URL: "s3://bucket/video.mp4"}})
		tries = []reflect.Value{reflect.ValueOf(smallChat()), reflect.ValueOf(withVideo)}
	} else {
		for _, op := range []string{"", "list", "create"} {
			req := reflect.New(kind)
			fill(req.Elem(), 0)
			if f := req.Elem().FieldByName("Operation"); op != "" {
				if !f.IsValid() || f.Kind() != reflect.String {
					break
				}
				f.SetString(op)
			}
			tries = append(tries, req)
		}
	}
	for _, req := range tries {
		if set, ok := overrides[name]; ok {
			set(req.Elem())
		}
		out := m.Call([]reflect.Value{req, reflect.ValueOf(wire.EncodeOptions{})})
		if err, _ := out[1].Interface().(error); err != nil {
			lastErr[name] = err
			continue
		}
		return out[0].Interface().(*wire.Outbound)
	}
	return nil
}

// overrides complete the filled request where a dialect checks a value's shape.
var overrides = map[string]func(v reflect.Value){
	"ark.batch_jobs": func(v reflect.Value) { // input and output are TOS objects
		v.FieldByName("Input").Set(reflect.ValueOf(&neutral.Media{URL: "tos://bucket/in.jsonl"}))
		v.FieldByName("Output").Set(reflect.ValueOf(&neutral.Media{URL: "tos://bucket/out/"}))
	},
	"volcspeech.asr_file":          audioByURL,
	"dashscope.file_transcription": audioByURL,
	"dashscope.filetrans":          audioByURL,
}

// audioByURL sets a transcription request's audio to a URL, for APIs that take the audio by URL only.
func audioByURL(v reflect.Value) {
	v.FieldByName("Audio").Set(reflect.ValueOf(neutral.Media{URL: "https://example.com/a.mp3"}))
}

// lastErr keeps why a dialect's sample was refused, for the report of one that encodes nothing.
var lastErr = map[string]error{}

// fill sets what a small request of any kind needs: a model, a text where a field takes the content,
// one text part, one input, a short audio, a list operation.
func fill(v reflect.Value, depth int) {
	if depth > 3 {
		return
	}
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f, sf := v.Field(i), t.Field(i)
		if !sf.IsExported() {
			continue
		}
		switch {
		case f.Type() == reflect.TypeOf(json.RawMessage{}) && contentFields[sf.Name]:
			f.Set(reflect.ValueOf(json.RawMessage(`"m"`)))
		case f.Kind() == reflect.String && contentFields[sf.Name]:
			f.SetString("m")
		case f.Type() == reflect.TypeOf(&neutral.Media{}) && contentFields[sf.Name]:
			f.Set(reflect.ValueOf(media(sf.Name)))
		case f.Type() == reflect.TypeOf(neutral.Media{}) && contentFields[sf.Name]:
			f.Set(reflect.ValueOf(*media(sf.Name)))
		case f.Type() == reflect.TypeOf([]neutral.Media{}) && contentFields[sf.Name]:
			f.Set(reflect.ValueOf([]neutral.Media{*media(sf.Name)}))
		case f.Type() == reflect.TypeOf(&neutral.Request{}):
			f.Set(reflect.ValueOf(smallChat()))
		case f.Type() == reflect.TypeOf([]neutral.Part{}) && contentFields[sf.Name]:
			f.Set(reflect.ValueOf([]neutral.Part{{Type: neutral.PartText, Text: "m"}}))
		case f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.String && contentFields[sf.Name]:
			f.Set(reflect.ValueOf([]string{"m"}).Convert(f.Type()))
		case f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.Struct && contentFields[sf.Name]:
			s := reflect.MakeSlice(f.Type(), 1, 1)
			fill(s.Index(0), depth+1)
			f.Set(s)
		}
	}
}

var contentFields = map[string]bool{"Model": true, "Input": true, "Inputs": true, "Prompt": true, "Text": true,
	"URL": true, "Audio": true, "Parts": true, "Endpoint": true, "Window": true, "Instructions": true,
	"Name": true, "Output": true, "Images": true}

func media(field string) *neutral.Media {
	if field == "Images" {
		return &neutral.Media{MIMEType: "image/png", URL: "https://example.com/x.png"}
	}
	return &neutral.Media{MIMEType: "audio/mpeg", Data: []byte("x"), Filename: "x.mp3"}
}

func smallChat() *neutral.Request {
	max := 16
	return &neutral.Request{Model: "m", MaxOutputTokens: &max,
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}
}
