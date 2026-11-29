package crosstest

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// assembling are the chat dialects that assemble their streams into whole bodies.
var assembling = map[string]bool{
	"anthropic.messages": true, "bedrock.anthropic_messages": true, "bedrock.converse": true,
	"google.generate_content": true, "openai.chat_completions": true, "openai.responses": true,
}

// streamOnly are the members a dialect's stream decoding keeps that are the stream's own, not the
// answer's, and so not in an assembled body: the invocation metrics Bedrock adds to message_stop.
var streamOnly = map[string]string{"bedrock.anthropic_messages": "amazon-bedrock-invocationMetrics"}

// A stream assembled into a whole body (AssembleRaw) decodes to the response the Accumulator builds
// from the same stream read through ReadStream: every sample stream of every dialect that assembles.
// Dialects that do not assemble say so, with an error
// wrapping errors.ErrUnsupported.
func TestAssembledBodyDecodesAsAccumulated(t *testing.T) {
	for _, d := range chats(t) {
		if len(d.chatDialect.streams) == 0 {
			continue
		}
		a := chatAPI(t, d.name)
		if a.Assembles() != assembling[d.name] {
			t.Errorf("%s: Assembles is %v", d.name, a.Assembles())
		}
		if !a.Assembles() {
			_, err := a.AssembleRaw(a.NewRawStream(bytes.NewReader(nil)))
			if !errors.Is(err, errors.ErrUnsupported) {
				t.Errorf("%s: AssembleRaw: %v, want ErrUnsupported", d.name, err)
			}
			if _, err := a.NewBodyAssembler(); !errors.Is(err, errors.ErrUnsupported) {
				t.Errorf("%s: NewBodyAssembler: %v, want ErrUnsupported", d.name, err)
			}
			continue
		}
		for _, s := range d.chatDialect.streams {
			b := streamBytes(t, s)
			t.Run(s.file, func(t *testing.T) { assembledAgrees(t, a, d.name, b) })
		}
	}
}

// A blocked prompt's Gemini stream (promptFeedback.blockReason, no candidates): its promptFeedback is in
// the assembled body and in the accumulated response alike.
func TestAssembledBlockedStreamAgrees(t *testing.T) {
	a := chatAPI(t, "google.generate_content")
	assembledAgrees(t, a, "google.generate_content", read(t, td("google/generatecontent", "stream_blocked.sse")))
}

// Every stream the matrix writes in a dialect that assembles: each sample of every dialect, and the
// fixture (every kind of part: citations, server tools, refusals, audio, freeform tool calls), encoded
// as the dialect's stream.
func TestAssembledBodyDecodesAsAccumulatedOnTheMatrix(t *testing.T) {
	cs := chats(t)
	fixture := richResponse()
	fixture.Job = nil
	sources := map[string][]neutral.Event{"fixture": streamOf(fixture)}
	// the fixture without its freeform tool call, for the dialects that have no freeform tools (their
	// stream encoders write its input text as a tool input, which is not JSON: no whole message has it)
	plain := *fixture
	plain.Parts = nil
	for _, p := range fixture.Parts {
		if p.ToolCall == nil || !p.ToolCall.Freeform {
			plain.Parts = append(plain.Parts, p)
		}
	}
	noFreeform := map[string]bool{"anthropic.messages": true, "bedrock.anthropic_messages": true}
	for _, from := range cs {
		for _, s := range from.chatDialect.streams {
			es, err := events(from.streams.NewEventDecoder(bytes.NewReader(streamBytes(t, s)), wire.StreamContext{}))
			if err != nil {
				t.Fatal(err)
			}
			sources[from.name+" "+s.file] = es
		}
	}
	for _, to := range cs {
		if !assembling[to.name] {
			continue
		}
		a := chatAPI(t, to.name)
		for src, es := range sources {
			if src == "fixture" && noFreeform[to.name] {
				es = streamOf(&plain)
			}
			var buf bytes.Buffer
			enc := to.streams.NewEventEncoder(&buf, wire.ResponseOptions{Model: model(t, to.model, to.name)}, wire.Events)
			failed := false
			for _, e := range es {
				failed = failed || enc.Write(e) != nil
			}
			if failed || enc.Close() != nil {
				continue // the pair's own test reports it
			}
			t.Run(src+" -> "+to.name, func(t *testing.T) { assembledAgrees(t, a, to.name, buf.Bytes()) })
		}
	}
}

