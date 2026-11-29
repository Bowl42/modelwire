package crosstest

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// What a stream or a body says of itself is observed on its bytes as they came, whatever the patch does
// to what is written; the caller learns, without reading or reparsing anything, when the next event is at
// hand, which model answered, what error the upstream reported, and every span of text.

// stalling delivers its bytes in the reads given, then blocks until released: a connection that has sent
// one event and half of the next.
type stalling struct {
	reads   [][]byte
	release chan struct{}
	blocked chan struct{}
}

func (s *stalling) Read(p []byte) (int, error) {
	if len(s.reads) == 0 {
		close(s.blocked)
		<-s.release
		return 0, io.EOF
	}
	n := copy(p, s.reads[0])
	if n == len(s.reads[0]) {
		s.reads = s.reads[1:]
	} else {
		s.reads[0] = s.reads[0][n:]
	}
	return n, nil
}

func (s *stalling) Close() error { return nil }

func newStalling(reads ...string) *stalling {
	s := &stalling{release: make(chan struct{}), blocked: make(chan struct{})}
	for _, r := range reads {
		s.reads = append(s.reads, []byte(r))
	}
	return s
}

// within fails the test when f does not return in time (it blocked on the stalled connection).
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked", what)
	}
}

const (
	evStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"usage\":{\"input_tokens\":9,\"output_tokens\":1}}}\n\n"
	evDelta = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hi\"}}\n\n"
)

// Ready tells whether the next event is at hand: after one whole event and half of the next, it is not,
// and saying so does not read (a flush loop never blocks with delivered bytes unflushed).
func TestReadyAtTheFlushBoundary(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	half := evDelta[:len(evDelta)/2]
	s := newStalling(evStart + evDelta + half)
	raw := a.NewRawStream(s)
	within(t, "the first two events", func() {
		if !raw.Next() {
			t.Fatal(raw.Err())
		}
		if !raw.Ready() {
			t.Error("a whole second event is buffered, and Ready says no")
		}
		if !raw.Next() || raw.Facts().Texts != 1 {
			t.Fatal("the second event")
		}
		if raw.Ready() {
			t.Error("half an event is buffered, and Ready says the next is at hand")
		}
		if raw.Buffered() != len(half) {
			t.Errorf("Buffered %d, want %d", raw.Buffered(), len(half))
		}
	})
	select {
	case <-s.blocked:
		t.Fatal("Ready read from the connection")
	default:
	}
	close(s.release)
	if raw.Next() || !errors.Is(raw.Err(), dialect.ErrTruncated) {
		t.Fatalf("after the cut: %v", raw.Err())
	}

	// the decoded stream says the same, an event that decodes to nothing not taken for one that does
	s = newStalling(evStart + evDelta + half)
	st := a.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{}, Body: s})
	within(t, "the decoded events", func() {
		for st.Next() {
			if st.Event().Type == neutral.EventDelta {
				break
			}
		}
		if st.Ready() {
			t.Error("decoded: half an event is buffered, and Ready says the next is at hand")
		}
	})
	close(s.release)

	// an AWS event stream: one whole message and part of the next
	b := chatAPI(t, "bedrock.converse")
	var frames bytes.Buffer
	w := b.NewRawWriter(&frames)
	for _, ev := range []dialect.RawEvent{
		{Name: "messageStart", Data: []byte(`{"role":"assistant"}`)},
		{Name: "contentBlockDelta", Data: []byte(`{"contentBlockIndex":0,"delta":{"text":"Hi"}}`)},
	} {
		if err := w.Write(&ev); err != nil {
			t.Fatal(err)
		}
	}
	all := frames.String()
	s = newStalling(all[:len(all)-5])
	raw = b.NewRawStream(s)
	within(t, "the event-stream message", func() {
		if !raw.Next() {
			t.Fatal(raw.Err())
		}
		if raw.Ready() {
			t.Error("event stream: part of a message is buffered, and Ready says the next is at hand")
		}
	})
	close(s.release)
}

// modelOf is the model a decoded stream or response names.
func streamModel(t *testing.T, d chat, stream []byte) string {
	dec := d.streams.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{})
	for {
		e, err := dec.Next()
		if err != nil {
			return ""
		}
		if e.Response != nil && e.Response.Model != "" {
			return e.Response.Model
		}
	}
}

