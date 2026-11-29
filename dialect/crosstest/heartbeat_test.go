package crosstest

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/neutral"
)

// Every streaming chat dialect writes a heartbeat in its own form and reads it back as one, without
// changing the answer; a dialect whose stream has no heartbeat form (AWS event streams) writes nothing.
func TestHeartbeats(t *testing.T) {
	fixture := richResponse()
	fixture.Job = nil
	// the encoders that stamp a chunk with the time they write it take the response's own instead, so
	// that two encodings straddling a second's end are alike
	for _, d := range []string{"openai.chat_completions", "openai.completions"} {
		fixture.Extra.Set(d, "created", []byte("1700000000"))
	}
	base := streamOf(fixture)
	var with []neutral.Event
	for i, e := range base {
		with = append(with, e)
		if i == 0 || i == len(base)/2 {
			with = append(with, neutral.Event{Type: neutral.EventHeartbeat})
		}
	}
	for _, to := range chats(t) {
		if to.streams == nil {
			continue
		}
		t.Run(to.name, func(t *testing.T) {
			encode := func(es []neutral.Event) []byte {
				var buf bytes.Buffer
				enc := to.streams.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
				for _, e := range es {
					if err := enc.Write(e); err != nil {
						t.Fatal(err)
					}
				}
				if err := enc.Close(); err != nil {
					t.Fatal(err)
				}
				return buf.Bytes()
			}
			plain, beating := encode(base), encode(with)
			a, err := events(to.streams.NewEventDecoder(bytes.NewReader(plain), wire.StreamContext{}))
			if err != nil {
				t.Fatal(err)
			}
			b, err := events(to.streams.NewEventDecoder(bytes.NewReader(beating), wire.StreamContext{}))
			if err != nil {
				t.Fatal(err)
			}
			beats := 0
			var rest []neutral.Event
			for _, e := range b {
				if e.Type == neutral.EventHeartbeat {
					beats++
					continue
				}
				rest = append(rest, e)
			}
			// an AWS event stream has no heartbeat of its own; one that carries Anthropic's events has ping
			if beats != 2 && !(beats == 0 && to.streams.StreamContentType(wire.Events) == wire.ContentTypeEventStream) {
				t.Errorf("%d heartbeats read back, want 2", beats)
			}
			if !sameEvents(a, rest) {
				t.Errorf("heartbeats changed the answer")
			}
		})
	}
}

func sameEvents(a, b []neutral.Event) bool {
	var x, y neutral.Accumulator
	for _, e := range a {
		if x.Add(e) != nil {
			return false
		}
	}
	for _, e := range b {
		if y.Add(e) != nil {
			return false
		}
	}
	r1, e1 := x.Response()
	r2, e2 := y.Response()
	return reflect.DeepEqual(r1, r2) && reflect.DeepEqual(e1, e2)
}
