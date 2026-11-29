package patch_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/google/openaicompat"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/patch"
)

// both patches a request body in memory and through a ReaderAt, which must agree, body and changes.
func both(t *testing.T, p *patch.Patch, body string) (string, []patch.Change) {
	t.Helper()
	sp, err := p.Request(chat.Completions, "application/json", []byte(body))
	if err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	got, _ := sp.AppendTo(nil)
	at, err := p.RequestAt(chat.Completions, "application/json", strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("%s: at: %v", body, err)
	}
	gotAt, _ := at.AppendTo(nil)
	if !json.Valid(got) {
		t.Errorf("%s: patched to no JSON: %s", body, got)
	}
	if string(got) != string(gotAt) || changes(sp.Changes()) != changes(at.Changes()) {
		t.Errorf("%s: in memory and through a ReaderAt differ:\n %s %s\n %s %s", body, got, changes(sp.Changes()), gotAt, changes(at.Changes()))
	}
	return string(got), sp.Changes()
}

// changes renders changes as "op path before>after; ...".
func changes(cs []patch.Change) string {
	var s []string
	for _, c := range cs {
		s = append(s, fmt.Sprintf("%s %s %s>%s", c.Op, c.Path, c.Before, c.After))
	}
	return strings.Join(s, "; ")
}