// Facts name the model the upstream reported, before the patch renames it, in streams and whole
// responses, for every sample of every dialect that reports one.
func TestUpstreamModelBeforeTheRename(t *testing.T) {
	rename := patch.New(patch.Model("served-as"))
	reported := 0
	for _, d := range chats(t) {
		a := chatAPI(t, d.name)
		if _, ok := d.c.(wire.Patcher); ok && d.streams != nil {
			for _, s := range d.chatDialect.streams {
				stream := streamBytes(t, s)
				want := streamModel(t, d, stream)
				raw := a.NewRawStream(bytes.NewReader(stream), dialect.WithPatch(rename))
				var got []byte
				for raw.Next() {
					if m := raw.Facts().Model; m != nil && got == nil {
						got = bytes.Clone(m)
						if bytes.Contains(raw.Event().Data, m) && want != "served-as" {
							t.Errorf("%s %s: the event written still names %s", d.name, s.file, m)
						}
					}
				}
				if string(got) != want && want != "served-as" {
					t.Errorf("%s %s: Facts.Model %q, the decoded stream names %q", d.name, s.file, got, want)
				}
				if got != nil {
					reported++
				}
			}
		}
		if _, ok := d.c.(wire.BodyPatcher); ok {
			for _, f := range d.responses {
				body := read(t, f)
				r, err := d.c.DecodeResponse(wire.JSONResponse(body))
				if err != nil {
					t.Fatal(err)
				}
				rr, err := a.ScanResponse(body, dialect.WithPatch(rename))
				if err != nil {
					t.Fatal(err)
				}
				if string(rr.Model()) != r.Model && r.Model != "served-as" {
					t.Errorf("%s %s: Model %q, decoded %q", d.name, f, rr.Model(), r.Model)
				}
			}
		}
	}
	if reported < 5 {
		t.Errorf("only %d sample streams report a model", reported)
	}
}

// A patch that deletes the usage changes what is written, never the facts or the usage observed: on
// streams and whole responses alike.
func TestFactsPrecedeThePatch(t *testing.T) {
	drop := patch.New(patch.Delete(patch.Usage, "input_tokens"), patch.Delete(patch.Usage, "output_tokens"),
		patch.Delete(patch.Usage, "prompt_tokens"), patch.Delete(patch.Usage, "completion_tokens"))
	for _, name := range []string{"anthropic.messages", "openai.chat_completions", "openai.responses"} {
		d := byName(t, name)
		a := chatAPI(t, name)
		stream := streamBytes(t, d.chatDialect.streams[0])
		_, pf, pu, err := rawRead(a, stream, drop)
		_, of, ou, err2 := rawRead(a, stream, nil)
		if err != nil || err2 != nil {
			t.Fatal(err, err2)
		}
		if ou.InputTokens == 0 || pu.InputTokens != ou.InputTokens || pu.OutputTokens != ou.OutputTokens {
			t.Errorf("%s: usage %+v patched, %+v not", name, pu, ou)
		}
		for i := range of {
			if of[i].Usage != pf[i].Usage || of[i].FinalUsage != pf[i].FinalUsage {
				t.Errorf("%s event %d: facts %+v patched, %+v not", name, i, pf[i], of[i])
			}
		}
		body := read(t, d.responses[0])
		plain, err := a.ScanResponse(body)
		if err != nil {
			t.Fatal(err)
		}
		patched, err := a.ScanResponse(body, dialect.WithPatch(drop))
		if err != nil {
			t.Fatal(err)
		}
		if plain.Usage().InputTokens == 0 || patched.Usage().InputTokens != plain.Usage().InputTokens ||
			patched.UsageStatus() != neutral.UsageReported || bytes.Equal(patched.Body(), body) {
			t.Errorf("%s: response usage %+v patched, %+v not", name, patched.Usage(), plain.Usage())
		}
		resp, err := a.ReadRawResponse(upstream(body), dialect.WithPatch(drop))
		if err != nil || !reflect.DeepEqual(resp.Usage(), plain.Usage()) {
			t.Errorf("%s: ReadRawResponse %+v %v", name, resp.Usage(), err)
		}
	}
}

