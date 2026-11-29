package crosstest

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// keepalives are the heartbeats an upstream of each dialect sends, in its own form: a server-sent-event
// comment line (a reseller's processing notice) on every SSE stream, and the dialect's own heartbeat
// event where it has one (Anthropic's ping, a Responses empty delta of an item never announced); for the
// streams read from InvokeModel chunks, the chunk lines. Converse's AWS event stream has no heartbeat.
var keepalives = map[string][]string{
	"anthropic.messages":      {": keepalive\n\n", "event: ping\ndata: {\"type\": \"ping\"}\n\n"},
	"openai.chat_completions": {": OPENROUTER PROCESSING\n\n"},
	"openai.completions":      {": keepalive\n\n"},
	"openai.responses": {": keepalive\n\n", "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"keepalive_1","output_index":9,"content_index":0,"delta":""}` + "\n\n",
		"event: response.reasoning_text.delta\n" +
			`data: {"type":"response.reasoning_text.delta","item_id":"keepalive_2","output_index":0,"content_index":0,"delta":""}` + "\n\n"},
	"google.generate_content":         {": keepalive\n\n"},
	"google.interactions":             {": keepalive\n\n"},
	"minimax.chatcompletion_v2":       {": keepalive\n\n"},
	"dashscope.text_generation":       {": keepalive\n\n"},
	"dashscope.multimodal_generation": {": keepalive\n\n"},
	"bedrock.anthropic_messages":      {`{"type":"ping"}`},
}

// Every dialect's keepalives are heartbeats: yielded as neutral.EventHeartbeat by its decoder, through
// ReadStream, and marked Facts.Heartbeat by its passthrough; the Accumulator builds the same response
// with them as without.
func TestKeepalives(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range chatDialects {
		beats, ok := keepalives[d.name]
		if !ok || len(d.streams) == 0 {
			continue
		}
		seen[d.name] = true
		t.Run(d.name, func(t *testing.T) {
			a := chatAPI(t, d.name)
			s := d.streams[0]
			plain := streamBytes(t, s)
			with := withKeepalives(t, s, beats)
			base, err := readEvents(a, plain)
			if err != nil {
				t.Fatal(err)
			}
			got, err := readEvents(a, with)
			if err != nil {
				t.Fatal(err)
			}
			// the sample's own heartbeats, and the ones added
			had, n := 0, 0
			for _, e := range base {
				if e.Type == neutral.EventHeartbeat {
					had++
				}
			}
			var rest []neutral.Event
			for _, e := range got {
				if e.Type == neutral.EventHeartbeat {
					n++
					continue
				}
				rest = append(rest, e)
			}
			if n != had+2*len(beats) {
				t.Errorf("decoded: %d heartbeats, want %d", n, had+2*len(beats))
			}
			if !sameEvents(base, rest) || !sameEvents(base, got) {
				t.Errorf("decoded: the heartbeats changed the answer")
			}
			raw := a.ReadRaw(upstream(with))
			defer raw.Close()
			n = 0
			for raw.Next() {
				if f := raw.Facts(); f.Heartbeat {
					n++
					if f.Content || f.Usage || f.Terminal {
						t.Errorf("forwarded: a heartbeat with facts %+v", f)
					}
				}
			}
			if err := raw.Err(); err != nil {
				t.Fatal(err)
			}
			if n != had+2*len(beats) {
				t.Errorf("forwarded: %d heartbeats, want %d", n, had+2*len(beats))
			}
		})
	}
	for name := range keepalives {
		if !seen[name] {
			t.Errorf("%s: no stream sample", name)
		}
	}
}

// withKeepalives is a stream sample with the keepalives after its first event and before its last.
func withKeepalives(t *testing.T, s streamSample, beats []string) []byte {
	t.Helper()
	if s.as != sse {
		b := read(t, s.file)
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		var out []string
		out = append(out, lines[0])
		out = append(out, beats...)
		out = append(out, lines[1:len(lines)-1]...)
		out = append(out, beats...)
		out = append(out, lines[len(lines)-1])
		return streamBytes(t, streamSample{writeTemp(t, strings.Join(out, "\n")+"\n"), s.as})
	}
	b := streamBytes(t, s)
	sep := []byte("\n\n")
	if bytes.Contains(b, []byte("\r\n\r\n")) {
		sep = []byte("\r\n\r\n")
	}
	first := bytes.Index(b, sep) + len(sep)
	last := bytes.LastIndex(bytes.TrimRight(b, "\r\n"), sep) + len(sep)
	if first < len(sep) || last <= first {
		t.Fatalf("%s: too few events", s.file)
	}
	all := strings.Join(beats, "")
	var out []byte
	out = append(out, b[:first]...)
	out = append(out, all...)
	out = append(out, b[first:last]...)
	out = append(out, all...)
	return append(out, b[last:]...)
}

func writeTemp(t *testing.T, s string) string {
	t.Helper()
	p := t.TempDir() + "/stream.jsonl"
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// readEvents reads a stream through ReadStream.
func readEvents(a *dialect.Chat, stream []byte) ([]neutral.Event, error) {
	s := a.ReadStream(upstream(stream))
	defer s.Close()
	var out []neutral.Event
	for s.Next() {
		out = append(out, s.Event())
	}
	return out, s.Err()
}

// A Chat Completions stream read through ReadStream ends with Err nil at [DONE], whose wire event the end
// event is made from; input that ends before the stream is done (no [DONE], no finish_reason) makes Err
// wrap ErrTruncated and io.ErrUnexpectedEOF. Input that ends after a finish_reason, without [DONE], ends
// cleanly (compatible APIs that send no [DONE]), with an end event made at the end of input: no wire
// event (Raw) is [DONE].
func TestChatTerminator(t *testing.T) {
	a := chatAPI(t, "openai.chat_completions")
	full := read(t, td("openai/chat", "stream.sse"))
	read := func(b []byte) (endRaw []byte, ended bool, err error) {
		s := a.ReadStream(upstream(b))
		defer s.Close()
		for s.Next() {
			if s.Event().Type == neutral.EventEnd {
				ended, endRaw = true, bytes.Clone(s.Raw().Data)
			}
		}
		return endRaw, ended, s.Err()
	}
	if raw, ended, err := read(full); err != nil || !ended || string(raw) != "[DONE]" {
		t.Errorf("a stream with [DONE]: end %v (raw %q), err %v", ended, raw, err)
	}
	finish := bytes.Index(full, []byte(`"finish_reason":"`))
	cuts := map[string][]byte{
		"between events":  full[:bytes.LastIndex(full[:finish], []byte("\n\n"))+2],
		"inside an event": full[:finish],
	}
	for name, b := range cuts {
		_, ended, err := read(b)
		if ended || !errors.Is(err, dialect.ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("cut %s: end %v, err %v", name, ended, err)
		}
	}
	noDone := bytes.TrimSuffix(full, []byte("data: [DONE]\n\n"))
	if len(noDone) == len(full) {
		t.Fatal("the sample does not end with [DONE]")
	}
	if raw, ended, err := read(noDone); err != nil || !ended || raw != nil {
		t.Errorf("a stream ended after its finish_reason: end %v (raw %q), err %v", ended, raw, err)
	}
}
