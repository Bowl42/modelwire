package dialecttest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// PatchedModel is the model id the passthrough checks write.
const PatchedModel = "patched-model"

// extensionName is the member the checks add to the final usage.
const extensionName = "xextension"

// junk is a member no dialect defines, which the checks add to every response object and Patch.Standard
// must remove.
const junk = "x_unknown_member"

// extension is the usage member the checks add.
var extension = patch.Member{Name: extensionName, Value: []byte(`{"amount":"0.01"}`)}

// addJunk adds the junk member to a JSON object's top level.
func addJunk(b []byte) []byte {
	t := bytes.TrimSpace(b)
	if len(t) < 2 || t[0] != '{' {
		return b
	}
	return append([]byte(`{"`+junk+`":1,`), t[1:]...)
}

// chatAPI is the API of a chat codec.
func chatAPI(t *testing.T, c wire.Named) *dialect.Chat {
	t.Helper()
	a, err := dialect.Lookup[*dialect.Chat](c.Name())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// response is a 200 response with a body, as an upstream sends it.
func response(body []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: wire.JSONHeader(), Body: io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body))}
}

// PatchedBody checks a codec's body patching on a response body: an empty patch changes nothing; the
// model, the usage extension and an edit land where the codec reads them; Standard removes what the
// dialect does not define. It returns the patched body.
func PatchedBody(t *testing.T, c wire.Endpoint[neutral.Request, neutral.Response], body []byte) []byte {
	t.Helper()
	a := chatAPI(t, c)
	same, err := patch.New().Body(a, nil, body)
	if err != nil || !bytes.Equal(same, body) {
		t.Fatalf("an empty patch changed the body (%v)", err)
	}
	in, err := c.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := a.ReadRawResponse(response(body), dialect.WithPatch(patch.New(patch.Model(PatchedModel))))
	if err != nil {
		t.Fatalf("patch body: %v", err)
	}
	if in.Usage != nil {
		if err := raw.AddUsage(extension); err != nil {
			t.Fatal(err)
		}
	}
	out := raw.Body()
	if in.Usage != nil && !bytes.Contains(out, []byte(extensionName)) {
		t.Errorf("the usage extension is missing:\n%s", out)
	}
	got, err := c.DecodeResponse(wire.JSONResponse(out))
	if err != nil {
		t.Fatalf("the patched body does not decode: %v\n%s", err, out)
	}
	if in.Model != "" && got.Model != PatchedModel {
		t.Errorf("model %q after the patch, want %s", got.Model, PatchedModel)
	}
	got.Model = in.Model
	if !sameResponse(in, got) {
		x, _ := json.Marshal(in)
		y, _ := json.Marshal(got)
		t.Errorf("the patch changed more than asked\nbefore %s\nafter  %s", x, y)
	}
	// Standard removes a member no API defines, and only what the plain body would lose too
	std := patch.New(patch.Standard())
	plain, err := std.Body(a, nil, body)
	if err != nil {
		t.Fatal(err)
	}
	junked, err := std.Body(a, nil, addJunk(body))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(junked, []byte(junk)) {
		t.Errorf("Standard kept a member the dialect does not define:\n%s", junked)
	}
	if !wire.JSONEqual(plain, junked) {
		t.Errorf("Standard on the body with an unknown member differs:\n%s\n%s", plain, junked)
	}
	return out
}

// rawEvents reads a stream's wire events.
func rawEvents(t *testing.T, p wire.Patcher, stream []byte) []wire.RawEvent {
	t.Helper()
	r := p.NewRawReader(bytes.NewReader(stream), wire.Buffers{}, wire.StreamContext{})
	var out []wire.RawEvent
	for {
		ev, err := r.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("raw stream: %v", err)
		}
		out = append(out, wire.RawEvent{Name: ev.Name, ID: bytes.Clone(ev.ID), Comment: ev.Comment, Data: append([]byte(nil), ev.Data...)})
	}
}