// An error event is yielded with the error it reports read from its bytes as they came (a content
// rejection named so where the dialect documents it), and Err reports it after; the error's Raw is the
// event's data, a copy, read and decoded alike.
func TestStreamErrorsAreObserved(t *testing.T) {
	for _, x := range []struct {
		dialect, before, data string
		kind                  neutral.ErrorKind
		reason                neutral.ErrorReason
	}{
		{"anthropic.messages", evStart + "event: error\n", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			neutral.ErrOverloaded, ""},
		{"openai.chat_completions", "", `{"error":{"message":"The server had an error","type":"server_error","code":null}}`,
			neutral.ErrServer, ""},
		{"dashscope.text_generation", "id:1\nevent:error\n:HTTP_STATUS/400\n", `{"code":"DataInspectionFailed","message":"Input data may contain inappropriate content.","request_id":"r1"}`,
			neutral.ErrInvalidRequest, neutral.ReasonModeration},
	} {
		stream := x.before + "data:" + x.data + "\n\n"
		a := chatAPI(t, x.dialect)
		raw := a.NewRawStream(strings.NewReader(stream), dialect.WithPatch(patch.New(patch.Model("served-as"))))
		var seen *neutral.Error
		for raw.Next() {
			if e := raw.Facts().Error; e != nil {
				seen = e
			}
		}
		var ne *neutral.Error
		if seen == nil || seen.Kind != x.kind || seen.Reason != x.reason || !errors.As(raw.Err(), &ne) || ne != seen {
			t.Errorf("%s: Facts.Error %+v, Err %v", x.dialect, seen, raw.Err())
		} else if string(seen.Raw) != x.data || seen.RawTruncated {
			t.Errorf("%s: Raw %q, want the event's data", x.dialect, seen.Raw)
		}

		// decoded: the error event carries the error Err reports, Raw the event's data
		s := a.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))})
		var ev *neutral.Error
		for s.Next() {
			if e := s.Event(); e.Type == neutral.EventError {
				ev = e.Error
			}
		}
		if ev == nil || !errors.As(s.Err(), &ne) || ne != ev || string(ev.Raw) != x.data || ev.Kind != x.kind {
			t.Errorf("%s: decoded error event %+v, Err %v", x.dialect, ev, s.Err())
		}
	}
}

// An error event before the start event is Start's error, with the event's data as its Raw, and Next
// yields the event carrying that same error.
func TestStartErrorRaw(t *testing.T) {
	data := `{"error":{"message":"The server had an error","type":"server_error","code":null}}`
	s := chatAPI(t, "openai.chat_completions").ReadStream(&http.Response{StatusCode: 200, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader("data: " + data + "\n\n"))})
	_, err := s.Start()
	var ne *neutral.Error
	if !errors.As(err, &ne) || string(ne.Raw) != data {
		t.Fatalf("Start: %v", err)
	}
	if !s.Next() || s.Event().Error != ne || s.Err() != ne {
		t.Errorf("Next: %+v, Err %v", s.Event(), s.Err())
	}
}

// An event with more text spans than Facts holds inline keeps them all: none is dropped.
func TestEveryTextSpan(t *testing.T) {
	a := chatAPI(t, "openai.chat_completions")
	var choices []string
	for i := range 6 {
		choices = append(choices, `{"index":`+string(rune('0'+i))+`,"delta":{"content":"t`+string(rune('0'+i))+`"},"finish_reason":null}`)
	}
	chunk := `data: {"id":"c","object":"chat.completion.chunk","model":"m","choices":[` + strings.Join(choices, ",") + "]}\n\ndata: [DONE]\n\n"
	raw := a.NewRawStream(strings.NewReader(chunk), dialect.WithPatch(patch.New(patch.Model("a-longer-model-name"))))
	if !raw.Next() {
		t.Fatal(raw.Err())
	}
	f := raw.Facts()
	spans := f.TextSpans()
	if f.Texts != dialect.MaxTextSpans || len(f.MoreText) != 2 || len(spans) != 6 {
		t.Fatalf("%d spans, %d more", f.Texts, len(f.MoreText))
	}
	for i, sp := range spans {
		if got := string(raw.Event().Data[sp.Start:sp.End]); got != "t"+string(rune('0'+i)) {
			t.Errorf("span %d: %q", i, got)
		}
	}
}

