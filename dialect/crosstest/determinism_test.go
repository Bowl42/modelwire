package crosstest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Prompt caches match a request by its bytes: the same neutral request must encode to the same body and
// headers on every run, whatever order its maps iterate in, and a conversation one message longer must
// keep the bytes of the earlier messages.

const encodings = 20

// shuffled rebuilds every map in v (recursively, through pointers, slices and structs) with its keys
// inserted in a random order.
func shuffled(v reflect.Value, rnd *rand.Rand) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			shuffled(v.Elem(), rnd)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				shuffled(v.Field(i), rnd)
			}
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		for i := 0; i < v.Len(); i++ {
			shuffled(v.Index(i), rnd)
		}
	case reflect.Map:
		if v.IsNil() || !v.CanSet() {
			return
		}
		keys := v.MapKeys()
		rnd.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
		m := reflect.MakeMapWithSize(v.Type(), len(keys))
		for _, k := range keys {
			e := reflect.New(v.Type().Elem()).Elem()
			e.Set(v.MapIndex(k))
			shuffled(e, rnd)
			m.SetMapIndex(k, e)
		}
		v.Set(m)
	}
}

// manyKeys is an Extra for each of the dialects with several fields, so a merge that follows map order
// shows.
func manyKeys(names []string) neutral.Extra {
	e := neutral.Extra{}
	for _, n := range names {
		e[n] = map[string]json.RawMessage{"x_alpha": raw(`1`), "x_bravo": raw(`"b"`), "x_charlie": raw(`[3]`),
			"x_delta": raw(`{"z":1,"a":2}`), "x_echo": raw(`true`), "x_foxtrot": raw(`null`)}
	}
	return e
}

// mapsRequest is the rich fixture with several keys in every map it holds: extras for every chat
// dialect on the request, a message, a part and a tool, metadata, and tool configs, grammars and raw
// tools of several dialects.
func mapsRequest(names []string) *neutral.Request {
	r := richRequest()
	add := func(e *neutral.Extra) {
		if *e == nil {
			*e = neutral.Extra{}
		}
		for k, v := range manyKeys(names) {
			if (*e)[k] == nil {
				(*e)[k] = v
			}
		}
	}
	add(&r.Extra)
	add(&r.Messages[0].Extra)
	add(&r.Messages[0].Parts[0].Extra)
	add(&r.Tools[0].Extra)
	r.Metadata = map[string]string{"ticket": "T-1", "team": "core", "run": "7", "env": "test", "app": "a", "zone": "z"}
	r.Tools[2].Config["openai.responses"] = raw(`{"search_context_size":"low"}`)
	r.Tools[2].Config["google.generate_content"] = raw(`{}`)
	r.Tools[1].Grammar["openai.chat_completions"] = raw(`{"type":"grammar","syntax":"lark","definition":"start: /.+/"}`)
	r.Tools[4].Raw["openai.chat_completions"] = raw(`{"type":"tool_of_a_later_release"}`)
	r.Tools[4].Raw["anthropic.messages"] = raw(`{"type":"tool_of_a_later_release_20990101","name":"later"}`)
	return r
}

// oneTurn is mapsRequest as a dialect that takes one prompt takes it: one user message, no system
// instructions; with a video for the dialects that answer about one.
func oneTurn(names []string, video bool) *neutral.Request {
	r := mapsRequest(names)
	r.System = nil
	r.Messages = []neutral.Message{{Role: neutral.RoleUser, Extra: r.Messages[0].Extra,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hello.", Extra: r.Messages[0].Parts[0].Extra}}}}
	if video {
		r.Messages[0].Parts = append(r.Messages[0].Parts,
			neutral.Part{Type: neutral.PartVideo, Media: &neutral.Media{MIMEType: "video/mp4", Data: []byte("mp4")}})
	}
	return r
}

// inline turns the URLs of a media request's inputs into bytes, for the dialects that take media inline
// only.
func inline(ins []neutral.MediaInput) {
	for i := range ins {
		if ins[i].Media.URL != "" {
			ins[i].Media.URL, ins[i].Media.Data, ins[i].Media.MIMEType = "", []byte("\x89PNG"), "image/png"
		}
	}
}

func headerText(h http.Header) string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s: %q\n", k, h[k])
	}
	return b.String()
}

