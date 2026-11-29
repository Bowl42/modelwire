// Package dialecttest holds the checks every codec must pass.
package dialecttest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Normalize rewrites a wire JSON value into a canonical form (short forms expanded), so two
// equivalent bodies compare equal. Nil compares as they are.
type Normalize func(v any) any

func canon(t *testing.T, b []byte, n Normalize) []byte {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	if n != nil {
		v = n(v)
	}
	out, _ := json.MarshalIndent(v, "", " ")
	return out
}

// RequestRoundTrip decodes a request and encodes it again without a model: the request has no issue
// (Check), and the bodies must be equal.
func RequestRoundTrip(t *testing.T, c wire.Codec, w *wire.Inbound, n Normalize) *neutral.Request {
	t.Helper()
	r, err := c.DecodeRequest(w)
	if err != nil {
		t.Fatalf("decode request: %v", err)
	}
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Errorf("issues on a round trip: %v", d.Issues)
	}
	out, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	a, b := canon(t, w.Body, n), canon(t, out.Body.Flat(), n)
	if !wirejson.Equal(a, b) {
		t.Errorf("request round trip differs\nwant %s\ngot  %s", a, b)
	}
	return r
}

// ResponseRoundTrip decodes a response and encodes it again: the bodies must be equal.
func ResponseRoundTrip(t *testing.T, c wire.Codec, body []byte, n Normalize) *neutral.Response {
	t.Helper()
	r, err := c.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatalf("decode response: %v", err)
	}
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatalf("encode response: %v", err)
	}
	if out.Status != 200 {
		t.Errorf("response status %d", out.Status)
	}
	a, b := canon(t, body, n), canon(t, out.Body, n)
	if !wirejson.Equal(a, b) {
		t.Errorf("response round trip differs\nwant %s\ngot  %s", a, b)
	}
	return r
}

// Events decodes a whole stream.
func Events(t *testing.T, c wire.Codec, r io.Reader) []neutral.Event {
	t.Helper()
	d := c.NewEventDecoder(r, wire.StreamContext{})
	var out []neutral.Event
	for {
		e, err := d.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("stream: %v", err)
		}
		out = append(out, e)
	}
}

// Truncated decodes a stream cut short: after the events it holds, Next must fail with an error that
// wraps wire.ErrTruncated and io.ErrUnexpectedEOF, and keep failing.
func Truncated(t *testing.T, c wire.Codec, cut []byte) {
	t.Helper()
	d := c.NewEventDecoder(bytes.NewReader(cut), wire.StreamContext{})
	for {
		_, err := d.Next()
		if err == nil {
			continue
		}
		if !errors.Is(err, wire.ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("a stream cut after %d bytes ends in %v, not a truncation", len(cut), err)
		} else if _, again := d.Next(); again == nil || again.Error() != err.Error() {
			t.Errorf("after a truncation Next returns %v", again)
		}
		return
	}
}

// Cuts returns a stream cut before each of its last n server-sent events (each ends with a blank
// line), and cut in the middle of the last of them.
func Cuts(stream []byte, n int) [][]byte {
	s := bytes.TrimRight(stream, "\n")
	var out [][]byte
	end := len(s) + 2 // past the blank line that would end the last event
	for i := 0; i < n; i++ {
		j := bytes.LastIndex(s[:end-2], []byte("\n\n"))
		if j < 0 {
			break
		}
		end = j + 2
		out = append(out, stream[:end])
	}
	if len(out) > 0 {
		last := out[len(out)-1]
		next := bytes.Index(stream[len(last):], []byte("\n\n"))
		if next > 0 {
			out = append(out, stream[:len(last)+next/2])
		}
	}
	return out
}

// Accumulate builds the response events describe.
func Accumulate(t *testing.T, es []neutral.Event) *neutral.Response {
	t.Helper()
	var a neutral.Accumulator
	for _, e := range es {
		if err := a.Add(e); err != nil {
			t.Fatalf("accumulate: %v", err)
		}
	}
	r, er := a.Response()
	if er != nil {
		t.Fatalf("stream error: %v", er)
	}
	return r
}

// StreamRoundTrip decodes a stream, encodes its events again and decodes that: both must build the
// same response, which it returns.
func StreamRoundTrip(t *testing.T, c wire.Codec, stream []byte) *neutral.Response {
	t.Helper()
	es := Events(t, c, bytes.NewReader(stream))
	first := Accumulate(t, es)
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatalf("encode stream: %v", err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	second := Accumulate(t, Events(t, c, &buf))
	a, _ := json.MarshalIndent(first, "", " ")
	b, _ := json.MarshalIndent(second, "", " ")
	if !bytes.Equal(a, b) {
		t.Errorf("stream round trip differs\nfirst  %s\nsecond %s", a, b)
	}
	return first
}

// Wire returns a response's status and body.
func Wire(w *wire.Response) (int, []byte) { return w.Status, w.Body }

// Read reads a test file.
func Read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Fix checks a request for a codec and target (opt), and makes the first action of every issue that has
// one (wire.FirstChoice), checking again and so on while a check offers more (an action can leave the
// request with an issue of its own: parts removed, their message is left empty): the request a caller
// that takes every remedy sends. It returns the request so fixed (req itself when nothing was to be fixed)
// and the issues and notes of the first check, with the issues of the later ones.
func Fix[Req, Resp any](t testing.TB, c wire.Endpoint[Req, Resp], req *Req, opt wire.EncodeOptions) (*Req, *wire.Diagnosis) {
	t.Helper()
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(req, opt, d)
	fixed, issues := req, d.Issues
	for round := 0; round < 4; round++ {
		edits := wire.EditsOf(wire.FirstChoice(issues))
		if len(edits) == 0 {
			break
		}
		next, err := wire.ApplyEdits(fixed, edits)
		if err != nil {
			t.Fatalf("applying the first actions: %v", err)
		}
		fixed = next
		again := &wire.Diagnosis{Check: true}
		c.CheckRequest(fixed, opt, again)
		issues = again.Issues
		d.Issues = append(d.Issues, again.Issues...)
	}
	return fixed, d
}

// Encode fixes a request (Fix) and encodes it, as a caller that takes every remedy sends it; an issue of
// the dialect's scope left after fixing fails the test. It returns the encoding and the check of the
// request as given.
func Encode[Req, Resp any](t testing.TB, c wire.Endpoint[Req, Resp], req *Req, opt wire.EncodeOptions) (*wire.Outbound, *wire.Diagnosis) {
	t.Helper()
	fixed, d := Fix(t, c, req, opt)
	left := &wire.Diagnosis{}
	c.CheckRequest(fixed, opt, left)
	for _, is := range left.Issues {
		if is.Scope == wire.ScopeDialect {
			t.Fatalf("an issue of the dialect left after fixing: %s (%s)", is, is.Code)
		}
	}
	w, err := c.EncodeRequest(fixed, opt)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	return w, d
}

// Has reports whether a diagnosis has an issue at a path (or inside it) with a code ("" any code).
func Has(d *wire.Diagnosis, path, code string) bool {
	for _, is := range d.Issues {
		if (is.Path == path || strings.HasPrefix(is.Path, path+".") || strings.HasPrefix(is.Path, path+"[")) && (code == "" || is.Code == code) {
			return true
		}
	}
	return false
}