// Bodies the caller holds are scanned and decoded where they are, an event the caller frames is
// scanned and patched as RawStream would, and nothing is read whole past WithMaxBody.
func TestCallerOwnedBytes(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	sc, err := a.NewEventScanner(dialect.WithPatch(patch.New(patch.Model("served-as"))))
	if err != nil {
		t.Fatal(err)
	}
	frame := []byte(evStart)
	data := frame[strings.Index(evStart, "data: ")+len("data: ") : len(frame)-2]
	ev, err := sc.Scan(dialect.RawEvent{Name: "message_start", Data: data, Frame: frame})
	if err != nil {
		t.Fatal(err)
	}
	if string(sc.Facts().Model) != "claude-opus-5-5" || !bytes.Contains(ev.Frame, []byte(`"model":"served-as"`)) ||
		!bytes.HasSuffix(ev.Frame, []byte("}\n\n")) || sc.Usage().InputTokens != 9 || string(frame) != evStart {
		t.Errorf("%s %s %+v", sc.Facts().Model, ev.Frame, sc.Usage())
	}

	// AddUsage changes the event Scan returned: what the caller writes carries it
	delta := []byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n")
	at := bytes.Index(delta, []byte("{"))
	out, err := sc.Scan(dialect.RawEvent{Name: "message_delta", Data: delta[at : len(delta)-2], Frame: delta})
	if err != nil || !sc.Facts().FinalUsage {
		t.Fatal(err)
	}
	if err := sc.AddUsage(charge); err != nil || !bytes.Contains(out.Frame, []byte(`"charge"`)) {
		t.Errorf("the event written lacks the added usage: %s %v", out.Frame, err)
	}

	body := read(t, byName(t, "anthropic.messages").responses[0])
	if r, err := a.DecodeResponse(nil, body); err != nil || r.Usage == nil {
		t.Errorf("DecodeResponse: %v", err)
	}
	// a Content-Length over the bound is refused before anything is read; an unknown length is read to
	// one byte past it
	big := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: 1 << 40, Body: io.NopCloser(strings.NewReader("{}"))}
	if _, err := a.ReadResponse(big); !errors.Is(err, dialect.ErrBodyTooLarge) {
		t.Errorf("Content-Length over the bound: %v", err)
	}
	unknown := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: -1, Body: io.NopCloser(bytes.NewReader(body))}
	if _, err := a.ReadRawResponse(unknown, dialect.WithMaxBody(int64(len(body)-1))); !errors.Is(err, dialect.ErrBodyTooLarge) {
		t.Errorf("unknown length over the bound: %v", err)
	}
	failed := &http.Response{StatusCode: 500, Header: http.Header{}, ContentLength: -1, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", 100)))}
	if e := a.ReadError(failed, dialect.WithMaxBody(10)); e.Status != 500 || !errors.Is(e, dialect.ErrBodyTooLarge) {
		t.Errorf("error body over the bound: %+v", e)
	}
	failed.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", 100)))
	if _, err := a.ReadResponse(failed, dialect.WithMaxBody(10)); !errors.Is(err, dialect.ErrBodyTooLarge) {
		t.Errorf("ReadResponse of an error body over the bound: %v", err)
	} else if ne := (*neutral.Error)(nil); !errors.As(err, &ne) || ne.Status != 500 {
		t.Errorf("the status is lost: %v", err)
	}
}

// A reasoning block's start is observed whether or not it carries text (Anthropic's redacted thinking
// has none), in streams; a whole response tells whether it carries reasoning when asked.
func TestReasoningObserved(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	stream := evStart +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"EmwKAhgB\"}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
	raw := a.NewRawStream(strings.NewReader(stream))
	var starts []bool
	for raw.Next() {
		starts = append(starts, raw.Facts().ReasoningStart)
	}
	if !reflect.DeepEqual(starts, []bool{false, true, true, false}) {
		t.Errorf("anthropic: %v", starts)
	}
	r := chatAPI(t, "openai.responses")
	raw = r.NewRawStream(strings.NewReader("event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[]}}\n\n"))
	if !raw.Next() || !raw.Facts().ReasoningStart {
		t.Errorf("responses: a reasoning item's start")
	}

	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"redacted_thinking","data":"EmwKAhgB"},{"type":"text","text":"Hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`)
	rr, err := a.ScanResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := rr.Reasoning(); !ok || err != nil {
		t.Errorf("a response with redacted thinking: %v %v", ok, err)
	}
	plain, _ := chatAPI(t, "openai.chat_completions").ScanResponse([]byte(`{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}]}`))
	if ok, err := plain.Reasoning(); ok || err != nil {
		t.Errorf("a response without reasoning: %v %v", ok, err)
	}
}

