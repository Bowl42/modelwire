package crosstest

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The stream loss cache (wire.ReportLost) keeps what a dialect loses by the parts' loss signatures, which
// hold some values only as whether they are set: a part's text and its reasoning's, a signature, encrypted
// reasoning, ids, a call's arguments (as whether they are JSON), Extra fields other than private markers,
// and each citation's fields. This pins that every chat encoder's loss decisions depend on those values
// being set only: a response and one that differs in one such value lose the same, for every dialect and
// origin, one value at a time, on responses of one part of each kind and of several parts of a kind (texts
// and reasonings that join). An encoder that comes to decide on such a value fails here, rather than
// reading a stale cache entry.
func TestLossDecisionsIgnorePresenceOnlyValues(t *testing.T) {
	base := func(origin string) *neutral.Response {
		x := neutral.Extra{}
		x.Set(origin, "field", json.RawMessage(`"a"`))
		x.Set("other.dialect", "field", json.RawMessage(`1`))
		n := func(v int) *int { return &v }
		cite := neutral.Citation{Type: "url", URL: "https://a.example", Title: "A", CitedText: "a", Start: n(0), End: n(1),
			FileID: "f1", Document: n(0), Raw: json.RawMessage(`{"k":1}`)}
		return &neutral.Response{ID: "r", Model: "m", StopReason: neutral.StopToolCall, Origin: origin, Parts: []neutral.Part{
			{Type: neutral.PartReasoning, Origin: origin, ID: "rs_1", Signature: "s1", Reasoning: &neutral.Reasoning{Text: "think", Encrypted: "e1"}, Extra: x},
			{Type: neutral.PartReasoning, Origin: origin, Reasoning: &neutral.Reasoning{Text: "t"}},
			{Type: neutral.PartText, Origin: origin, ID: "m1", Group: "g1", Text: "Hi.", Citations: []neutral.Citation{cite}, Extra: x},
			{Type: neutral.PartText, Origin: origin, Text: "More."},
			{Type: neutral.PartRefusal, Origin: origin, Text: "No."},
			{Type: neutral.PartRefusal, Origin: origin, Text: "Not this."},
			{Type: neutral.PartToolCall, Origin: origin, ID: "fc1",
				ToolCall: &neutral.ToolCall{ID: "call_1", Name: "get_weather", Arguments: json.RawMessage(`{"city":"Paris"}`)}},
		}}
	}
	// each changes one value, keeping whether it is set; on a copy of base's parts
	extra := func(p *neutral.Part, d, k, v string) {
		x := neutral.Extra{}
		for dd, fs := range p.Extra {
			for kk, vv := range fs {
				x.Set(dd, kk, vv)
			}
		}
		x.Set(d, k, json.RawMessage(v))
		p.Extra = x
	}
	cite := func(r *neutral.Response, f func(c *neutral.Citation)) {
		c := r.Parts[2].Citations[0]
		f(&c)
		r.Parts[2].Citations = []neutral.Citation{c}
	}
	reasoning := func(p *neutral.Part, f func(r *neutral.Reasoning)) {
		c := *p.Reasoning
		f(&c)
		p.Reasoning = &c
	}
	changes := map[string]func(r *neutral.Response, origin string){
		"reasoning text": func(r *neutral.Response, _ string) {
			reasoning(&r.Parts[0], func(x *neutral.Reasoning) { x.Text = "thinking more" })
		},
		"joined reasoning": func(r *neutral.Response, _ string) {
			reasoning(&r.Parts[1], func(x *neutral.Reasoning) { x.Text = "tt" })
		},
		"encrypted": func(r *neutral.Response, _ string) {
			reasoning(&r.Parts[0], func(x *neutral.Reasoning) { x.Encrypted = "enc-22" })
		},
		"signature":      func(r *neutral.Response, _ string) { r.Parts[0].Signature = "sig-22" },
		"reasoning id":   func(r *neutral.Response, _ string) { r.Parts[0].ID = "rs_22" },
		"text":           func(r *neutral.Response, _ string) { r.Parts[2].Text = "Hello there." },
		"joined text":    func(r *neutral.Response, _ string) { r.Parts[3].Text = "And more." },
		"text id":        func(r *neutral.Response, _ string) { r.Parts[2].ID = "msg_22" },
		"group":          func(r *neutral.Response, _ string) { r.Parts[2].Group = "g22" },
		"refusal":        func(r *neutral.Response, _ string) { r.Parts[4].Text = "I cannot." },
		"joined refusal": func(r *neutral.Response, _ string) { r.Parts[5].Text = "Not that either." },
		"call id": func(r *neutral.Response, _ string) {
			c := *r.Parts[6].ToolCall
			c.ID = "call_22"
			r.Parts[6].ToolCall = &c
		},
		"part id of a call": func(r *neutral.Response, _ string) { r.Parts[6].ID = "fc_22" },
		"arguments": func(r *neutral.Response, _ string) {
			c := *r.Parts[6].ToolCall
			c.Arguments = json.RawMessage(`{"city":"Berlin","days":[1,2]}`)
			r.Parts[6].ToolCall = &c
		},
		"own extra value":     func(r *neutral.Response, origin string) { extra(&r.Parts[2], origin, "field", `{"b":[1,2]}`) },
		"foreign extra value": func(r *neutral.Response, _ string) { extra(&r.Parts[2], "other.dialect", "field", `"two"`) },
		"citation url": func(r *neutral.Response, _ string) {
			cite(r, func(c *neutral.Citation) { c.URL = "https://b.example/x" })
		},
		"citation title": func(r *neutral.Response, _ string) { cite(r, func(c *neutral.Citation) { c.Title = "Bee" }) },
		"citation text":  func(r *neutral.Response, _ string) { cite(r, func(c *neutral.Citation) { c.CitedText = "bb" }) },
		"citation span": func(r *neutral.Response, _ string) {
			n, m := 5, 9
			cite(r, func(c *neutral.Citation) { c.Start, c.End = &n, &m })
		},
		"citation file":     func(r *neutral.Response, _ string) { cite(r, func(c *neutral.Citation) { c.FileID = "f22" }) },
		"citation document": func(r *neutral.Response, _ string) { n := 3; cite(r, func(c *neutral.Citation) { c.Document = &n }) },
		"citation raw": func(r *neutral.Response, _ string) {
			cite(r, func(c *neutral.Citation) { c.Raw = json.RawMessage(`{"k":2,"j":3}`) })
		},
	}
	losses := func(c chat, r *neutral.Response) string {
		d := &wire.Diagnosis{}
		if _, err := c.c.EncodeResponse(r, wire.ResponseOptions{Model: model(t, c.model, c.name), Diag: d}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var ls []string
		for _, is := range d.Issues {
			ls = append(ls, is.Code+" "+is.Path)
		}
		sort.Strings(ls)
		return strings.Join(ls, "\n")
	}
	names := make([]string, 0, len(changes))
	for n := range changes {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, c := range chats(t) {
		for _, origin := range []string{"", c.name, "anthropic.messages", "openai.responses"} {
			want := losses(c, base(origin))
			for _, name := range names {
				r := base(origin)
				changes[name](r, origin)
				if got := losses(c, r); got != want {
					t.Errorf("%s from %q: the losses depend on the %s, which the loss signature holds only as set:\n%s\n--\n%s",
						c.name, origin, name, want, got)
				}
			}
		}
	}
}