// sameEncoding encodes the request built by mk n times, each with its maps rebuilt in another order,
// and reports the first encoding that differs from the first one. It returns the error of a codec that
// refuses the request.
func sameEncoding[Req, Resp any](t *testing.T, name string, c wire.Endpoint[Req, Resp], mk func() *Req, opt wire.EncodeOptions, n int) error {
	t.Helper()
	rnd := rand.New(rand.NewSource(int64(len(name))))
	var first *wire.Outbound
	for i := 0; i < n; i++ {
		req := mk()
		shuffled(reflect.ValueOf(req), rnd)
		w, _, err := encodeFixed(c, req, opt)
		if err != nil {
			if i > 0 {
				t.Errorf("%s: encoding %d refused what encoding 0 took: %v", name, i, err)
			}
			return err
		}
		if first == nil {
			first = w
			continue
		}
		if w.Method != first.Method || w.Path != first.Path {
			t.Errorf("%s: encoding %d goes to %s %s, encoding 0 to %s %s", name, i, w.Method, w.Path, first.Method, first.Path)
			return nil
		}
		if a, b := headerText(first.Headers), headerText(w.Headers); a != b {
			t.Errorf("%s: encoding %d has other headers:\n%s\nencoding 0:\n%s", name, i, b, a)
			return nil
		}
		if a, b := first.Body.Flat(), w.Body.Flat(); !bytes.Equal(a, b) {
			at := 0
			for at < len(b) && at < len(a) && b[at] == a[at] {
				at++
			}
			t.Errorf("%s: encoding %d differs from encoding 0 at byte %d:\n%s\nencoding 0:\n%s", name, i, at,
				around(b, at), around(a, at))
			return nil
		}
	}
	return nil
}

func around(b []byte, at int) string {
	from, to := max(0, at-80), min(len(b), at+80)
	return string(b[from:to])
}

// TestEncodingIsDeterministic encodes the rich fixture (and every request sample) into every chat
// dialect many times, its maps rebuilt in another order each time: the bodies and headers are the same
// bytes every time.
func TestEncodingIsDeterministic(t *testing.T) {
	cs := chats(t)
	var names []string
	for _, c := range cs {
		names = append(names, c.name)
	}
	prepare := func(src *neutral.Request, to chat) func() *neutral.Request {
		return func() *neutral.Request {
			req, _ := wire.Clone(src)
			if to.model != "" {
				req.Model = to.model
			}
			if to.streams == nil {
				req.Stream = false
			}
			return req
		}
	}
	for _, to := range cs {
		opt := wire.EncodeOptions{Model: model(t, to.model, to.name)}
		var err error
		for i, src := range []*neutral.Request{mapsRequest(names), oneTurn(names, false), oneTurn(names, true)} {
			if err = sameEncoding(t, fmt.Sprintf("fixture %d -> %s", i, to.name), to.c, prepare(src, to), opt, encodings); err == nil {
				break
			}
		}
		if err != nil {
			t.Errorf("%s refuses the fixture and its one turns: %v", to.name, err)
		}
	}
	for _, from := range cs {
		for _, s := range from.requests {
			src, err := from.c.DecodeRequest(&wire.Inbound{Method: "POST", Path: s.path, Headers: s.headers, Body: read(t, s.file)})
			if err != nil {
				t.Fatalf("%s %s: %v", from.name, s.file, err)
			}
			for _, to := range cs {
				opt := wire.EncodeOptions{Model: model(t, to.model, to.name)}
				_ = sameEncoding(t, fmt.Sprintf("%s (%s) -> %s", from.name, s.file, to.name), to.c, prepare(src, to), opt, encodings/2)
			}
		}
	}
}

