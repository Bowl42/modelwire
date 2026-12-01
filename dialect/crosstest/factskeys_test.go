package crosstest

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
)

// keysOfData is what Facts.Escaped and UsageKey say of an event's data, read by the definition: a
// backslash anywhere; without one, "usage", white space or none, and a colon.
func keysOfData(d []byte) (escaped, usage bool) {
	if bytes.IndexByte(d, '\\') >= 0 {
		return true, false
	}
	for i := 0; ; {
		k := bytes.Index(d[i:], []byte(`"usage"`))
		if k < 0 {
			return false, false
		}
		j := i + k + len(`"usage"`)
		for j < len(d) && (d[j] == ' ' || d[j] == '\t' || d[j] == '\n' || d[j] == '\r') {
			j++
		}
		if j < len(d) && d[j] == ':' {
			return false, true
		}
		i += k + 1
	}
}

// Every event's Escaped and UsageKey (WithKeyFacts) are those of its data as it came, scanned in full or matched to a
// shape remembered (the text and noise of events of one shape differ, with escapes and without; a usage
// named in text, escaped; a usage of null), for every dialect's streams made long enough to be matched.
func TestFactsKeys(t *testing.T) {
	type stream struct {
		name, dialect string
		data          []byte
	}
	var streams []stream
	for _, d := range chats(t) {
		p, ok := d.c.(wire.Patcher)
		if !ok {
			continue
		}
		for _, s := range d.chatDialect.streams {
			streams = append(streams, stream{d.name + "/" + s.file, d.name, lengthen(t, p, streamBytes(t, s), 40)})
		}
	}
	for _, d := range deltaStreams {
		streams = append(streams, stream{d.name, d.dialect, deltaStream(d.name, 40)})
	}
	for _, name := range []string{"openai.chat_completions", "anthropic.messages"} {
		streams = append(streams, stream{"short/" + name, name, shortStream(name)})
	}
	// text that changes between escaped and not, and names usage in it
	var chat, anth strings.Builder
	texts := []string{"plain", `a \"usage\":1`, `line\nbreak`, "usage", `\\`, "more"}
	for i := range 40 {
		x := texts[i%len(texts)]
		fmt.Fprintf(&chat, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"%s"},"finish_reason":null}],"usage":null}`+"\n\n", x)
		fmt.Fprintf(&anth, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"%s\"}}\n\n", x)
	}
	chat.WriteString("data: [DONE]\n\n")
	streams = append(streams, stream{"escapes/chat", "openai.chat_completions", []byte(chat.String())},
		stream{"escapes/anthropic", "anthropic.messages", []byte("event: message_start\ndata: " + `{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"c","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n" + anth.String())})
	for _, s := range streams {
		a := chatAPI(t, s.dialect)
		p, err := wire.CodecOf[wire.Patcher](s.dialect)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := a.NewEventScanner(dialect.WithPatch(benchPatch), dialect.WithKeyFacts())
		if err != nil {
			t.Fatal(err)
		}
		known := 0
		for i, ev := range rawEventsOf(t, p, s.data) {
			data := bytes.Clone(ev.Data)
			if _, err := sc.Scan(dialect.RawEvent(ev)); err != nil {
				t.Fatalf("%s %d: %v", s.name, i, err)
			}
			f := sc.Facts()
			if !f.KeysKnown {
				if !ev.Comment && !f.Malformed && f.MediaEncoding != "raw" {
					t.Errorf("%s %d: keys not known: %s", s.name, i, data)
				}
				continue
			}
			known++
			esc, usage := keysOfData(data)
			if f.Escaped != esc || f.UsageKey != usage {
				t.Errorf("%s %d: escaped %v usage %v, want %v %v: %s", s.name, i, f.Escaped, f.UsageKey, esc, usage, data)
			}
		}
		sc.Release()
		if known == 0 {
			t.Errorf("%s: no event known", s.name)
		}
		// not asked for, they are not read
		plain, _ := a.NewEventScanner(dialect.WithPatch(benchPatch))
		for _, ev := range rawEventsOf(t, p, s.data) {
			if _, err := plain.Scan(dialect.RawEvent(ev)); err != nil {
				t.Fatal(err)
			}
			if f := plain.Facts(); f.KeysKnown || f.Escaped || f.UsageKey {
				t.Fatalf("%s: keys read unasked", s.name)
			}
		}
		plain.Release()
	}
}

// The cases a caller relies on, each pinned: text with a newline or a quote escaped in an event taken for
// a shape remembered; a key named usage written with an escape (escaped, so no usage key read); usage
// deep in the event; a value that is "usage" (no key); a malformed event (not known).
func TestFactsKeysCases(t *testing.T) {
	a := chatAPI(t, "openai.chat_completions")
	chunk := func(content string) string {
		return `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"` + content + `"},"finish_reason":null}]}` + "\n\n"
	}
	var b strings.Builder
	type want struct{ known, escaped, usage bool }
	var wants []want
	add := func(frame string, w want) { b.WriteString(frame); wants = append(wants, w) }
	for i := range 12 { // past memoStart: the later ones are taken for the shape
		add(chunk(fmt.Sprint("plain ", i)), want{true, false, false})
	}
	add(chunk(`line\nbreak`), want{true, true, false})
	add(chunk(`say \"hi\"`), want{true, true, false})
	add(chunk(`a \"usage\":1`), want{true, true, false})
	add(chunk("plain again"), want{true, false, false})
	add(`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"\u0075sage":{"prompt_tokens":1}}`+"\n\n", want{true, true, false})
	add(`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"},"x":{"y":{"usage" : 2}}}]},"finish_reason":null}]}`+"\n\n", want{true, false, true})
	add(`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","type":"usage","choices":[]}`+"\n\n", want{true, false, false})
	add("data: {not json at all\n\n", want{false, false, false})
	add("data: [DONE]\n\n", want{true, false, false})
	p, err := wire.CodecOf[wire.Patcher]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	evs := rawEventsOf(t, p, []byte(b.String()))
	if len(evs) != len(wants) {
		t.Fatalf("%d events, want %d", len(evs), len(wants))
	}
	// taken for the shape remembered, and scanned in full: the same
	for mode, opts := range map[string][]dialect.ReadOption{"memo": nil, "full scan": {apis.FullScan()}} {
		sc, err := a.NewEventScanner(append(opts, dialect.WithPatch(benchPatch), dialect.WithKeyFacts(), dialect.WithForwardMalformed())...)
		if err != nil {
			t.Fatal(err)
		}
		for i, ev := range rawEventsOf(t, p, []byte(b.String())) {
			data := bytes.Clone(ev.Data)
			_, err := sc.Scan(dialect.RawEvent(ev))
			f := sc.Facts()
			if err != nil && !f.Malformed {
				t.Fatalf("%s %d: %v", mode, i, err)
			}
			got := want{f.KeysKnown, f.Escaped, f.UsageKey}
			if got != wants[i] {
				t.Errorf("%s %d: %+v, want %+v: %s", mode, i, got, wants[i], data)
			}
		}
		sc.Release()
	}
}
