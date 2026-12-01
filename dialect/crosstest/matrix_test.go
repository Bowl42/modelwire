package crosstest

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	_ "github.com/Bowl42/modelwire/dialect/all"
	"github.com/Bowl42/modelwire/neutral"
)

// chat is a dialect's codec as the matrix uses it: requests and responses, and streams where it has them.
type chat struct {
	chatDialect
	c       wire.Endpoint[neutral.Request, neutral.Response]
	streams wire.Streams[neutral.Event] // nil: the dialect does not stream
}

func chats(t *testing.T) []chat {
	t.Helper()
	var out []chat
	for _, d := range chatDialects {
		c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](d.name)
		if err != nil {
			t.Fatal(err)
		}
		x := chat{chatDialect: d, c: c}
		if s, ok := c.(wire.Streams[neutral.Event]); ok {
			x.streams = s
		}
		out = append(out, x)
	}
	return out
}

// Every chat codec of the module is in the matrix.
func TestMatrixCoversEveryChatDialect(t *testing.T) {
	in := map[string]bool{}
	for _, d := range chatDialects {
		in[d.name] = true
	}
	for _, n := range dialect.Names() {
		if _, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](n); err == nil && !in[n] {
			t.Errorf("%s is a chat dialect the matrix does not cover", n)
		}
	}
}

// debug logs a pair's issues and wire body when CROSSTEST_PAIR is a part of the pair's name.
func debug(t *testing.T, pair string, issues []wire.Issue, body []byte) {
	if want := os.Getenv("CROSSTEST_PAIR"); want != "" && strings.Contains(pair, want) {
		t.Logf("%s\nissues: %v\nbody: %s", pair, issues, body)
	}
}

// encodeFixed encodes a request as a caller that takes every issue's first action sends it: checked for
// the codec and target, the first actions applied (wire.FirstChoice), checked again and so on while a
// check offers more (an action can leave the request with an issue of its own: a mode removed, the field
// that named it is left), and encoded. An error is a request that still has an issue of the dialect's
// after that (one no action resolves), or one the codec cannot encode. It returns the issues of every
// check, and the notes as issues of their path: a note says how a value is translated where it does not
// read back as it was (texts joined, a tool result wrapped), which is no loss.
func encodeFixed[Req, Resp any](c wire.Endpoint[Req, Resp], req *Req, opt wire.EncodeOptions) (*wire.Outbound, []wire.Issue, error) {
	var covers []wire.Issue
	fixed := req
	for round := 0; ; round++ {
		d := &wire.Diagnosis{Check: true}
		c.CheckRequest(fixed, opt, d)
		if vr, ok := any(fixed).(*neutral.VideoRequest); ok {
			wire.VideoIssues(c, vr, d) // as package dialect adds them
		}
		for _, n := range d.Notes {
			covers = append(covers, wire.Issue{Code: n.Code, Path: n.Path, Message: n.Message})
		}
		edits := wire.EditsOf(wire.FirstChoice(d.Issues))
		if len(edits) == 0 || round == 4 {
			for _, is := range d.Issues {
				if is.Scope == wire.ScopeDialect {
					return nil, covers, fmt.Errorf("%s: %s (%s)", is.Path, is.Message, is.Code)
				}
			}
			break
		}
		covers = append(covers, d.Issues...)
		next, err := wire.ApplyEdits(fixed, edits)
		if err != nil {
			return nil, covers, err
		}
		fixed = next
	}
	w, err := c.EncodeRequest(fixed, opt)
	return w, covers, err
}

// report collects the uncovered losses of a matrix, and prints them by pair.
type report struct {
	pairs, refused int
	losses         map[string][]string
}

func (r *report) add(pair string, ls []wire.Difference) {
	r.pairs++
	if r.losses == nil {
		r.losses = map[string][]string{}
	}
	for _, l := range ls {
		r.losses[pair] = append(r.losses[pair], l.String())
	}
}

func (r *report) check(t *testing.T, what string) {
	t.Helper()
	keys := make([]string, 0, len(r.losses))
	for k := range r.losses {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Errorf("%s: silent losses:\n  %s", k, strings.Join(r.losses[k], "\n  "))
	}
	t.Logf("%s: %d pairs checked, %d refused by the encoder", what, r.pairs, r.refused)
}

// requestPair encodes a request into a dialect for its model and decodes it back.
func requestPair(t *testing.T, rep *report, pair string, src *neutral.Request, to chat) {
	t.Helper()
	req, _ := wire.Clone(src)
	if to.model != "" {
		req.Model = to.model
	}
	if to.streams == nil {
		req.Stream = false // not a loss: the dialect answers whole
	}
	w, issues, err := encodeFixed(to.c, req, wire.EncodeOptions{Model: model(t, to.model, to.name)})
	if err != nil {
		rep.refused++
		if testing.Verbose() {
			t.Logf("%s: refused: %v", pair, err)
		}
		return
	}
	back, err := to.c.DecodeRequest(w.Inbound())
	if err != nil {
		t.Errorf("%s: its own encoding does not decode: %v\n%s", pair, err, w.Body.Flat())
		return
	}
	debug(t, pair, issues, w.Body.Flat())
	rep.add(pair, RequestLosses(req, back, issues))
}