// TestMediaEncodingIsDeterministic is TestEncodingIsDeterministic for the image and video dialects.
func TestMediaEncodingIsDeterministic(t *testing.T) {
	var names []string
	for _, d := range append(append([]mediaDialect(nil), imageDialects...), videoDialects...) {
		names = append(names, d.name)
	}
	for _, d := range imageDialects {
		c, err := wire.CodecOf[wire.Endpoint[neutral.ImageRequest, neutral.ImageResponse]](d.name)
		if err != nil {
			t.Fatal(err)
		}
		mk := func(inlined bool) func() *neutral.ImageRequest {
			return func() *neutral.ImageRequest {
				r := richImageRequest()
				if d.model != "" {
					r.Model = d.model
				}
				r.Extra = manyKeys(names)
				r.Inputs[2].Extra = manyKeys(names)
				if inlined {
					inline(r.Inputs)
				}
				return r
			}
		}
		opt := wire.EncodeOptions{Model: model(t, d.model, d.name)}
		if err := sameEncoding(t, "image fixture -> "+d.name, c, mk(false), opt, encodings); err != nil {
			if err := sameEncoding(t, "image fixture inline -> "+d.name, c, mk(true), opt, encodings); err != nil {
				t.Errorf("%s refuses the image fixture: %v", d.name, err)
			}
		}
	}
	for _, d := range videoDialects {
		c, err := wire.CodecOf[wire.Endpoint[neutral.VideoRequest, neutral.VideoJob]](d.name)
		if err != nil {
			t.Fatal(err)
		}
		mk := func(inlined bool) func() *neutral.VideoRequest {
			return func() *neutral.VideoRequest {
				r := richVideoRequest()
				if d.model != "" {
					r.Model = d.model
				}
				r.Extra = manyKeys(names)
				r.Extra.Set("minimax.video_template", "template_id", raw(`"t1"`)) // a template is what that dialect fills
				r.Inputs[0].Extra = manyKeys(names)
				if inlined {
					inline(r.Inputs)
				}
				return r
			}
		}
		opt := wire.EncodeOptions{Model: model(t, d.model, d.name)}
		if err := sameEncoding(t, "video fixture -> "+d.name, c, mk(false), opt, encodings); err != nil {
			if err := sameEncoding(t, "video fixture inline -> "+d.name, c, mk(true), opt, encodings); err != nil {
				t.Errorf("%s refuses the video fixture: %v", d.name, err)
			}
		}
	}
	mediaSamplesDeterministic[neutral.ImageRequest, neutral.ImageResponse](t, imageDialects,
		func(m string) *neutral.ImageRequest { return &neutral.ImageRequest{Model: m, Prompt: "a cat"} })
	mediaSamplesDeterministic[neutral.VideoRequest, neutral.VideoJob](t, videoDialects,
		func(m string) *neutral.VideoRequest { return &neutral.VideoRequest{Model: m, Prompt: "a cat"} })
}

// mediaSamplesDeterministic encodes every request sample of a media dialect back into the dialect many
// times: what the decoder kept (fields of its own, markers) is written in the same order every time.
// probe is a request any dialect of the kind encodes, whose path the samples are decoded with.
func mediaSamplesDeterministic[Req, Resp any](t *testing.T, ds []mediaDialect, probe func(model string) *Req) {
	t.Helper()
	for _, d := range ds {
		c, err := wire.CodecOf[wire.Endpoint[Req, Resp]](d.name)
		if err != nil {
			t.Fatal(err)
		}
		path := ""
		if w, err := c.EncodeRequest(probe("m"), wire.EncodeOptions{}); err == nil {
			path = w.Path
		}
		for _, f := range samples(t, d.pkg, "request") {
			body := read(t, f)
			if _, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: path, Body: body}); err != nil {
				continue // a sample of another endpoint of the package
			}
			mk := func() *Req {
				r, _ := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: path, Body: body})
				return r
			}
			_ = sameEncoding(t, fmt.Sprintf("%s (%s)", d.name, f), c, mk, wire.EncodeOptions{}, encodings/2)
		}
	}
}

// sameBytes encodes what mk builds n times, its maps rebuilt in another order each time, and reports the
// first encoding that differs from the first one.
func sameBytes[T any](t *testing.T, name string, mk func() *T, encode func(*T) ([]byte, error), n int) {
	t.Helper()
	rnd := rand.New(rand.NewSource(int64(len(name))))
	var first []byte
	for i := 0; i < n; i++ {
		v := mk()
		shuffled(reflect.ValueOf(v), rnd)
		b, err := encode(v)
		if err != nil {
			if i > 0 {
				t.Errorf("%s: encoding %d failed where encoding 0 did not: %v", name, i, err)
			} else if testing.Verbose() {
				t.Logf("%s: not encoded: %v", name, err)
			}
			return
		}
		if i == 0 {
			first = b
			continue
		}
		if !bytes.Equal(first, b) {
			at := 0
			for at < len(b) && at < len(first) && b[at] == first[at] {
				at++
			}
			t.Errorf("%s: encoding %d differs from encoding 0 at byte %d:\n%s\nencoding 0:\n%s", name, i, at,
				around(b, at), around(first, at))
			return
		}
	}
}