func writeRaw(t *testing.T, p wire.Patcher, evs []wire.RawEvent) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := p.NewRawWriter(&buf)
	for _, ev := range evs {
		if err := w.Write(ev); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

// Forward reads a stream with ReadRaw and the patch p and writes it back with NewRawWriter, adding
// members to the final usage when add is set; it returns the bytes written and the number of events
// that carried the final usage.
func Forward(t *testing.T, a *dialect.Chat, stream []byte, p *patch.Patch, add ...patch.Member) ([]byte, int) {
	t.Helper()
	out, finals, _ := forward(t, a, stream, p, add...)
	return out, finals
}

func forward(t *testing.T, a *dialect.Chat, stream []byte, p *patch.Patch, add ...patch.Member) ([]byte, int, int) {
	t.Helper()
	var out bytes.Buffer
	raw := a.ReadRaw(response(stream), dialect.WithPatch(p))
	w := a.NewRawWriter(&out)
	finals, answers := 0, 0
	for raw.Next() {
		if raw.Facts().Answer {
			answers++
		}
		if raw.Facts().FinalUsage {
			finals++
			if len(add) > 0 {
				if err := raw.AddUsage(add...); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := w.Write(raw.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatalf("passthrough: %v", err)
	}
	return out.Bytes(), finals, answers
}

// PatchedStream checks a passthrough of a codec's stream: without a patch the events written decode as
// the stream does; with one, the model and the final usage extension land where the codec reads them,
// exactly once, and Standard removes what the dialect does not define.
func PatchedStream(t *testing.T, c wire.Codec, stream []byte) {
	t.Helper()
	p, ok := c.(wire.Patcher)
	if !ok {
		t.Fatalf("%s does not implement wire.Patcher", c.Name())
	}
	a := chatAPI(t, c)
	want := Accumulate(t, Events(t, c, bytes.NewReader(stream)))

	plain, finals, answers := forward(t, a, stream, nil)
	if got := Accumulate(t, Events(t, c, bytes.NewReader(plain))); !sameResponse(want, got) {
		t.Errorf("a passthrough without a patch changed the stream:\n%s", plain)
	}
	if want.Usage != nil && finals != 1 {
		t.Errorf("%d events carry the final usage, want 1", finals)
	}
	answered := 0
	for _, x := range want.Parts {
		switch x.Type {
		case neutral.PartText, neutral.PartRefusal, neutral.PartToolCall:
			answered = 1
		}
	}
	if answers != answered {
		t.Errorf("%d events start the answer, want %d", answers, answered)
	}

	patched, _ := Forward(t, a, stream, patch.New(patch.Model(PatchedModel)), extension)
	if n := count(rawEvents(t, p, patched), extensionName); finals > 0 && n != 1 {
		t.Errorf("the usage extension is written %d times, want once:\n%s", n, patched)
	}
	got := Accumulate(t, Events(t, c, bytes.NewReader(patched)))
	if want.Model != "" && got.Model != PatchedModel {
		t.Errorf("model %q after the patch, want %s", got.Model, PatchedModel)
	}
	got.Model = want.Model
	if !sameResponse(want, got) {
		x, _ := json.Marshal(want)
		y, _ := json.Marshal(got)
		t.Errorf("the patch changed more than asked\nbefore %s\nafter  %s", x, y)
	}

	// junk in every event's top-level object, which Standard must remove
	raws := rawEvents(t, p, stream)
	for i := range raws {
		if !raws[i].Comment {
			raws[i].Data = addJunk(raws[i].Data)
		}
	}
	std, _ := Forward(t, a, stream, patch.New(patch.Standard()))
	junked, _ := Forward(t, a, writeRaw(t, p, raws), patch.New(patch.Standard()))
	if count(rawEvents(t, p, junked), junk) > 0 {
		t.Errorf("Standard kept a member the dialect does not define:\n%s", junked)
	}
	if !sameEvents(rawEvents(t, p, std), rawEvents(t, p, junked)) {
		t.Errorf("Standard on the stream with an unknown member differs:\n%s\n%s", std, junked)
	}
	Accumulate(t, Events(t, c, bytes.NewReader(std)))
}

// sameResponse compares two responses as JSON, leaving out the usage extension wherever a decoder kept
// it.
func sameResponse(a, b *neutral.Response) bool {
	norm := func(r *neutral.Response) string {
		raw, _ := json.Marshal(r)
		var v any
		_ = json.Unmarshal(raw, &v)
		out, _ := json.Marshal(dropMember(v))
		return string(out)
	}
	return norm(a) == norm(b)
}

// dropMember removes the extension member at any depth, and the objects that leaves empty.
func dropMember(v any) any {
	switch x := v.(type) {
	case map[string]any:
		delete(x, extensionName)
		for k, e := range x {
			e = dropMember(e)
			if m, ok := e.(map[string]any); ok && len(m) == 0 {
				delete(x, k)
				continue
			}
			x[k] = e
		}
	case []any:
		for i := range x {
			x[i] = dropMember(x[i])
		}
	}
	return v
}

func sameEvents(a, b []wire.RawEvent) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Comment != b[i].Comment {
			return false
		}
		if !bytes.Equal(a[i].Data, b[i].Data) && !wire.JSONEqual(a[i].Data, b[i].Data) {
			return false
		}
	}
	return true
}

// Same reports whether two responses are equal as JSON.
func Same(a, b *neutral.Response) bool { return sameResponse(a, b) }

// count counts the events whose data holds s.
func count(evs []wire.RawEvent, s string) int {
	n := 0
	for _, ev := range evs {
		n += strings.Count(string(ev.Data), s)
	}
	return n
}
