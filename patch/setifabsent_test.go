package patch_test

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/patch"
)

// SetIfAbsent adds a member where the object lacks it and leaves one present as it came (null too), in a
// request body (in memory and read through a ReaderAt alike), a response body and a stream's events.
func TestSetIfAbsent(t *testing.T) {
	p := patch.New(
		patch.SetIfAbsent(patch.Request, "stream_options", []byte(`{"include_usage":true}`)),
		patch.SetIfAbsent(patch.Request, "extra_body", []byte(`{"x":1}`)),
	)
	for _, c := range []struct{ name, body, want string }{
		{"both absent", `{"model":"m","stream":true}`, `{"model":"m","stream":true,"stream_options":{"include_usage":true},"extra_body":{"x":1}}`},
		{"one present", `{"model":"m","stream_options":{"include_usage":false}}`, `{"model":"m","stream_options":{"include_usage":false},"extra_body":{"x":1}}`},
		{"both present, one null", `{"extra_body":null,"model":"m","stream_options":{}}`, `{"extra_body":null,"model":"m","stream_options":{}}`},
		{"an empty body", `{}`, `{"stream_options":{"include_usage":true},"extra_body":{"x":1}}`},
	} {
		sp, err := p.Request(chat.Completions, "application/json", []byte(c.body))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := sp.AppendTo(nil)
		at, err := p.RequestAt(chat.Completions, "application/json", strings.NewReader(c.body), int64(len(c.body)))
		if err != nil {
			t.Fatal(err)
		}
		gotAt, _ := at.AppendTo(nil)
		if string(got) != c.want || string(gotAt) != c.want {
			t.Errorf("%s:\n got %s\n  at %s\nwant %s", c.name, got, gotAt, c.want)
		}
	}

	// the later of a Set and a SetIfAbsent of one member holds
	body := []byte(`{"model":"m","user":"u"}`)
	for _, c := range []struct {
		opts []patch.Option
		want string
	}{
		{[]patch.Option{patch.Set(patch.Request, "user", []byte(`"x"`)), patch.SetIfAbsent(patch.Request, "user", []byte(`"y"`))}, `{"model":"m","user":"u"}`},
		{[]patch.Option{patch.SetIfAbsent(patch.Request, "user", []byte(`"y"`)), patch.Set(patch.Request, "user", []byte(`"x"`))}, `{"model":"m","user":"x"}`},
	} {
		sp, err := patch.New(c.opts...).Request(chat.Completions, "application/json", body)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := sp.AppendTo(nil); string(got) != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}

	// a response body, and the events of a stream: the usage object's members
	charge := patch.New(patch.SetIfAbsent(patch.Usage, "cost", []byte(`0`)))
	resp := []byte(`{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4,"cost":0.1}}`)
	got, err := charge.Body(chat.Completions, nil, resp)
	if err != nil || string(got) != string(resp) {
		t.Errorf("a present cost: %s %v", got, err)
	}
	noCost := []byte(strings.Replace(string(resp), `,"cost":0.1`, "", 1))
	got, err = charge.Body(chat.Completions, nil, noCost)
	if err != nil || !strings.Contains(string(got), `"total_tokens":4,"cost":0}`) {
		t.Errorf("an absent cost: %s %v", got, err)
	}
	stream := "data: " + `{"id":"c1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}` + "\n\n" +
		"data: " + `{"id":"c1","object":"chat.completion.chunk","model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4,"cost":0.1}}` + "\n\n" +
		"data: [DONE]\n\n"
	raw := chat.Completions.NewRawStream(strings.NewReader(stream), dialect.WithPatch(charge))
	var out strings.Builder
	rw := chat.Completions.NewRawWriter(&out)
	for raw.Next() {
		if err := rw.Write(raw.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil || out.String() != stream {
		t.Errorf("a stream whose usage has its cost: %v\n%s", err, out.String())
	}
}

// A member present keeps its value and is walked as any other: the patch's other edits inside it, the
// model, ids and Standard hold all the same.
func TestSetIfAbsentKeepsEditing(t *testing.T) {
	resp := `{"id":"c1","object":"chat.completion","model":"up","x_extra":1,"choices":[{"index":0,"message":{"role":"assistant","content":"Hi","x":1},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
	for _, c := range []struct {
		name string
		opts []patch.Option
		has  []string
		not  []string
	}{
		{"an edit inside it", []patch.Option{patch.Set(patch.Usage, "cost", []byte(`1`)), patch.SetIfAbsent(patch.Response, "usage", []byte(`{}`))},
			[]string{`"total_tokens":4,"cost":1}`}, nil},
		{"a delete below it", []patch.Option{patch.Delete(patch.Message, "x"), patch.SetIfAbsent(patch.Response, "choices", []byte(`[]`))},
			[]string{`"content":"Hi"}`}, []string{`"x":1`}},
		{"the model", []patch.Option{patch.Model("mine"), patch.SetIfAbsent(patch.Response, "model", []byte(`"other"`))},
			[]string{`"model":"mine"`}, []string{`"other"`, `"up"`}},
		{"the ids", []patch.Option{patch.ID(prefixed{}), patch.SetIfAbsent(patch.Response, "id", []byte(`"none"`))},
			[]string{`"id":"p-c1"`}, []string{`"none"`}},
		{"Standard keeps it", []patch.Option{patch.Standard(), patch.SetIfAbsent(patch.Response, "x_extra", []byte(`2`))},
			[]string{`"x_extra":1`}, []string{`"x_extra":2`, `"x":1`}},
		{"a key written with an escape", []patch.Option{patch.SetIfAbsent(patch.Usage, "total_tokens", []byte(`0`))},
			[]string{`"total_\u0074okens":4}`}, []string{`"total_tokens":0`}},
	} {
		body := resp
		if c.name == "a key written with an escape" {
			body = strings.Replace(resp, `"total_tokens":4`, `"total_\u0074okens":4`, 1)
		}
		got, err := patch.New(c.opts...).Body(chat.Completions, nil, []byte(body))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for _, h := range c.has {
			if !strings.Contains(string(got), h) {
				t.Errorf("%s: no %s in %s", c.name, h, got)
			}
		}
		for _, n := range c.not {
			if strings.Contains(string(got), n) {
				t.Errorf("%s: %s in %s", c.name, n, got)
			}
		}
	}

	// a request body's model: replaced where SetIfAbsent names it too, in memory and read through a ReaderAt
	p := patch.New(patch.Model("mine"), patch.SetIfAbsent(patch.Request, "model", []byte(`"other"`)))
	body := `{"model":"up","messages":[]}`
	sp, err := p.Request(chat.Completions, "application/json", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	at, err := p.RequestAt(chat.Completions, "application/json", strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := sp.AppendTo(nil)
	gotAt, _ := at.AppendTo(nil)
	if want := `{"model":"mine","messages":[]}`; string(got) != want || string(gotAt) != want {
		t.Errorf("request model: %s, at %s", got, gotAt)
	}
}

// In a stream: added to a usage that lacks it, kept in one that has it, among events of one shape, and
// the members added to the final usage (AddUsage) win over both.
func TestSetIfAbsentStream(t *testing.T) {
	chunk := func(text string) string {
		return "data: " + `{"id":"c1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"` + text + `"},"finish_reason":null}]}` + "\n\n"
	}
	usage := func(cost string) string {
		return "data: " + `{"id":"c1","object":"chat.completion.chunk","model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4` + cost + `}}` + "\n\n"
	}
	p := patch.New(patch.SetIfAbsent(patch.Usage, "cost", []byte(`0`)))
	for _, c := range []struct {
		name, cost, add, want string
	}{
		{"absent", "", "", `"total_tokens":4,"cost":0}`},
		{"present", `,"cost":0.1`, "", `"total_tokens":4,"cost":0.1}`},
		{"absent, AddUsage", "", "7", `"total_tokens":4,"cost":7}`},
		{"present, AddUsage", `,"cost":0.1`, "7", `"total_tokens":4,"cost":7}`},
	} {
		var in strings.Builder
		for _, s := range []string{"a", "b", "c", "d", "e"} {
			in.WriteString(chunk(s))
		}
		in.WriteString(usage(c.cost) + "data: [DONE]\n\n")
		raw := chat.Completions.NewRawStream(strings.NewReader(in.String()), dialect.WithPatch(p))
		var out strings.Builder
		rw := chat.Completions.NewRawWriter(&out)
		for raw.Next() {
			if c.add != "" && raw.Facts().FinalUsage {
				if err := raw.AddUsage(patch.Member{Name: "cost", Value: []byte(c.add)}); err != nil {
					t.Fatal(err)
				}
			}
			if err := rw.Write(raw.Event()); err != nil {
				t.Fatal(err)
			}
		}
		if err := raw.Err(); err != nil || !strings.Contains(out.String(), c.want) || strings.Count(out.String(), `"cost"`) != 1 {
			t.Errorf("%s: %v\n%s", c.name, err, out.String())
		}
	}
}

type prefixed struct{}

func (prefixed) Map(dst, id []byte) []byte { return append(append(dst, "p-"...), id...) }
