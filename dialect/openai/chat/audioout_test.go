package chat

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A streamed spoken answer: delta.audio pieces read as one audio part (id and expiry once, bytes and
// transcript as they come), written back as the same pieces' content.
func TestStreamAudio(t *testing.T) {
	in := `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","audio":{"id":"audio_1","expires_at":1729018505,"transcript":"Hel"}},"finish_reason":null}]}

data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"audio":{"data":"AAEC","transcript":"lo"}},"finish_reason":null}]}

data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"audio":{"data":"AwQ="}},"finish_reason":null}]}

data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`
	read := func(s string) *neutral.Response {
		dec := codec{}.NewEventDecoder(strings.NewReader(s), wire.StreamContext{})
		var acc neutral.Accumulator
		for {
			e, err := dec.Next()
			if err != nil {
				break
			}
			if err := acc.Add(e); err != nil {
				t.Fatal(err)
			}
		}
		r, _ := acc.Response()
		return r
	}
	check := func(r *neutral.Response) {
		t.Helper()
		if len(r.Parts) != 1 {
			t.Fatalf("parts %+v", r.Parts)
		}
		p := r.Parts[0]
		if p.Type != neutral.PartAudio || p.ID != "audio_1" || !bytes.Equal(p.Media.Data, []byte{0, 1, 2, 3, 4}) ||
			p.Audio.Transcript != "Hello" || p.Audio.ExpiresAt != 1729018505 {
			t.Fatalf("audio part %+v %+v", p, p.Audio)
		}
	}
	r := read(in)
	check(r)
	var out bytes.Buffer
	enc := codec{}.NewEventEncoder(&out, wire.ResponseOptions{}, wire.Events)
	dec := codec{}.NewEventDecoder(strings.NewReader(in), wire.StreamContext{})
	for {
		e, err := dec.Next()
		if err != nil {
			break
		}
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = enc.Close()
	check(read(out.String()))
}

// An earlier answer's audio goes back by its id; audio of another API, or without an id, is refused.
func TestHistoryAudio(t *testing.T) {
	body := `{"model":"m","modalities":["text","audio"],"audio":{"voice":"alloy","format":"wav"},"messages":[{"role":"user","content":"Hi"},{"role":"assistant","audio":{"id":"audio_1"}},{"role":"user","content":"More"}]}`
	req, err := codec{}.DecodeRequest(&wire.Inbound{Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	p := req.Messages[1].Parts[0]
	if p.Type != neutral.PartAudio || p.ID != "audio_1" || p.Origin != Name {
		t.Fatalf("%+v", p)
	}
	w, err := codec{}.EncodeRequest(req, wire.EncodeOptions{})
	if err != nil || !bytes.Contains(w.Body.Flat(), []byte(`{"role":"assistant","audio":{"id":"audio_1"}}`)) {
		t.Fatalf("%v %s", err, w.Body.Flat())
	}
	req.Messages[1].Parts[0] = neutral.Part{Type: neutral.PartAudio, Media: &neutral.Media{Data: []byte{1}}}
	var d wire.Diagnosis
	codec{}.CheckRequest(req, wire.EncodeOptions{}, &d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "part_audio" {
		t.Errorf("%+v", d.Issues)
	}
}
