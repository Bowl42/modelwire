package crosstest

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// boundCase is a stream of a dialect as it comes, with its headers and the options it is read with.
type boundCase struct {
	what, dialect string
	ct            string // Content-Type; "" none
	body          []byte
	opts          []dialect.ReadOption
}

func (c boundCase) resp() *http.Response {
	h := http.Header{}
	if c.ct != "" {
		h.Set("Content-Type", c.ct)
	}
	return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(c.body)), ContentLength: int64(len(c.body))}
}

// decodedErr reads the stream to its end through the dialect's decoder (ReadStream) with opts besides
// the case's: the stream's error, nil where it ends cleanly.
func (c boundCase) decodedErr(opts ...dialect.ReadOption) error {
	d, err := dialect.Lookup[dialect.Dialect](c.dialect)
	if err != nil {
		return err
	}
	args := []reflect.Value{reflect.ValueOf(c.resp())}
	for _, o := range append(append([]dialect.ReadOption(nil), c.opts...), opts...) {
		args = append(args, reflect.ValueOf(o))
	}
	s := reflect.ValueOf(d).MethodByName("ReadStream").Call(args)[0]
	defer s.MethodByName("Close").Call(nil)
	for s.MethodByName("Next").Call(nil)[0].Bool() {
	}
	if e := s.MethodByName("Err").Call(nil)[0]; !e.IsNil() {
		return e.Interface().(error)
	}
	return nil
}

// rawTooLarge reports whether ReadRaw ends the stream with ErrEventTooLarge under WithMaxEvent(n).
func (c boundCase) rawTooLarge(a rawReading, n int) bool {
	raw := a.ReadRaw(c.resp(), append(append([]dialect.ReadOption(nil), c.opts...), dialect.WithMaxEvent(n))...)
	for raw.Next() {
	}
	raw.Close()
	return errors.Is(raw.Err(), dialect.ErrEventTooLarge)
}

// boundCases are every streaming dialect's stream samples, and streams in the framings no sample is in:
// a JSON array (Gemini without alt=sse), JSON objects one per line (Doubao Speech over chunked HTTP),
// raw audio.
func boundCases(t *testing.T) []boundCase {
	var out []boundCase
	for _, c := range stackCases(t) {
		out = append(out, boundCase{what: filepath.Base(c.sample.file), dialect: c.dialect, body: framed(t, c.sample, read(t, c.sample.file))})
	}
	var elems []string
	for _, l := range strings.Split(string(read(t, "../google/generatecontent/testdata/stream.sse")), "\n") {
		if d, ok := strings.CutPrefix(strings.TrimSpace(l), "data:"); ok {
			elems = append(elems, strings.TrimSpace(d))
		}
	}
	out = append(out, boundCase{what: "stream.sse as a JSON array", dialect: "google.generate_content", ct: "application/json",
		body: []byte("[" + strings.Join(elems, ",\r\n") + "]")})
	chunk := func(data string) string {
		return `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/L16;codec=pcm;rate=24000","data":"` + data + `"}}],"role":"model"}}]}`
	}
	last := `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/L16;codec=pcm;rate=24000","data":"BQY="}}],"role":"model"},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":25,"totalTokenCount":31},"modelVersion":"gemini-3.8-flash-lite-tts","responseId":"r2"}`
	long := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1, 2, 3}, 400))
	out = append(out,
		boundCase{what: "speech events", dialect: "google.speech", ct: "text/event-stream",
			body: []byte("data: " + chunk("AQID") + "\r\n\r\n" + "data: " + chunk(long) + "\r\n\r\n" + "data: " + last + "\r\n\r\n")},
		boundCase{what: "speech as a JSON array", dialect: "google.speech", ct: "application/json",
			body: []byte("[" + chunk("AQID") + ",\r\n" + chunk(long) + ",\r\n" + last + "]")})
	tts := &neutral.SpeechRequest{Model: "seed-tts-1.0", Text: "x", Stream: neutral.FramingJSONObjects}
	end := `{"code":20000000,"message":"OK","data":null,"usage":{"text_words":11}}`
	out = append(out, boundCase{what: "JSON objects", dialect: "volcspeech.tts", opts: []dialect.ReadOption{dialect.ForRequest(tts)},
		body: []byte(`{"code":0,"message":"","data":"AQID"}` + "\n" + `{"code":0,"message":"","data":"` + long + `"}` + "\n" + end + "\n")})
	// MiniMax's chunks are handed on rewritten ("data: " for "data:", a failed chunk as an error chunk),
	// longer than they came: the bound is the upstream event's, applied once
	mm := read(t, "../minimax/chat/testdata/stream.txt")
	out = append(out,
		boundCase{what: "data: without a space", dialect: "minimax.chatcompletion_v2", ct: "text/event-stream",
			body: bytes.ReplaceAll(mm, []byte("data: "), []byte("data:"))},
		boundCase{what: "a failed chunk", dialect: "minimax.chatcompletion_v2", ct: "text/event-stream",
			body: []byte(`data:{"base_resp":{"status_code":1002,"status_msg":"x"}}` + "\n\n")})
	audio := bytes.Repeat([]byte{0xff, 0xf3, 0x44, 0xc4}, 1000)
	for _, name := range []string{"openai.audio_speech", "deepseek.tts"} {
		out = append(out, boundCase{what: "raw audio", dialect: name, ct: "audio/mpeg", body: audio})
	}
	return out
}