// assembledAgrees checks a stream assembled (AssembleRaw, and NewBodyAssembler given the same events)
// against the Accumulator over ReadStream.
func assembledAgrees(t *testing.T, a *dialect.Chat, name string, b []byte) {
	t.Helper()
	want := accumulated(t, a, b)
	r, err := a.AssembleRaw(a.NewRawStream(bytes.NewReader(b)))
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if !json.Valid(r.Body()) {
		t.Fatalf("not JSON: %s", r.Body())
	}
	// the same events given one by one, as a caller that frames them gives them
	ba, err := a.NewBodyAssembler()
	if err != nil {
		t.Fatal(err)
	}
	raw := a.NewRawStream(bytes.NewReader(b))
	for raw.Next() {
		if err := ba.Add(*raw.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	r2, err := ba.Response()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r2.Body(), r.Body()) {
		t.Errorf("BodyAssembler:\n%s\nAssembleRaw:\n%s", r2.Body(), r.Body())
	}
	got, err := a.DecodeResponse(http.Header{}, r.Body())
	if err != nil {
		t.Fatalf("%v\n%s", err, r.Body())
	}
	extraDiff(t, name, got, want)
	comparable(t, want)
	comparable(t, got)
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", " ")
		w, _ := json.MarshalIndent(want, "", " ")
		t.Errorf("assembled:\n%s\naccumulated:\n%s\nbody: %s", g, w, r.Body())
	}
}

// accumulated is the response the Accumulator builds from a stream read through ReadStream.
func accumulated(t *testing.T, a *dialect.Chat, b []byte) *neutral.Response {
	t.Helper()
	s := a.ReadStream(upstream(b))
	defer s.Close()
	var acc neutral.Accumulator
	for s.Next() {
		if err := acc.Add(s.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	r, e := acc.Response()
	if e != nil {
		t.Fatal(e)
	}
	return r
}

// extraDiff compares the members a response keeps for its dialect (Extra), as a body's decoding and a
// stream's keep them: every member the stream's keeps, the body's keeps the same, but service_tier, which
// a body's decoding states as the ServiceMode where it says all of it; the body's decoding may keep more,
// only members it keeps whole ("@choice": the choice's members besides its message, as written).
func extraDiff(t *testing.T, name string, got, want *neutral.Response) {
	t.Helper()
	for d, fs := range want.Extra {
		for k, v := range fs {
			g, ok := got.Extra.Of(d)[k]
			switch {
			case !ok && k == "service_tier" && got.ServiceMode == want.ServiceMode && got.ServiceMode != "":
			case !ok && streamOnly[d] == k:
			case !ok:
				t.Errorf("Extra %s.%s: the body's decoding keeps none; the stream's %s", d, k, v)
			case !sameJSON(t, g, v):
				t.Errorf("Extra %s.%s: the body's decoding keeps %s; the stream's %s", d, k, g, v)
			}
		}
	}
	for d, fs := range got.Extra {
		for k, v := range fs {
			if _, ok := want.Extra.Of(d)[k]; !ok && k[0] != '@' {
				t.Errorf("Extra %s.%s: %s, which the stream's decoding does not keep", d, k, v)
			}
		}
	}
}

// sameJSON reports whether two JSON texts are the same value, members in any order.
func sameJSON(t *testing.T, a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		t.Fatalf("not JSON: %s, %s", a, b)
	}
	return reflect.DeepEqual(x, y)
}

// comparable clears what a body's decoding and a stream's state differently by their nature, not by
// what the body says: the usage object the counts were read from (a stream's last event's, a body's
// whole one); the members kept (extraDiff); the null members of a reasoning detail's envelope (a stream's
// part keeps its first chunk's, whose null signature a later chunk's value replaces in the whole
// detail); the origin of a text part with citations (a body's block names it, a stream's start block,
// before its citations, does not); and a text part of no text (a body's empty content is one, a stream
// opens parts at their first text).
func comparable(t *testing.T, r *neutral.Response) {
	if r.Usage != nil {
		r.Usage.Raw = nil
	}
	r.Extra = nil
	parts := r.Parts[:0]
	for _, p := range r.Parts {
		if p.Type == neutral.PartText && p.Text == "" && len(p.Citations) == 0 && p.Extra == nil {
			continue
		}
		if p.Type == neutral.PartText && len(p.Citations) > 0 {
			p.Origin = ""
		}
		parts = append(parts, p)
	}
	r.Parts = parts
	for i := range r.Parts {
		p := &r.Parts[i]
		for d, fs := range p.Extra {
			env, ok := fs["@detail"]
			if !ok {
				continue
			}
			var m map[string]json.RawMessage
			if err := json.Unmarshal(env, &m); err != nil {
				t.Fatal(err)
			}
			for k, v := range m {
				if string(v) == "null" {
					delete(m, k)
				}
			}
			b, _ := json.Marshal(m)
			p.Extra.Set(d, "@detail", b)
		}
	}
}