// Whether a dialect names the model is a static fact: a dialect that does not never gives Facts.Model.
func TestReportsModel(t *testing.T) {
	for _, d := range chats(t) {
		a := chatAPI(t, d.name)
		if _, ok := d.c.(wire.Patcher); !ok || d.streams == nil || a.ReportsModel() {
			continue
		}
		for _, s := range d.chatDialect.streams {
			raw := a.NewRawStream(bytes.NewReader(streamBytes(t, s)))
			for raw.Next() {
				if raw.Facts().Model != nil {
					t.Errorf("%s does not report the model, and Facts.Model is %s", d.name, raw.Facts().Model)
				}
			}
		}
	}
	for name, want := range map[string]bool{"anthropic.messages": true, "openai.chat_completions": true, "openai.responses": true,
		"google.generate_content": true, "bedrock.converse": false} {
		if got := chatAPI(t, name).ReportsModel(); got != want {
			t.Errorf("%s ReportsModel %v", name, got)
		}
	}
}

// The narrow scan for reasoning agrees with the dialect's decoding on every sample response of every
// dialect, and on each fixture response re-encoded in it.
func TestBodyReasoningAgreesWithDecoding(t *testing.T) {
	found := 0
	for _, d := range chats(t) {
		a := chatAPI(t, d.name)
		if _, ok := d.c.(wire.BodyPatcher); !ok {
			continue
		}
		bodies := [][]byte{}
		for _, f := range d.responses {
			bodies = append(bodies, read(t, f))
		}
		if w, err := d.c.EncodeResponse(richResponse(), wire.ResponseOptions{}); err == nil {
			bodies = append(bodies, w.Body)
		}
		for i, body := range bodies {
			r, err := d.c.DecodeResponse(wire.JSONResponse(body))
			if err != nil {
				continue
			}
			want := false
			for _, p := range r.Parts {
				want = want || p.Type == neutral.PartReasoning
			}
			rr, err := a.ScanResponse(body)
			if err != nil {
				t.Fatal(err)
			}
			got, err := rr.Reasoning()
			if err != nil || got != want {
				t.Errorf("%s body %d: Reasoning %v (%v), decoded %v", d.name, i, got, err, want)
			}
			if got {
				found++
			}
		}
	}
	if found < 5 {
		t.Errorf("only %d bodies with reasoning", found)
	}
}

// EchoReasoning adds reasoning_content to the history's assistant messages that carry reasoning in
// another member, and touches nothing else.
func TestEchoReasoning(t *testing.T) {
	body := []byte(`{"model":"m","messages":[` +
		`{"role":"user","content":"hi","reasoning":"not an assistant's"},` +
		`{"role":"assistant","content":"a","reasoning_details":[{"type":"reasoning.text","text":"step 1. "},{"type":"reasoning.encrypted","data":"x"},{"type":"reasoning.text","text":"step \"2\""}],"reasoning":"other"},` +
		`{"role":"assistant","content":"b","reasoning":"plain"},` +
		`{"role":"assistant","content":"c","reasoning":"kept","reasoning_content":null},` +
		`{"role":"assistant","content":"d"}]}`)
	sp, err := patch.New(patch.EchoReasoning(), patch.Model("served")).Request(chatAPI(t, "openai.chat_completions"), "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	flat, err := sp.AppendTo(nil)
	if err != nil {
		t.Fatal(err)
	}
	got := string(flat)
	want := `{"model":"served","messages":[` +
		`{"role":"user","content":"hi","reasoning":"not an assistant's"},` +
		`{"reasoning_content":"step 1. step \"2\"","role":"assistant","content":"a","reasoning_details":[{"type":"reasoning.text","text":"step 1. "},{"type":"reasoning.encrypted","data":"x"},{"type":"reasoning.text","text":"step \"2\""}],"reasoning":"other"},` +
		`{"reasoning_content":"plain","role":"assistant","content":"b","reasoning":"plain"},` +
		`{"role":"assistant","content":"c","reasoning":"kept","reasoning_content":null},` +
		`{"role":"assistant","content":"d"}]}`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
