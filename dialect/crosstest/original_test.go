package crosstest

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/patch"
)

// Original is every event as it came, whatever the patch and AddUsage made of it: its frames, in order,
// are the stream's bytes (every SSE sample here is canonical), and an event the patch changed is told
// apart from it by Event. Read with the memo of shapes and without, so that a replayed event is checked
// too.
func TestOriginal(t *testing.T) {
	p := patch.New(patch.Model("served"), patch.ID(prefixIDs{}), patch.Set(patch.Response, "x", []byte(`1`)))
	for _, d := range chats(t) {
		raw, err := dialect.Lookup[rawReading](d.name)
		if err != nil {
			continue
		}
		for _, s := range d.chatDialect.streams {
			if s.as != sse {
				continue
			}
			in := streamBytes(t, s)
			for _, opts := range [][]dialect.ReadOption{{dialect.WithPatch(p)}, {dialect.WithPatch(p), apis.FullScan()}} {
				rs := raw.ReadRaw(upstream(in), opts...)
				var orig, out bytes.Buffer
				changed := 0
				for rs.Next() {
					if rs.Facts().FinalUsage {
						if err := rs.AddUsage(patch.Member{Name: "charge", Value: []byte(`"1"`)}); err != nil {
							t.Fatal(err)
						}
					}
					o, e := rs.Original(), rs.Event()
					orig.Write(o.Frame)
					out.Write(e.Frame)
					if o.Name != e.Name {
						t.Errorf("%s %s: original named %q, event %q", d.name, s.file, o.Name, e.Name)
					}
					if !bytes.Equal(o.Data, e.Data) {
						changed++
					}
				}
				if err := rs.Err(); err != nil {
					t.Fatalf("%s %s: %v", d.name, s.file, err)
				}
				if !bytes.Equal(orig.Bytes(), in) {
					t.Errorf("%s %s: the original frames are not the stream:\n%s", d.name, s.file, orig.Bytes())
				}
				if changed == 0 || bytes.Equal(out.Bytes(), in) {
					t.Errorf("%s %s: the patch changed nothing (%d events)", d.name, s.file, changed)
				}
			}
		}
	}
}

// A malformed event forwarded (patched, or unpatched where asked) has its original too: as it came.
func TestOriginalMalformed(t *testing.T) {
	raw, err := dialect.Lookup[rawReading]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	in := "data: not json\n\n" + `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	for _, opts := range [][]dialect.ReadOption{{dialect.WithPatch(patch.New(patch.Model("x"))), dialect.WithForwardMalformed()},
		{dialect.WithPatch(patch.New(patch.Model("x")))}} {
		rs := raw.NewRawStream(bytes.NewReader([]byte(in)), opts...)
		var orig bytes.Buffer
		for rs.Next() {
			orig.Write(rs.Original().Frame)
		}
		if rs.Err() != nil || orig.String() != in {
			t.Errorf("%v: originals %q", rs.Err(), orig.String())
		}
	}
}