// Edits below the top level: the objects of a path made where absent, merged into where present, a value
// on it that is no object left as it is; every element of an array with "*"; Replace only where present;
// DeleteValue by value; First puts what it adds first. What changed is reported, place by place.
func TestNestedEdits(t *testing.T) {
	thoughts := patch.New(openaicompat.IncludeThoughts())
	for _, c := range []struct{ name, body, want, changes string }{
		{"no extra_body", `{"model":"gemini-3-pro","messages":[]}`,
			`{"model":"gemini-3-pro","messages":[],"extra_body":{"google":{"thinking_config":{"include_thoughts":true}}}}`,
			`add extra_body >{"google":{"thinking_config":{"include_thoughts":true}}}`},
		{"extra_body without google", `{"extra_body":{"cached_content":"c"},"model":"m"}`,
			`{"extra_body":{"cached_content":"c","google":{"thinking_config":{"include_thoughts":true}}},"model":"m"}`,
			`add extra_body.google >{"thinking_config":{"include_thoughts":true}}`},
		{"thinking_config present", `{"extra_body":{"google":{"thinking_config":{"thinking_level":"high"}}}}`,
			`{"extra_body":{"google":{"thinking_config":{"thinking_level":"high","include_thoughts":true}}}}`,
			`add extra_body.google.thinking_config.include_thoughts >true`},
		{"empty thinking_config", `{"extra_body":{"google":{"thinking_config":{}}}}`,
			`{"extra_body":{"google":{"thinking_config":{"include_thoughts":true}}}}`,
			`add extra_body.google.thinking_config.include_thoughts >true`},
		{"include_thoughts present", `{"extra_body":{"google":{"thinking_config":{"include_thoughts":false}}}}`,
			`{"extra_body":{"google":{"thinking_config":{"include_thoughts":false}}}}`, ``},
		{"extra_body null", `{"extra_body":null}`, `{"extra_body":null}`, `skipped extra_body null>`},
		{"google a string", `{"extra_body":{"google":"x"}}`, `{"extra_body":{"google":"x"}}`, `skipped extra_body.google "x">`},
	} {
		got, ch := both(t, thoughts, c.body)
		if got != c.want || changes(ch) != c.changes {
			t.Errorf("%s:\n got %s  %s\nwant %s  %s", c.name, got, changes(ch), c.want, c.changes)
		}
	}

	ttl := patch.New(patch.Replace(patch.Request, "ttl", []byte(`"5m"`)).In("messages", "*", "content", "*", "cache_control"))
	got, ch := both(t, ttl, `{"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral","ttl":"1h"}},`+
		`{"type":"text","text":"b","cache_control":{"type":"ephemeral"}}]},{"role":"user","content":"plain"},`+
		`{"role":"user","content":[{"type":"text","cache_control":{"ttl":"5m"}},{"cache_control":{"ttl":"1h"}}]}]}`)
	want := `{"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral","ttl":"5m"}},` +
		`{"type":"text","text":"b","cache_control":{"type":"ephemeral"}}]},{"role":"user","content":"plain"},` +
		`{"role":"user","content":[{"type":"text","cache_control":{"ttl":"5m"}},{"cache_control":{"ttl":"5m"}}]}]}`
	wantCh := `replace messages[0].content[0].cache_control.ttl "1h">"5m"; skipped messages[1].content "plain">; ` +
		`replace messages[2].content[1].cache_control.ttl "1h">"5m"`
	if got != want || changes(ch) != wantCh {
		t.Errorf("ttl:\n got %s  %s\nwant %s  %s", got, changes(ch), want, wantCh)
	}

	beta := patch.New(patch.DeleteValue(patch.Request, "anthropic_beta", []byte(`"b"`)),
		patch.DeleteValue(patch.Request, "anthropic_beta", []byte(` "d" `)))
	for _, c := range []struct{ body, want, changes string }{
		{`{"anthropic_beta":["a","b","c"]}`, `{"anthropic_beta":["a","c"]}`, `delete_value anthropic_beta[1] "b">`},
		{`{"anthropic_beta":["b","a"]}`, `{"anthropic_beta":["a"]}`, `delete_value anthropic_beta[0] "b">`},
		{`{"anthropic_beta":["a", "b"]}`, `{"anthropic_beta":["a"]}`, `delete_value anthropic_beta[1] "b">`},
		{`{"anthropic_beta":["b","\u0064"]}`, `{"anthropic_beta":[]}`, `delete_value anthropic_beta[0] "b">; delete_value anthropic_beta[1] "\u0064">`},
		{`{"anthropic_beta":["a"],"x":1}`, `{"anthropic_beta":["a"],"x":1}`, ``},
		{`{"anthropic_beta":"b"}`, `{"anthropic_beta":"b"}`, `skipped anthropic_beta "b">`},
	} {
		got, ch := both(t, beta, c.body)
		if got != c.want || changes(ch) != c.changes {
			t.Errorf("%s:\n got %s  %s\nwant %s  %s", c.body, got, changes(ch), c.want, c.changes)
		}
	}

	first := patch.New(patch.SetIfAbsent(patch.Request, "stream_options", []byte(`{"include_usage":true}`)).First(),
		patch.Set(patch.Request, "store", []byte(`false`)), patch.Delete(patch.Request, "user"),
		patch.Set(patch.Request, "a", []byte(`1`)).In("x", "y").First())
	for _, c := range []struct{ body, want string }{
		{`{"model":"m"}`, `{"stream_options":{"include_usage":true},"x":{"y":{"a":1}},"model":"m","store":false}`},
		{`{}`, `{"stream_options":{"include_usage":true},"x":{"y":{"a":1}},"store":false}`},
		{`{"user":"u"}`, `{"stream_options":{"include_usage":true},"x":{"y":{"a":1}},"store":false}`},
		{` { "user" : "u" , "model":"m" } `, ` {"stream_options":{"include_usage":true},"x":{"y":{"a":1}}, "model":"m" ,"store":false} `},
		{`{"x":{"z":0},"stream_options":{}}`, `{"x":{"y":{"a":1},"z":0},"stream_options":{},"store":false}`},
	} {
		if got, _ := both(t, first, c.body); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.body, got, c.want)
		}
	}

	// a member's own edit holds over the edits below it; Delete and Rename at a place
	own := patch.New(patch.Set(patch.Request, "extra_body", []byte(`{}`)), openaicompat.IncludeThoughts(),
		patch.Delete(patch.Request, "secret").In("metadata"), patch.Rename(patch.Request, "old", "new").In("tools", "*"))
	got, ch = both(t, own, `{"extra_body":{"google":{}},"metadata":{"secret":1,"k":2},"tools":[{"old":1},{"x":2}]}`)
	want = `{"extra_body":{},"metadata":{"k":2},"tools":[{"new":1},{"x":2}]}`
	wantCh = `set extra_body {"google":{}}>{}; delete metadata.secret 1>; rename tools[0].old "old">"new"`
	if got != want || changes(ch) != wantCh {
		t.Errorf("own:\n got %s  %s\nwant %s  %s", got, changes(ch), want, wantCh)
	}

	// nothing to change: no changes, the body as it came
	if got, ch := both(t, thoughts, `{"extra_body":{"google":{"thinking_config":{"include_thoughts":true}}}}`); len(ch) != 0 ||
		got != `{"extra_body":{"google":{"thinking_config":{"include_thoughts":true}}}}` {
		t.Errorf("unchanged: %s %s", got, changes(ch))
	}
}