// TestRequests decodes every request sample, encodes it into every other chat dialect for that dialect's
// model, and decodes it back: every value of the sample comes back, or an issue of the check names it. The rich
// fixture, which sets every neutral field, goes to every dialect too.
func TestRequests(t *testing.T) {
	cs := chats(t)
	var rep report
	for _, from := range cs {
		for _, s := range from.requests {
			src, err := from.c.DecodeRequest(&wire.Inbound{Method: "POST", Path: s.path, Headers: s.headers, Body: read(t, s.file)})
			if err != nil {
				t.Fatalf("%s %s: %v", from.name, s.file, err)
			}
			for _, to := range cs {
				if to.name != from.name {
					requestPair(t, &rep, fmt.Sprintf("%s (%s) -> %s", from.name, s.file, to.name), src, to)
				}
			}
		}
	}
	for _, to := range cs {
		requestPair(t, &rep, "fixture -> "+to.name, richRequest(), to)
		for i, r := range voiceRequests() {
			requestPair(t, &rep, fmt.Sprintf("voice fixture %d -> %s", i, to.name), r, to)
		}
	}
	rep.check(t, "requests")
}

// responsePair encodes a response as a dialect's and decodes it back.
func responsePair(t *testing.T, rep *report, pair string, src *neutral.Response, to chat) {
	t.Helper()
	d := &wire.Diagnosis{}
	opt := wire.ResponseOptions{Model: model(t, to.model, to.name), Diag: d}
	w, err := to.c.EncodeResponse(src, opt)
	if err != nil {
		rep.refused++
		if testing.Verbose() {
			t.Logf("%s: refused: %v", pair, err)
		}
		return
	}
	back, err := to.c.DecodeResponse(w)
	if err != nil {
		t.Errorf("%s: its own encoding does not decode: %v\n%s", pair, err, w.Body)
		return
	}
	debug(t, pair, d.Issues, w.Body)
	rep.add(pair, ResponseLosses(src, back, d.Issues))
}

// TestResponses decodes every response sample, encodes it as every other chat dialect's response and
// decodes that: every value comes back, or the encoder reported it lost. The rich fixture goes to every
// dialect too.
func TestResponses(t *testing.T) {
	cs := chats(t)
	var rep report
	for _, from := range cs {
		for _, f := range from.responses {
			src, err := from.c.DecodeResponse(wire.JSONResponse(read(t, f)))
			if err != nil {
				t.Fatalf("%s %s: %v", from.name, f, err)
			}
			for _, to := range cs {
				if to.name != from.name {
					responsePair(t, &rep, fmt.Sprintf("%s (%s) -> %s", from.name, f, to.name), src, to)
				}
			}
		}
	}
	for _, to := range cs {
		responsePair(t, &rep, "fixture -> "+to.name, richResponse(), to)
	}
	rep.check(t, "responses")
}

func events(d wire.EventDecoder[neutral.Event]) ([]neutral.Event, error) {
	var out []neutral.Event
	for {
		e, err := d.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, e)
	}
}

func accumulate(es []neutral.Event) (*neutral.Response, error) {
	var a neutral.Accumulator
	for _, e := range es {
		if err := a.Add(e); err != nil {
			return nil, err
		}
	}
	r, er := a.Response()
	if er != nil {
		return r, er
	}
	return r, nil
}

// streamPair writes events as a dialect's stream, one by one, and decodes it back: the stream must end as
// the dialect ends one, with an end event, and make the same response, or the encoder reported what it
// lost.
func streamPair(t *testing.T, rep *report, pair string, es []neutral.Event, to chat) {
	t.Helper()
	src, err := accumulate(es)
	if err != nil {
		t.Fatalf("%s: %v", pair, err)
	}
	d := &wire.Diagnosis{}
	var buf bytes.Buffer
	enc := to.streams.NewEventEncoder(&buf, wire.ResponseOptions{Model: model(t, to.model, to.name), Diag: d, ListLoss: true}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Errorf("%s: write %s: %v", pair, e.Type, err)
			return
		}
	}
	if err := enc.Close(); err != nil {
		t.Errorf("%s: close: %v", pair, err)
		return
	}
	back, err := events(to.streams.NewEventDecoder(bytes.NewReader(buf.Bytes()), wire.StreamContext{}))
	if err != nil {
		t.Errorf("%s: the stream does not end as %s ends one: %v", pair, to.name, err)
		return
	}
	if len(back) == 0 || back[len(back)-1].Type != neutral.EventEnd {
		t.Errorf("%s: the stream has no end event", pair)
		return
	}
	got, err := accumulate(back)
	if err != nil {
		t.Errorf("%s: %v", pair, err)
		return
	}
	debug(t, pair, d.Issues, buf.Bytes())
	rep.add(pair, ResponseLosses(src, got, d.Issues))
}

// TestStreams decodes every stream sample and re-encodes its events as every other chat dialect's
// stream; the rich fixture's stream goes to every dialect too.
func TestStreams(t *testing.T) {
	cs := chats(t)
	var rep report
	for _, from := range cs {
		for _, s := range from.chatDialect.streams {
			es, err := events(from.streams.NewEventDecoder(bytes.NewReader(streamBytes(t, s)), wire.StreamContext{}))
			if err != nil {
				t.Fatalf("%s %s: %v", from.name, s.file, err)
			}
			for _, to := range cs {
				if to.name != from.name && to.streams != nil {
					streamPair(t, &rep, fmt.Sprintf("%s (%s) -> %s", from.name, s.file, to.name), es, to)
				}
			}
		}
	}
	fixture := richResponse()
	fixture.Job = nil // a stream carries no job
	for _, to := range cs {
		if to.streams != nil {
			streamPair(t, &rep, "fixture -> "+to.name, streamOf(fixture), to)
		}
	}
	rep.check(t, "streams")
}