// TestResponseEncodingIsDeterministic encodes the rich response (with extras of every chat dialect on it,
// its parts and its usage), as a whole and as a stream, into every chat dialect as a response of its own
// (whose extras it writes; its creation time pinned, as one decoded keeps it) many times, and every media
// response sample back into its own dialect: the same bytes every time.
func TestResponseEncodingIsDeterministic(t *testing.T) {
	cs := chats(t)
	var names []string
	for _, c := range cs {
		names = append(names, c.name)
	}
	mk := func() *neutral.Response {
		r := richResponse()
		r.Job = nil
		for k, v := range manyKeys(names) {
			if r.Extra[k] == nil {
				r.Extra[k] = v
			}
		}
		r.Parts[2].Extra = manyKeys(names)
		r.Usage.Extra = manyKeys(names)
		return r
	}
	for _, to := range cs {
		m := model(t, to.model, to.name)
		mk := func() *neutral.Response {
			r := mk()
			r.Origin = to.name
			r.Extra.Set(to.name, "created", raw(`1700000000`))
			return r
		}
		sameBytes(t, "response -> "+to.name, mk, func(r *neutral.Response) ([]byte, error) {
			w, err := to.c.EncodeResponse(r, wire.ResponseOptions{Model: m, Diag: &wire.Diagnosis{}})
			if err != nil {
				return nil, err
			}
			return w.Body, nil
		}, encodings)
		if to.streams == nil {
			continue
		}
		sameBytes(t, "stream -> "+to.name, mk, func(r *neutral.Response) ([]byte, error) {
			var buf bytes.Buffer
			enc := to.streams.NewEventEncoder(&buf, wire.ResponseOptions{Model: m, Diag: &wire.Diagnosis{}}, wire.Events)
			for _, e := range streamOf(r) {
				if err := enc.Write(e); err != nil {
					return nil, err
				}
			}
			if err := enc.Close(); err != nil {
				return nil, err
			}
			return buf.Bytes(), nil
		}, encodings)
	}
	mediaResponsesDeterministic[neutral.ImageRequest, neutral.ImageResponse](t, imageDialects)
	mediaResponsesDeterministic[neutral.VideoRequest, neutral.VideoJob](t, videoDialects)
}

// mediaResponsesDeterministic decodes every response sample of a media dialect and encodes it back many
// times.
func mediaResponsesDeterministic[Req, Resp any](t *testing.T, ds []mediaDialect) {
	t.Helper()
	for _, d := range ds {
		c, err := wire.CodecOf[wire.Endpoint[Req, Resp]](d.name)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range samples(t, d.pkg, "response", "poll", "result") {
			body := read(t, f)
			if _, err := c.DecodeResponse(wire.JSONResponse(body)); err != nil {
				continue // a sample of another endpoint of the package, or an error body
			}
			mk := func() *Resp {
				r, _ := c.DecodeResponse(wire.JSONResponse(body))
				return r
			}
			sameBytes(t, fmt.Sprintf("%s (%s)", d.name, f), mk, func(r *Resp) ([]byte, error) {
				w, err := c.EncodeResponse(r, wire.ResponseOptions{Diag: &wire.Diagnosis{}})
				if err != nil {
					return nil, err
				}
				return w.Body, nil
			}, encodings/2)
		}
	}
}

// jsonChange is a difference between the encoding of a conversation and of the same conversation one
// message longer, other than messages added at the end of an array.
type jsonChange struct {
	path, what string
}

// grown is an array of the longer encoding with elements added at its end: the end of its last earlier
// element in the shorter body.
type grown struct {
	path string
	end  int
}

