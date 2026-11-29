package jsonasm

import (
	"encoding/json"
	"errors"
	"testing"
)

func write(t *testing.T, tr *Tree) string {
	t.Helper()
	b, err := tr.AppendTo(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(b) {
		t.Fatalf("not JSON: %s", b)
	}
	return string(b)
}

func k(s string) []byte { return []byte(s) }

// Set takes a member's first value whatever it is, and later ones where they say more: not null, not an
// empty string over a value, not the same bytes again.
func TestSet(t *testing.T) {
	tr := New()
	tr.Set(Root, k("a"), k(`null`))
	tr.Set(Root, k("b"), k(`"x"`))
	tr.Set(Root, k("c"), k(`""`))
	tr.Set(Root, k("a"), k(`""`)) // an empty string over null
	tr.Set(Root, k("b"), k(`null`))
	tr.Set(Root, k("b"), k(`""`))
	tr.Set(Root, k("c"), k(`{"y": 1}`))
	tr.Put(Root, k("d"), k(`1`))
	tr.Put(Root, k("d"), k(`null`))
	if got, want := write(t, tr), `{"a":"","b":"x","c":{"y": 1},"d":null}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Text is joined as it was written, escapes and all; a member that held a string starts with it.
func TestAppendText(t *testing.T) {
	tr := New()
	tr.Set(Root, k("s"), k(`"start "`))
	tr.Set(Root, k("n"), k(`null`))
	tr.AppendText(Root, k("s"), k(`"a\"b"`))
	tr.Set(Root, k("x"), k(`1`)) // between two pieces of the same string
	tr.AppendText(Root, k("s"), k(`"\ud83d"`))
	tr.AppendText(Root, k("s"), k(`"\udc4b"`))
	tr.AppendText(Root, k("n"), k(`null`))
	tr.AppendText(Root, k("t"), k(`""`))
	if got, want := write(t, tr), `{"s":"start a\"b\ud83d\udc4b","n":null,"x":1,"t":""}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// JSON text carried in strings is written unescaped, a surrogate pair split across two pieces whole; a
// member written as a value stays so while no text comes; text that is not JSON is an error.
func TestAppendJSON(t *testing.T) {
	tr := New()
	tr.Set(Root, k("in"), k(`{}`))
	tr.Set(Root, k("empty"), k(`{}`))
	tr.AppendJSON(Root, k("in"), k(`"{\"s\": \"\\n\ud83d"`))
	tr.AppendJSON(Root, k("in"), k(`"\udc4b \u00e9\\t\/\""`))
	tr.AppendJSON(Root, k("in"), k(`"}"`))
	tr.AppendJSON(Root, k("empty"), k(`""`))
	if got, want := write(t, tr), "{\"in\":{\"s\": \"\\n\U0001F44B \u00e9\\t/\"},\"empty\":{}}"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	// escaped white space between the values, unescaped
	ws := New()
	ws.AppendJSON(Root, k("in"), k(`"{\n\t\"a\":\r\n 1}"`))
	if got, want := write(t, ws), "{\"in\":{\n\t\"a\":\r\n 1}}"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	bad := New()
	bad.AppendJSON(Root, k("in"), k(`"{\"s\":"`))
	if _, err := bad.AppendTo(nil); !errors.Is(err, ErrJSONText) {
		t.Errorf("cut JSON text: %v", err)
	}
}

// base64 pieces are joined as they are where they can be, and re-encoded as one where a piece is padded.
func TestAppendBase64(t *testing.T) {
	tr := New()
	tr.AppendBase64(Root, k("whole"), k(`"UklG"`))
	tr.AppendBase64(Root, k("whole"), k(`"V0FW"`))
	tr.AppendBase64(Root, k("padded"), k(`"UklGRg=="`))
	tr.AppendBase64(Root, k("padded"), k(`"V0FWRQ=="`))
	if got, want := write(t, tr), `{"whole":"UklGV0FW","padded":"UklGRldBVkU="}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Numbered elements are found by their number and written in its order, after the elements written as
// values; an object written as a value is merged into member by member.
func TestElemsAndObjects(t *testing.T) {
	tr := New()
	tr.Set(Root, k("arr"), k(`[{"pre": true}]`))
	arr, err := tr.Array(Root, k("arr"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{2, 0, 1} {
		el, had := tr.Elem(arr, n)
		if had {
			t.Fatalf("element %d found before it was made", n)
		}
		tr.Set(el, k("n"), []byte{byte('0' + n)})
	}
	if el, had := tr.Elem(arr, 0); !had {
		t.Error("element 0 not found")
	} else {
		tr.AppendText(el, k("s"), k(`"x"`))
	}
	tr.Set(Root, k("u"), k(`{"a":1,"b":{"c":2}}`))
	u, err := tr.Object(Root, k("u"))
	if err != nil {
		t.Fatal(err)
	}
	tr.Set(u, k("a"), k(`3`))
	tr.Set(u, k("d"), k(`4`))
	byKey, _ := tr.ElemKey(arr, k(`"id"`))
	tr.Set(byKey, k("k"), k(`true`))
	if again, had := tr.ElemKey(arr, k(`"id"`)); !had || again != byKey {
		t.Error("element by key not found")
	}
	tr.Append(arr, k(`7`))
	want := `{"arr":[{"pre": true},{"n":0,"s":"x"},{"n":1},{"n":2},{"k":true},7],"u":{"a":3,"b":{"c":2},"d":4}}`
	if got := write(t, tr); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// One member however its key is spelled: keys that name the same text with other escapes are the same
// member, written with the spelling that came first, its text joined in order; element keys likewise.
func TestKeySpellings(t *testing.T) {
	tr := New()
	for i, key := range []string{`content`, `\u0063ontent`, `cont\u0065nt`, `content`, `\u0063\u006f\u006e\u0074\u0065\u006e\u0074`} {
		tr.AppendText(Root, k(key), k(`"`+string(rune('A'+i))+`"`))
	}
	tr.Set(Root, k(`na\/me`), k(`"x"`))
	tr.Set(Root, k(`na/me`), k(`"y"`))
	arr, err := tr.Array(Root, k("calls"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := tr.ElemKey(arr, k(`"id\u00e9"`))
	tr.AppendText(a, k("args"), k(`"1"`))
	b, _ := tr.ElemKey(arr, k(`"idé"`))
	tr.AppendText(b, k(`\u0061rgs`), k(`"2"`))
	if got, want := write(t, tr), `{"content":"ABCDE","na\/me":"y","calls":[{"args":"12"}]}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Move takes a member, with what it holds and what is appended to it after, from one object to the end
// of another; the object it leaves keeps its other members in order.
func TestMove(t *testing.T) {
	tr := New()
	tr.Set(Root, k("a"), k(`1`))
	tr.AppendText(Root, k("text"), k(`"x"`))
	tr.Set(Root, k("b"), k(`2`))
	in, err := tr.Object(Root, k("in"))
	if err != nil {
		t.Fatal(err)
	}
	tr.Set(in, k("c"), k(`3`))
	tr.Move(Root, k("text"), in)
	tr.AppendText(in, k("text"), k(`"y"`))
	tr.Move(Root, k("none"), in)
	if got, want := write(t, tr), `{"a":1,"b":2,"in":{"c":3,"text":"xy"}}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	// the last member, and the only one
	tr = New()
	o, _ := tr.Object(Root, k("o"))
	tr.Set(o, k("only"), k(`true`))
	tr.Move(o, k("only"), Root)
	tr.Set(o, k("then"), k(`1`))
	if got, want := write(t, tr), `{"o":{"then":1},"only":true}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
