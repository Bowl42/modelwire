package bedrock

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/eventstream"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// A Claude stream from InvokeModelWithResponseStream forwarded to a caller of the Messages API: each
// chunk's event patched and written as the Messages API's server-sent event, the usage read on the way,
// and an exception message the error it reports.
func TestMessagesEventForwarding(t *testing.T) {
	frames := invokeFrames(t, "testdata/invoke_stream.jsonl")
	p := patch.New(patch.Model("claude-x"), patch.Delete(patch.Event, metricsField))

	var w bytes.Buffer
	raw := AnthropicMessages.NewRawStream(bytes.NewReader(bytes.Join(frames, nil)), dialect.WithPatch(p))
	rw := anthropic.Messages.NewRawWriter(&w)
	var final bool
	for raw.Next() {
		if raw.Facts().Error != nil {
			t.Fatalf("error %+v", raw.Facts().Error)
		}
		final = final || raw.Facts().FinalUsage
		ev, ok := MessagesEvent(raw.Event())
		if !ok {
			t.Fatalf("event %q is no Messages event", raw.Event().Name)
		}
		if err := rw.Write(&ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	if u := raw.Usage(); u.InputTokens != 25 || u.OutputTokens != 15 || !final {
		t.Errorf("usage %+v, final %v", u, final)
	}
	got := w.String()
	for _, want := range []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_bdrk_01XFDUDYJgAACzvnptvVoYEL\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-x\",",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, metricsField) {
		t.Errorf("metrics kept:\n%s", got)
	}

	// an exception after the first events: the error it reports, no Messages event
	withExc := append(bytes.Join(frames[:3], nil), exception(t, "modelStreamErrorException", "The model stream failed")...)
	raw = AnthropicMessages.NewRawStream(bytes.NewReader(withExc), dialect.WithPatch(p))
	var e *neutral.Error
	for raw.Next() {
		if f := raw.Facts(); f.Error != nil {
			e = f.Error
			if _, ok := MessagesEvent(raw.Event()); ok {
				t.Error("an exception taken as a Messages event")
			}
		}
	}
	if e == nil || e.Kind != neutral.ErrServer || e.Type != "ModelStreamErrorException" || e.Message != "The model stream failed" {
		t.Errorf("exception %+v", e)
	}
	var re *neutral.Error
	if err := raw.Err(); !errors.As(err, &re) || re.Type != "ModelStreamErrorException" {
		t.Errorf("Err %v", err)
	}
}

func TestMessagesEventNames(t *testing.T) {
	for _, c := range []struct {
		ev   dialect.RawEvent
		name string
		ok   bool
	}{
		{dialect.RawEvent{Name: "chunk", Data: []byte(`{"type":"ping"}`)}, "ping", true},
		{dialect.RawEvent{Name: "chunk", Data: []byte(`{"index":0, "type" : "content_block_stop" }`)}, "content_block_stop", true},
		{dialect.RawEvent{Name: "chunk", Data: []byte(`{"type":"new_event"}`)}, "new_event", true},
		{dialect.RawEvent{Name: "chunk", Data: []byte(`{"index":0,"delta":{"type":"text_delta"},"type":"content_block_delta"}`)}, "content_block_delta", true},
		{dialect.RawEvent{Name: "chunk", Data: []byte(`{"type":7}`)}, "", false},
		{dialect.RawEvent{Name: "chunk", Data: []byte("{\"type\":\"a\\u005fb\"}")}, "", false},
		{dialect.RawEvent{Name: "chunk", Data: []byte(`{}`)}, "", false},
		{dialect.RawEvent{Name: "ThrottlingException", Data: []byte(`{"message":"slow down"}`)}, "", false},
	} {
		ev, ok := MessagesEvent(&c.ev)
		if ok != c.ok || ev.Name != c.name || ok && !bytes.Equal(ev.Data, c.ev.Data) {
			t.Errorf("%s %s: %q %v", c.ev.Name, c.ev.Data, ev.Name, ok)
		}
	}
	delta := &dialect.RawEvent{Name: "chunk", Data: []byte(`{"type":"content_block_delta"}`)}
	if n := testing.AllocsPerRun(100, func() { _, _ = MessagesEvent(delta) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
	added := &dialect.RawEvent{Name: "chunk", Data: []byte(`{"type":"brand_new"}`)}
	if n := testing.AllocsPerRun(100, func() { _, _ = MessagesEvent(added) }); n != 1 {
		t.Errorf("%v allocations for a type added later, want its name's", n)
	}
}

// Forwarded and read back as the Messages API's stream: events whose JSON spaces with CR or LF (the
// chunk's bytes are the upstream's, not a server-sent event's lines), a patch that grows an event past its
// buffer, and usage added to the last: every event reads back whole, with its name, the patched model and
// the usage.
func TestMessagesEventRoundTrip(t *testing.T) {
	lines := bytes.Split(bytes.TrimSpace(dialecttest.Read(t, "testdata/invoke_stream.jsonl")), []byte("\n"))
	lines[0] = bytes.ReplaceAll(lines[0], []byte(`,"`), []byte(",\r\""))
	lines[2] = bytes.ReplaceAll(lines[2], []byte(`,"`), []byte(",\n  \""))
	lines[4] = bytes.ReplaceAll(lines[4], []byte(`,"`), []byte(",\r\n\""))
	var in []byte
	for _, l := range lines {
		payload := runtime.MustJSON(map[string]string{"bytes": base64.StdEncoding.EncodeToString(l)})
		f, err := eventstream.Encode(runtime.EventFrame("chunk", payload))
		if err != nil {
			t.Fatal(err)
		}
		in = append(in, f...)
	}
	model := strings.Repeat("m", 20000)
	p := patch.New(patch.Model(model), patch.Delete(patch.Event, metricsField))

	var w bytes.Buffer
	raw := AnthropicMessages.NewRawStream(bytes.NewReader(in), dialect.WithPatch(p))
	rw := anthropic.Messages.NewRawWriter(&w)
	var names []string
	for raw.Next() {
		if raw.Facts().FinalUsage {
			if err := raw.AddUsage(patch.Member{Name: "charge", Value: []byte(`"0.01"`)}); err != nil {
				t.Fatal(err)
			}
		}
		ev, ok := MessagesEvent(raw.Event())
		if !ok {
			t.Fatalf("event %q is no Messages event", raw.Event().Name)
		}
		names = append(names, ev.Name)
		if err := rw.Write(&ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}

	back := anthropic.Messages.NewRawStream(bytes.NewReader(w.Bytes()))
	var got []string
	var seen bool // the model read back
	for back.Next() {
		ev := back.Event()
		if !json.Valid(ev.Data) {
			t.Fatalf("%s reads back as %q", ev.Name, ev.Data)
		}
		var typ struct{ Type string }
		_ = json.Unmarshal(ev.Data, &typ)
		if typ.Type != ev.Name {
			t.Errorf("event %s holds a %s", ev.Name, typ.Type)
		}
		if f := back.Facts(); f.Model != nil {
			seen = true
			if string(f.Model) != model {
				t.Errorf("model %.40s...", f.Model)
			}
		}
		got = append(got, ev.Name)
	}
	if err := back.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != strings.Join(names, " ") || len(got) != len(lines) {
		t.Errorf("read back %v, written %v", got, names)
	}
	if u := back.Usage(); u.InputTokens != 25 || u.OutputTokens != 15 || !seen {
		t.Errorf("usage read back %+v, model seen %v", u, seen)
	}
	if !strings.Contains(w.String(), `"charge":"0.01"`) || strings.Contains(w.String(), metricsField) {
		t.Errorf("written:\n%.400s", w.String())
	}
}