// compareGrowth walks two JSON values, a in the shorter encoding and b in the longer one, and collects
// what differs besides elements appended to an array and text appended to a string.
func compareGrowth(path string, a []byte, as, ae int, b []byte, bs, be int, changes *[]jsonChange, grows *[]grown) {
	av, bv := a[as:ae], b[bs:be]
	if bytes.Equal(av, bv) {
		return
	}
	switch {
	case av[0] == '{' && bv[0] == '{':
		type span struct{ s, e int }
		am, bm := map[string]span{}, map[string]span{}
		var aorder, border []string
		_, _ = jsonscan.Each(a, as, func(m jsonscan.Member) bool {
			am[m.Name()] = span{m.Start, m.End}
			aorder = append(aorder, m.Name())
			return true
		})
		_, _ = jsonscan.Each(b, bs, func(m jsonscan.Member) bool {
			bm[m.Name()] = span{m.Start, m.End}
			border = append(border, m.Name())
			return true
		})
		for _, k := range aorder {
			if y, ok := bm[k]; ok {
				x := am[k]
				compareGrowth(path+"."+k, a, x.s, x.e, b, y.s, y.e, changes, grows)
			} else {
				*changes = append(*changes, jsonChange{path + "." + k, "removed"})
			}
		}
		for _, k := range border {
			if _, ok := am[k]; !ok {
				*changes = append(*changes, jsonChange{path + "." + k, "added"})
			}
		}
		var common []string
		for _, k := range border {
			if _, ok := am[k]; ok {
				common = append(common, k)
			}
		}
		var acommon []string
		for _, k := range aorder {
			if _, ok := bm[k]; ok {
				acommon = append(acommon, k)
			}
		}
		if strings.Join(common, ",") != strings.Join(acommon, ",") {
			*changes = append(*changes, jsonChange{path, "fields reordered"})
		}
	case av[0] == '[' && bv[0] == '[':
		type span struct{ s, e int }
		var ae2, be2 []span
		_, _ = jsonscan.Elements(a, as, func(s, e int) bool { ae2 = append(ae2, span{s, e}); return true })
		_, _ = jsonscan.Elements(b, bs, func(s, e int) bool { be2 = append(be2, span{s, e}); return true })
		if len(be2) < len(ae2) {
			*changes = append(*changes, jsonChange{path, fmt.Sprintf("%d elements, then %d", len(ae2), len(be2))})
			return
		}
		for i := range ae2 {
			compareGrowth(fmt.Sprintf("%s[%d]", path, i), a, ae2[i].s, ae2[i].e, b, be2[i].s, be2[i].e, changes, grows)
		}
		if len(be2) > len(ae2) && len(ae2) > 0 {
			*grows = append(*grows, grown{path, ae2[len(ae2)-1].e})
		}
	case av[0] == '"' && bv[0] == '"' && bytes.HasPrefix(bv, av[:len(av)-1]):
		// text appended to a string: a prompt the dialect writes as one text
	default:
		*changes = append(*changes, jsonChange{path, "changes"})
	}
}

// oneTurnDialects take one prompt (a text, or a text in the model's chat template), not a
// conversation: there is no earlier message to keep.
var oneTurnDialects = map[string]bool{"openai.completions": true, "bedrock.meta_llama": true,
	"bedrock.mistral_text_completion": true, "bedrock.twelvelabs_pegasus": true}

// growth is a conversation and the messages a caller appends to it, one at a time.
type growth struct {
	name  string
	base  func() *neutral.Request
	turns []neutral.Message
}

func growths() []growth {
	text := func(s string) []neutral.Part { return []neutral.Part{{Type: neutral.PartText, Text: s}} }
	upTo := func(n int) func() *neutral.Request {
		return func() *neutral.Request {
			r := richRequest()
			r.Messages = r.Messages[:n]
			return r
		}
	}
	return []growth{
		// a reply, then the user's next question
		{"reply", richRequest, []neutral.Message{
			{Role: neutral.RoleAssistant, Parts: text("You are welcome.")},
			{Role: neutral.RoleUser, Parts: text("And tomorrow?")}}},
		// after a tool result: the user's message, then a reply (some formats put tool results in user turns)
		{"after tool result", upTo(3), []neutral.Message{
			{Role: neutral.RoleUser, Parts: text("Thanks.")},
			{Role: neutral.RoleAssistant, Parts: text("You are welcome.")}}},
		// a turn with reasoning and a tool call, its result, then the user's next message: the reasoning of
		// a turn the user answered stays as it was sent
		{"reasoning turn", richRequest, []neutral.Message{
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{
				{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: "Check the weather."}},
				{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_3", Name: "get_weather", Arguments: raw(`{"city":"Rome"}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult,
				ToolResult: &neutral.ToolResult{CallID: "call_3", Name: "get_weather", Content: text("21C")}}}},
			{Role: neutral.RoleUser, Parts: text("And Rome?")}}},
	}
}

