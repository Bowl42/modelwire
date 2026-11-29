package crosstest

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// The raw paths (a whole body scanned, ScanResponse; a stream forwarded, ReadRaw) read the quantities a
// call is priced by as the decoders read them: every dialect's samples, whole and streamed, give the
// same counts (tokens, cache counts, tool uses, units) and the same reported charge both ways. A raw path
// that leaves a priced quantity out (a tool call the decoder counts from the answer's items) prices the
// call short.

// priced is the part of a usage pricing reads: its counts and its reported charge (not Extra, Raw, or what
// the wire stated, Reported).
func priced(u *neutral.Usage) neutral.Usage {
	if u == nil {
		return neutral.Usage{}
	}
	c := *u
	c.Extra, c.Raw, c.Reported, c.InputSplit = nil, nil, 0, false
	return c
}

func rawUsage[Req, Resp, E any](t *testing.T, s ownSamples[Req, Resp, E]) int {
	t.Helper()
	a, err := dialect.Lookup[*dialect.API[Req, Resp, E]](s.name)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range s.responses {
		body := read(t, f)
		resp, err := a.DecodeResponse(http.Header{}, body)
		if err != nil {
			continue
		}
		rr, err := a.ScanResponse(body)
		if errors.Is(err, errors.ErrUnsupported) {
			return checked // no raw path
		}
		if err != nil {
			t.Errorf("%s (%s): scanned: %v", s.name, f, err)
			continue
		}
		checked++
		got := rr.Usage()
		want := usageOf(reflect.ValueOf(resp))
		if w, g := priced(want), priced(&got); !reflect.DeepEqual(w, g) {
			t.Errorf("%s (%s): decoded %+v\n scanned %+v", s.name, f, w, g)
		}
	}
	for _, sm := range s.streams {
		b := streamBytes(t, sm)
		st := a.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{}, Body: nopCloser{bytes.NewReader(b)}},
			dialect.ForRequest(s.streamReq()))
		var final *neutral.Usage
		for st.Next() {
			e := st.Event()
			if u := usageOf(reflect.ValueOf(&e)); u != nil {
				final = u
			}
		}
		err := st.Err()
		st.Close()
		if err != nil {
			continue
		}
		raw := a.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{}, Body: nopCloser{bytes.NewReader(b)}},
			dialect.ForRequest(s.streamReq()))
		for raw.Next() {
		}
		rerr := raw.Err()
		got := raw.Usage()
		raw.Close()
		if errors.Is(rerr, errors.ErrUnsupported) {
			continue
		}
		if rerr != nil {
			t.Errorf("%s (%s): forwarded: %v", s.name, sm.file, rerr)
			continue
		}
		checked++
		if w, g := priced(final), priced(&got); !reflect.DeepEqual(w, g) {
			t.Errorf("%s (%s): decoded %+v\n forwarded %+v", s.name, sm.file, w, g)
		}
	}
	return checked
}

func TestRawPricedQuantities(t *testing.T) {
	total := 0
	sweep(t, func(k kind) { total += k.raw(t) })
	t.Log(fmt.Sprintf("%d answers and streams compared", total))
}

// Responses bills web and file searches per call, counted from the answer's items (or a compatible API's
// tool_usage): the raw paths count them as the decoder does, whole and streamed.
func TestResponsesToolCallsRaw(t *testing.T) {
	a := chatAPI(t, "openai.responses")
	item := func(id, typ string) string {
		return `{"id":"` + id + `","type":"` + typ + `","status":"completed","action":{"type":"search","query":"q"}}`
	}
	msg := `{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hi","annotations":[]}]}`
	usage := `"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}`
	for _, c := range []struct {
		output, extra string
		want          map[string]int
	}{
		{item("ws_1", "web_search_call") + "," + msg, "", map[string]int{"web_search": 1}},
		{item("ws_1", "web_search_call") + "," + item("ws_2", "web_search_call") + "," + item("fs_1", "file_search_call") + "," + msg, "",
			map[string]int{"web_search": 2, "file_search": 1}},
		{msg, `,"tool_usage":{"web_search":{"num_requests":3}}`, map[string]int{"web_search": 3}},
		// item types written with escapes, as a decoder reads them
		{item("ws_1", `web\u005fsearch\u005fcall`) + "," + item("fs_1", `file_search\u005fcall`) + "," + msg, "",
			map[string]int{"web_search": 1, "file_search": 1}},
	} {
		body := `{"id":"resp_1","object":"response","status":"completed","model":"m","output":[` + c.output + `],` + usage + c.extra + `}`
		r, err := a.DecodeResponse(http.Header{}, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(r.Usage.ToolUses, c.want) {
			t.Fatalf("decoded %v, want %v", r.Usage.ToolUses, c.want)
		}
		rr, err := a.ReadRawResponse(upstream([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		if u := rr.Usage(); !reflect.DeepEqual(u.ToolUses, c.want) {
			t.Errorf("whole body: %v, want %v", u.ToolUses, c.want)
		}
		stream := "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":0,\"response\":" + body + "}\n\n"
		raw := a.ReadRaw(upstream([]byte(stream)))
		for raw.Next() {
		}
		if err := raw.Err(); err != nil {
			t.Fatal(err)
		}
		if u := raw.Usage(); !reflect.DeepEqual(u.ToolUses, c.want) {
			t.Errorf("stream: %v, want %v", u.ToolUses, c.want)
		}
		raw.Close()
	}
}

// The events that carry usage are told by their type, which a raw path reads as a decoder does, escapes
// and all: a stream whose usage events write their type with escapes is forwarded with the usage it is
// decoded with.
func TestEscapedEventTypesRaw(t *testing.T) {
	for name, stream := range map[string]string{
		"anthropic.messages": "event: message_start\ndata: {\"type\":\"message\\u005fstart\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message\\u005fdelta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":12}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		"openai.responses": "event: response.completed\ndata: {\"type\":\"response\\u002ecompleted\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"m\"," +
			"\"output\":[{\"id\":\"ws_1\",\"type\":\"web_search_call\",\"status\":\"completed\",\"action\":{\"type\":\"search\",\"query\":\"q\"}}],\"usage\":{\"input_tokens\":10,\"output_tokens\":2,\"total_tokens\":12}}}\n\n",
	} {
		a := chatAPI(t, name)
		s := a.ReadStream(upstream([]byte(stream)))
		var want *neutral.Usage
		for s.Next() {
			e := s.Event()
			if e.Usage != nil {
				want = e.Usage
			}
			if e.Type == neutral.EventEnd && e.Response != nil && e.Response.Usage != nil {
				want = e.Response.Usage
			}
		}
		if err := s.Err(); err != nil || want == nil {
			t.Fatalf("%s: decoded: %v, usage %v", name, err, want)
		}
		s.Close()
		raw := a.ReadRaw(upstream([]byte(stream)))
		for raw.Next() {
		}
		if err := raw.Err(); err != nil {
			t.Fatal(err)
		}
		got := raw.Usage()
		raw.Close()
		if w, g := priced(want), priced(&got); !reflect.DeepEqual(w, g) {
			t.Errorf("%s: decoded %+v\n forwarded %+v", name, w, g)
		}
	}
}
