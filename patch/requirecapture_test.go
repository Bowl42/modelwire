package patch_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/patch"
)

// patched applies p to body in memory and through a ReaderAt, which must agree: the error, or the
// captured values asked for.
func patched(t *testing.T, p *patch.Patch, body string, names ...string) (captured []string, err error) {
	t.Helper()
	sp, err := p.Request(chat.Completions, "application/json", []byte(body))
	at, errAt := p.RequestAt(chat.Completions, "application/json", strings.NewReader(body), int64(len(body)))
	if (err == nil) != (errAt == nil) {
		t.Fatalf("%s: in memory %v, through a ReaderAt %v", body, err, errAt)
	}
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		v, ok := sp.Captured(n)
		vAt, okAt := at.Captured(n)
		if ok != okAt || string(v) != string(vAt) {
			t.Fatalf("%s: %s: %q %v, through a ReaderAt %q %v", body, n, v, ok, vAt, okAt)
		}
		if !ok {
			v = []byte("<none>")
		}
		captured = append(captured, string(v))
	}
	return captured, nil
}

// Require refuses a body without the member; Capture gives the top level's value as it came, in the
// pass that patches, and refuses it named twice; a patch that only requires or captures still reads the
// body.
func TestRequireAndCapture(t *testing.T) {
	p := patch.New(patch.Model("served"), patch.Require("model"), patch.Capture("thinking"), patch.Capture("stream"))
	got, err := patched(t, p, `{"model":"m","thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"thinking":1}]}`, "thinking", "stream")
	if err != nil || got[0] != `{"type":"enabled","budget_tokens":2048}` || got[1] != "<none>" {
		t.Errorf("captured %q %v", got, err)
	}
	if _, err := patched(t, p, `{"messages":[],"stream":true}`); err == nil || !strings.Contains(err.Error(), "names no model") {
		t.Errorf("no model: %v", err)
	}
	if _, err := patched(t, p, `{"model":"m","stream":true,"stream":false}`); err == nil || !strings.Contains(err.Error(), "stream twice") {
		t.Errorf("captured twice: %v", err)
	}
	only := patch.New(patch.Capture("stream"))
	if got, err := patched(t, only, `{"model":"m","stream":true}`, "stream"); err != nil || got[0] != "true" {
		t.Errorf("only capture: %q %v", got, err)
	}
	if _, err := patched(t, patch.New(patch.Require("model")), `{}`); err == nil {
		t.Error("only require: no model accepted")
	}
	if _, err := patch.New(patch.Capture("x").In("a")).Request(chat.Completions, "application/json", []byte(`{}`)); err == nil {
		t.Error("Capture In a path compiled")
	}
}

// A member that Set, SetIfAbsent or Replace edits, named twice in its object, is refused, at the top level
// and below it: a reader may take the one the patch did not edit. Deleted twice is no question.
func TestEditedMemberTwice(t *testing.T) {
	for _, o := range []patch.Option{
		patch.Set(patch.Request, "stream", []byte("true")),
		patch.SetIfAbsent(patch.Request, "stream", []byte("true")),
		patch.Replace(patch.Request, "stream", []byte("true")),
	} {
		if _, err := patched(t, patch.New(o), `{"model":"m","stream":false,"stream":true}`); err == nil || !strings.Contains(err.Error(), "stream twice") {
			t.Errorf("top: %v", err)
		}
	}
	nested := patch.New(patch.Replace(patch.Request, "ttl", []byte(`"5m"`)).In("messages", "*", "cache_control"))
	if _, err := patched(t, nested, `{"messages":[{"cache_control":{"ttl":"1h","ttl":"5m"}}]}`); err == nil || !strings.Contains(err.Error(), "messages[0].cache_control") {
		t.Errorf("nested: %v", err)
	}
	if _, err := patched(t, patch.New(patch.Delete(patch.Request, "x")), `{"x":1,"x":2}`); err != nil {
		t.Errorf("deleted twice: %v", err)
	}
}