// EchoReasoning and edits inside the same messages write each where it goes, in one pass; the model is a
// change too.
func TestNestedEditsWithEcho(t *testing.T) {
	p := patch.New(patch.Model("m2"), patch.EchoReasoning(),
		patch.Set(patch.Request, "name", []byte(`"n"`)).In("messages", "*").First(),
		patch.Replace(patch.Request, "content", []byte(`"x"`)).In("messages", "*"))
	got, ch := both(t, p, `{"model":"m","messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b","reasoning":"think"}]}`)
	want := `{"model":"m2","messages":[{"name":"n","role":"user","content":"x"},{"name":"n","reasoning_content":"think","role":"assistant","content":"x","reasoning":"think"}]}`
	wantCh := `model model "m">"m2"; replace messages[0].content "a">"x"; add messages[0].name >"n"; ` +
		`replace messages[1].content "b">"x"; add messages[1].name >"n"; echo_reasoning messages[1].reasoning_content >"think"`
	if got != want || changes(ch) != wantCh {
		t.Errorf("\n got %s  %s\nwant %s  %s", got, changes(ch), want, wantCh)
	}
}

// What only a request body takes is refused on another kind, and a path or name that names nothing.
func TestNestedEditsRefused(t *testing.T) {
	for name, o := range map[string]patch.Option{
		"replace usage":  patch.Replace(patch.Usage, "cost", []byte(`0`)),
		"in usage":       patch.Delete(patch.Usage, "cost").In("x"),
		"first response": patch.Set(patch.Response, "x", []byte(`1`)).First(),
		"delete value":   patch.DeleteValue(patch.Event, "x", []byte(`1`)),
		"empty path":     patch.Delete(patch.Request, "x").In("a", ""),
		"star member":    patch.Delete(patch.Request, "*"),
		"value not json": patch.Replace(patch.Request, "x", []byte(`{`)),
		"replace nil":    patch.Replace(patch.Request, "x", nil),
		"delete nil":     patch.DeleteValue(patch.Request, "x", nil),
		"first delete":   patch.Delete(patch.Request, "x").First(),
		"first replace":  patch.Replace(patch.Request, "x", []byte(`1`)).First(),
		"in model":       patch.Model("m").In("x"),
		"first echo":     patch.EchoReasoning().First(),
	} {
		if patch.New(o).Err() == nil {
			t.Errorf("%s: compiled", name)
		}
	}
}

// A member named "*" is a member, not an array's elements; what a path makes is ordered as what is added
// to an object present; a Replace of an absent member leaves the objects below it to be made; edits of a
// member's object where it holds an array are reported skipped; an error inside names its place.
func TestNestedEditsEdges(t *testing.T) {
	star := patch.New(patch.Set(patch.Request, "x", []byte(`1`)).In("a"), patch.Set(patch.Request, "y", []byte(`1`)).In("a", "*"))
	if got, _ := both(t, star, `{"a":{"*":{}}}`); got != `{"a":{"*":{},"x":1}}` {
		t.Errorf("star member: %s", got)
	}
	order := patch.New(patch.SetIfAbsent(patch.Request, "y", []byte(`1`)).In("a"),
		patch.SetIfAbsent(patch.Request, "x", []byte(`1`)).In("a", "b").First())
	if got, _ := both(t, order, `{}`); got != `{"a":{"b":{"x":1},"y":1}}` {
		t.Errorf("made: %s", got)
	}
	if got, _ := both(t, order, `{"a":{"q":1}}`); got != `{"a":{"b":{"x":1},"q":1,"y":1}}` {
		t.Errorf("present: %s", got)
	}
	notFirst := patch.New(patch.Set(patch.Request, "b", []byte(`1`)).In("a"),
		patch.SetIfAbsent(patch.Request, "x", []byte(`1`)).In("a", "b").First())
	if got, _ := both(t, notFirst, `{"k":1}`); got != `{"k":1,"a":{"b":1}}` {
		t.Errorf("a set member's object first: %s", got)
	}
	replace := patch.New(patch.Replace(patch.Request, "o", []byte(`{}`)), patch.Set(patch.Request, "x", []byte(`1`)).In("o"))
	if got, _ := both(t, replace, `{}`); got != `{"o":{"x":1}}` {
		t.Errorf("replace absent: %s", got)
	}
	echo := patch.New(patch.EchoReasoning(), patch.Set(patch.Request, "x", []byte(`1`)).In("messages"))
	if got, ch := both(t, echo, `{"messages":[{"role":"user","reasoning":"r"}]}`); got != `{"messages":[{"role":"user","reasoning":"r"}]}` ||
		changes(ch) != `skipped messages [{"role":"user","reasoning":"r"}]>` {
		t.Errorf("object edits on an array: %s %s", got, changes(ch))
	}
	bad := patch.New(patch.Set(patch.Request, "x", []byte(`1`)).In("messages", "*"))
	if _, err := bad.Request(chat.Completions, "application/json", []byte(`{"messages":[{"a":1,}]}`)); err == nil ||
		!strings.Contains(err.Error(), "messages[0]") {
		t.Errorf("error inside: %v", err)
	}
}