// ReadStream bounds the events it decodes as ReadRaw does (WithMaxEvent), in every framing: each stream,
// read with the bound at the size of its largest event as ReadRaw measures it, is decoded as without it,
// and with the bound a byte below, ends with ErrEventTooLarge. A raw audio stream, which has no events
// (it is read in pieces of at most the bound), is decoded alike under any bound.
func TestReadStreamMaxEvent(t *testing.T) {
	covered, pieces := 0, 0
	for _, c := range boundCases(t) {
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, c.what)
		base := c.decodedErr()
		if errors.Is(base, dialect.ErrEventTooLarge) {
			t.Fatalf("%s: too large without a bound: %v", what, base)
		}
		same := func(err error) bool {
			return (err == nil) == (base == nil) && (err == nil || err.Error() == base.Error())
		}
		if !c.rawTooLarge(a, 1) {
			if c.what != "raw audio" {
				t.Errorf("%s: ReadRaw takes events of any size", what)
			}
			if err := c.decodedErr(dialect.WithMaxEvent(1)); !same(err) {
				t.Errorf("%s: read in one-byte pieces: %v, without a bound %v", what, err, base)
			}
			pieces++
			continue
		}
		lo, hi := 1, len(c.body)+1 // too large at lo, not at hi
		for hi-lo > 1 {
			if m := (lo + hi) / 2; c.rawTooLarge(a, m) {
				lo = m
			} else {
				hi = m
			}
		}
		if err := c.decodedErr(dialect.WithMaxEvent(hi)); !same(err) {
			t.Errorf("%s: at its largest event's %d bytes: %v, without a bound %v", what, hi, err, base)
		}
		if err := c.decodedErr(dialect.WithMaxEvent(hi - 1)); !errors.Is(err, dialect.ErrEventTooLarge) {
			t.Errorf("%s: a byte below its largest event's %d: %v, want ErrEventTooLarge", what, hi, err)
		}
		covered++
	}
	t.Logf("%d streams bounded, %d raw audio streams read in pieces", covered, pieces)
}

// An error event between DefaultMaxEvent and a larger WithMaxEvent is read under that bound: its error is
// the dialect's error event decoded again, as the same event with a short message is, never bounded again
// by the default (where it would be read as an error body instead, or as no error the dialect names).
func TestErrorEventOverDefaultMaxEvent(t *testing.T) {
	big := strings.Repeat("x", dialect.DefaultMaxEvent+(1<<20))
	events := map[string]func(msg string) string{
		"anthropic.messages": func(msg string) string {
			return "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"" + msg + "\"}}\n\n"
		},
		"openai.responses": func(msg string) string {
			return "event: error\ndata: {\"type\":\"error\",\"sequence_number\":0,\"code\":\"server_error\",\"message\":\"" + msg + "\",\"param\":null}\n\n"
		},
		"openai.chat_completions": func(msg string) string {
			return "data: {\"error\":{\"message\":\"" + msg + "\",\"type\":\"server_error\",\"code\":\"overloaded\"}}\n\n"
		},
	}
	for name, ev := range events {
		a, err := dialect.Lookup[rawReading](name)
		if err != nil {
			t.Fatal(err)
		}
		errorOf := func(msg string) (*neutral.Error, error) {
			c := boundCase{dialect: name, ct: "text/event-stream", body: []byte(ev(msg))}
			raw := a.ReadRaw(c.resp(), dialect.WithMaxEvent(dialect.DefaultMaxEvent+(2<<20)))
			defer raw.Close()
			var got *neutral.Error
			for raw.Next() {
				if e := raw.Facts().Error; e != nil {
					c := *e
					got = &c
				}
			}
			return got, raw.Err()
		}
		want, _ := errorOf("short")
		got, err := errorOf(big)
		if want == nil || got == nil {
			t.Errorf("%s: errors %v / %v, err %v", name, want, got, err)
			continue
		}
		if got.Message != big {
			t.Errorf("%s: the message is %.40s… (%d bytes)", name, got.Message, len(got.Message))
		}
		got.Message, want.Message, got.Raw, want.Raw = "", "", nil, nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, as a short message %+v", name, got, want)
		}
	}
}

// No WithMaxEvent value turns the bound off: n <= 0 is DefaultMaxEvent (ReadStream reads the same bound).
func TestMaxEventNeverUnbounded(t *testing.T) {
	ev := "data: {\"id\":\"" + strings.Repeat("x", dialect.DefaultMaxEvent) + "\"}\n\n"
	c := boundCase{dialect: "openai.chat_completions", ct: "text/event-stream", body: []byte(ev)}
	a, err := dialect.Lookup[rawReading](c.dialect)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{-1, -2, 0} {
		raw := a.ReadRaw(c.resp(), dialect.WithMaxEvent(n))
		for raw.Next() {
		}
		if !errors.Is(raw.Err(), dialect.ErrEventTooLarge) {
			t.Errorf("ReadRaw, WithMaxEvent(%d): %v, not ErrEventTooLarge", n, raw.Err())
		}
		raw.Close()
	}
}
