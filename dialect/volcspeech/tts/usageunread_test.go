package tts

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// withUsage is the chunked answer ending with usage as its end object's.
func withUsage(usage string) string {
	return chunked[:strings.LastIndex(chunked, docEnd)] + `{"code":20000000,"message":"ok","data":null,"usage":` + usage + "}\n"
}

// Only text_words is read as a count: other members never make the usage unreadable; a text_words that
// is no count is left out and named in Unread, the same through every path, and written back as it came.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, usage, units string
		unread             []string
	}{
		{"unknown members", `{"text_words":10,"foo":"bar","x":{"a":"b"}}`, "10", nil},
		{"string", `{"text_words":"800","foo":"bar"}`, "", []string{`"800"`}},
		{"fraction", `{"text_words":1.5}`, "", []string{`1.5`}},
		{"negative", `{"text_words":-3,"x":{}}`, "", []string{`-3`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			check := func(path string, u *neutral.Usage) {
				t.Helper()
				if u == nil {
					t.Fatalf("%s: no usage", path)
				}
				n, has := u.Units["text_in_characters"]
				if string(n) != c.units || has != (c.units != "") {
					t.Errorf("%s: units %v", path, u.Units)
				}
				var got []string
				for _, x := range u.Unread {
					if x.Name != "text_words" {
						t.Errorf("%s: unread %s", path, x.Name)
					}
					got = append(got, string(x.Value))
				}
				if !reflect.DeepEqual(got, c.unread) {
					t.Errorf("%s: unread %v, want %v", path, got, c.unread)
				}
			}
			body := withUsage(c.usage)
			rep, err := TTS.DecodeUsage([]byte(c.usage))
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeUsage", &rep.Usage)
			r, err := TTS.DecodeResponse(http.Header{}, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeResponse", r.Usage)
			es, err := events(t, "", body, nil)
			if err != nil {
				t.Fatal(err)
			}
			check("ReadStream", es[len(es)-1].Usage)
			rr, err := TTS.ScanResponse([]byte(body))
			if err != nil || rr.UsageErr() != nil || (rr.UsageCountErr() != nil) != (c.unread != nil) {
				t.Fatal(err, rr.UsageErr(), rr.UsageCountErr())
			}
			u := rr.Usage()
			check("ScanBody", &u)
			want := neutral.UsageReported
			if c.unread != nil {
				want = neutral.UsagePartial
			}
			if rr.UsageStatus() != want {
				t.Errorf("ScanBody: status %v", rr.UsageStatus())
			}
			s := TTS.ReadRaw(response("", body))
			for s.Next() {
			}
			if s.Err() != nil || s.UsageErr() != nil || s.UsageStatus() != want {
				t.Fatal(s.Err(), s.UsageErr(), s.UsageStatus())
			}
			u = s.Usage()
			check("ScanEvent", &u)
			s.Close()
			out, _, err := TTS.EncodeResponse(http.Header{}, r)
			if err != nil {
				t.Fatal(err)
			}
			if c.unread != nil && !strings.Contains(string(out), `"text_words":`+c.unread[0]) {
				t.Errorf("encoded %s", out)
			}
		})
	}
}

// A usage member that is no object cannot be read at all.
func TestUsageNotObject(t *testing.T) {
	for _, usage := range []string{`"x"`, `[1]`} {
		body := withUsage(usage)
		if _, err := TTS.DecodeResponse(http.Header{}, []byte(body)); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if _, err := events(t, "", body, nil); err == nil {
			t.Errorf("%s: streamed", usage)
		}
		rr, err := TTS.ScanResponse([]byte(body))
		if err != nil || rr.UsageErr() == nil || rr.UsageStatus() != neutral.UsageUnreadable {
			t.Errorf("%s: %v %v", usage, err, rr.UsageStatus())
		}
		s := TTS.ReadRaw(response("", body))
		for s.Next() {
		}
		if s.UsageErr() == nil || s.UsageStatus() != neutral.UsageUnreadable {
			t.Errorf("%s: raw stream %v", usage, s.UsageStatus())
		}
		s.Close()
	}
}

func BenchmarkReadUsage(b *testing.B) {
	raw := []byte(`{"text_words":4}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := readUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// An unread text_words stands for the billed characters (Units["text_in_characters"]); written for a
// usage that holds it, it is as it came, and for a usage of another dialect that names it unread it is
// left out, never 0.
func TestUsageUnreadCount(t *testing.T) {
	u, err := readUsage([]byte(`{"text_words":"10"}`))
	if err != nil {
		t.Fatal(err)
	}
	c := neutral.CountIn(neutral.UsageUnits, "text_in_characters")
	if len(u.Unread) != 1 || u.Unread[0].Count != c || !u.Unstated(c) {
		t.Fatalf("%+v", u.Unread)
	}
	if got := string(appendUsage(nil, u)); got != `{"text_words":"10"}` {
		t.Errorf("own: %s", got)
	}
	foreign := &neutral.Usage{}
	foreign.AddUnread("usage.characters", []byte(`"x"`), c)
	if got := string(appendUsage(nil, foreign)); got != `{}` {
		t.Errorf("foreign: %s", got)
	}
}