// The edges: a key with escapes is its name; a required member named twice; one name captured twice
// asked for once; a member each element of a list names once; a member captured and deleted (as it
// came); a member the patch edits below, named twice; a value over the 64 KB window; the options In and
// First refuse; at most 64 members required.
func TestRequireAndCaptureEdges(t *testing.T) {
	p := patch.New(patch.Require("model"), patch.Capture("model"))
	if got, err := patched(t, p, `{"mod`+"\\"+`u0065l":"m"}`, "model"); err != nil || got[0] != `"m"` {
		t.Errorf("escaped key: %q %v", got, err)
	}
	if _, err := patched(t, patch.New(patch.Require("messages")), `{"messages":[],"messages":[]}`); err == nil || !strings.Contains(err.Error(), "messages twice") {
		t.Errorf("required twice: %v", err)
	}
	twice := patch.New(patch.Capture("model"), patch.Join(patch.Capture("model"), patch.Require("model"), patch.Require("model")))
	if got, err := patched(t, twice, `{"model":"m"}`, "model"); err != nil || got[0] != `"m"` {
		t.Errorf("asked twice: %q %v", got, err)
	}
	each := patch.New(patch.Replace(patch.Request, "ttl", []byte(`"5m"`)).In("messages", "*", "cache_control"))
	if _, err := patched(t, each, `{"messages":[{"cache_control":{"ttl":"1h"}},{"cache_control":{"ttl":"1h"}}]}`); err != nil {
		t.Errorf("each element once: %v", err)
	}
	gone := patch.New(patch.Delete(patch.Request, "x"), patch.Capture("x"))
	if got, err := patched(t, gone, `{"x":{"a":1},"y":2}`, "x"); err != nil || got[0] != `{"a":1}` {
		t.Errorf("deleted and captured: %q %v", got, err)
	}
	if _, err := patched(t, patch.New(chat.IncludeUsage()), `{"stream_options":{"a":1},"stream_options":null}`); err == nil || !strings.Contains(err.Error(), "stream_options twice") {
		t.Errorf("walked through twice: %v", err)
	}
	big := strings.Repeat("x", 100<<10)
	if got, err := patched(t, patch.New(patch.Capture("thinking")), `{"model":"m","thinking":"`+big+`"}`, "thinking"); err != nil || got[0] != `"`+big+`"` {
		t.Errorf("over the window: %d %v", len(got), err)
	}
	for _, o := range []patch.Option{patch.Capture("x").First(), patch.Require("x").In("a")} {
		if _, err := patch.New(o).Request(chat.Completions, "application/json", []byte(`{"x":1}`)); err == nil {
			t.Error("In or First on Require or Capture compiled")
		}
	}
	var many []patch.Option
	for i := range 65 {
		many = append(many, patch.Require(fmt.Sprint("m", i)))
	}
	if _, err := patch.New(many...).Request(chat.Completions, "application/json", []byte(`{}`)); err == nil {
		t.Error("65 members required")
	}
}

// A multipart/form-data body's fields are its top level: required, captured, and named once.
func TestRequireAndCaptureForm(t *testing.T) {
	ct := "multipart/form-data; boundary=b"
	form := func(fields ...string) []byte {
		var s strings.Builder
		for i := 0; i < len(fields); i += 2 {
			s.WriteString("--b\r\nContent-Disposition: form-data; name=\"" + fields[i] + "\"\r\n\r\n" + fields[i+1] + "\r\n")
		}
		s.WriteString("--b--\r\n")
		return []byte(s.String())
	}
	p := patch.New(patch.Model("served"), patch.Require("model"), patch.Capture("language"))
	sp, err := p.Request(transcriptions.Transcriptions, ct, form("model", "whisper-1", "language", "en"))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := sp.Captured("language"); !ok || string(v) != "en" {
		t.Errorf("captured %q %v", v, ok)
	}
	if _, err := p.Request(transcriptions.Transcriptions, ct, form("language", "en")); err == nil || !strings.Contains(err.Error(), "names no model") {
		t.Errorf("no model: %v", err)
	}
	if _, err := p.Request(transcriptions.Transcriptions, ct, form("model", "a", "language", "en", "language", "fr")); err == nil || !strings.Contains(err.Error(), "language twice") {
		t.Errorf("captured twice: %v", err)
	}
}