// TestAppendKeepsEarlierMessages encodes conversations into every chat dialect, then each with one
// message more, and one more again: the encoding of every earlier message stays the same bytes, and so
// does the body up to the end of the last earlier message where nothing before it depends on the
// conversation's end. A conversation a dialect refuses is compared with the next one it takes.
func TestAppendKeepsEarlierMessages(t *testing.T) {
	for _, to := range chats(t) {
		opt := wire.EncodeOptions{Model: model(t, to.model, to.name)}
		got := map[string]string{}
		pairs := 0
		for _, g := range growths() {
			var prev []byte
			prevAt := -1
			for n := 0; n <= len(g.turns); n++ {
				req := g.base()
				req.Messages = append(req.Messages, g.turns[:n]...)
				if to.model != "" {
					req.Model = to.model
				}
				if to.streams == nil {
					req.Stream = false
				}
				w, _, err := encodeFixed(to.c, req, opt)
				if err != nil {
					continue
				}
				if prev != nil {
					pairs++
					a, b := prev, w.Body.Flat()
					var changes []jsonChange
					var grows []grown
					compareGrowth("", a, jsonscan.SkipSpace(a, 0), len(a), b, jsonscan.SkipSpace(b, 0), len(b), &changes, &grows)
					for _, c := range changes {
						got[g.name+": "+c.path] = c.what
					}
					if testing.Verbose() {
						t.Logf("%s, %s: %d and %d messages appended: changes %v, grown %v", to.name, g.name, prevAt, n, changes, grows)
					}
					if len(changes) == 0 {
						for _, gr := range grows {
							if !bytes.Equal(a[:gr.end], b[:gr.end]) {
								got[g.name+": "+gr.path] = "body prefix differs"
							}
						}
						if len(grows) == 0 {
							t.Errorf("%s, %s: %d and %d messages appended encode with no array grown", to.name, g.name, prevAt, n)
						}
					}
				}
				prev, prevAt = w.Body.Flat(), n
			}
		}
		if pairs == 0 != oneTurnDialects[to.name] {
			t.Errorf("%s: takes conversations: %v", to.name, pairs > 0)
		}
		for _, p := range wire.SortedKeys(got) {
			t.Errorf("%s: appending a message changes %s (%s)", to.name, p, got[p])
		}
	}
}

// No encoder reads a clock (or any other source of its own): a response without its own creation time
// is written without one, or with the time the caller gives (ResponseOptions.Created), whole and as a
// stream, in every chat dialect. This does not pass by finishing within one second: an encoder that read
// the clock would write a time the response did not give.
func TestEncodersReadNoClock(t *testing.T) {
	const given = 1234567890
	for _, to := range chats(t) {
		m := model(t, to.model, to.name)
		r := richResponse()
		r.Job = nil
		r.Origin, r.Extra = "other.dialect", nil
		for _, created := range []int64{0, given} {
			opt := wire.ResponseOptions{Model: m, Diag: &wire.Diagnosis{}, Created: created}
			check := func(how string, body []byte) {
				now := strconv.FormatInt(time.Now().Unix(), 10)
				prev := strconv.FormatInt(time.Now().Unix()-1, 10)
				if bytes.Contains(body, []byte(now)) || bytes.Contains(body, []byte(prev)) {
					t.Errorf("%s %s: the clock's time is written: %s", to.name, how, body)
				}
				if created != 0 && bytes.Contains(body, []byte(`"created"`)) && !bytes.Contains(body, []byte(strconv.FormatInt(given, 10))) {
					t.Errorf("%s %s: created is not the caller's: %s", to.name, how, body)
				}
			}
			w, err := to.c.EncodeResponse(r, opt)
			if err != nil {
				t.Fatal(err)
			}
			check("whole", w.Body)
			if to.streams == nil {
				continue
			}
			var buf bytes.Buffer
			opt.Diag, opt.ListLoss = &wire.Diagnosis{}, true
			enc := to.streams.NewEventEncoder(&buf, opt, wire.Events)
			for _, e := range streamOf(r) {
				if err := enc.Write(e); err != nil {
					t.Fatal(err)
				}
			}
			if err := enc.Close(); err != nil {
				t.Fatal(err)
			}
			check("stream", buf.Bytes())
		}
	}
}
