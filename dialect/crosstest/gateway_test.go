package crosstest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/Bowl42/modelwire/dialect/dashscope/audiogeneration"
	"github.com/Bowl42/modelwire/dialect/volcspeech/asrfile"
	"github.com/Bowl42/modelwire/dialect/volcspeech/ttssync"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// End-to-end tests of what a gateway does with the library: net/http on both sides, the library only
// translating bytes and headers.

func testdata(t *testing.T, name string) []byte { return read(t, "testdata/"+name) }

// fakeUpstream is an API speaking one dialect: it answers every request with status and body, and keeps
// what it was sent.
type fakeUpstream struct {
	*httptest.Server
	status      int
	contentType string
	body        []byte
	got         *http.Request
	gotBody     []byte
}

func newUpstream(t *testing.T, status int, contentType string, body []byte) *fakeUpstream {
	u := &fakeUpstream{status: status, contentType: contentType, body: body}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.got = r
		u.gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", u.contentType)
		w.WriteHeader(u.status)
		w.Write(u.body)
	}))
	t.Cleanup(u.Close)
	return u
}

// writeError answers an error in the caller's dialect.
func writeError(w http.ResponseWriter, caller dialect.Dialect, err error) {
	var ie *dialect.InboundError
	if errors.As(err, &ie) && len(ie.Allow) > 0 {
		w.Header().Set("Allow", strings.Join(ie.Allow, ", "))
	}
	status, body := caller.EncodeError(w.Header(), dialect.ErrorOf(err))
	w.WriteHeader(status)
	w.Write(body)
}

// gateway serves one caller dialect and sends every chat request on to one upstream dialect as model,
// writing the answer back in the caller's dialect, flushing whenever nothing more has arrived.
func gateway(t *testing.T, caller, up *dialect.Chat, base string, signer auth.Signer, model string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := caller.Inbound(r)
		if err != nil {
			writeError(w, caller, err)
			return
		}
		in.Credential() // the caller's key is the gateway's to check; the upstream request is built anew
		req, err := in.Decode()
		if err != nil {
			writeError(w, caller, err)
			return
		}
		req.Model = model
		if req.MaxOutputTokens == nil { // the gateway's policy where the upstream dialect requires a bound
			max := 1024
			req.MaxOutputTokens = &max
		}
		ureq, _, err := up.NewRequest(r.Context(), req, dialect.WithBaseURL(base))
		if err != nil {
			writeError(w, caller, err)
			return
		}
		if signer != nil {
			if err := signer.Sign(ureq); err != nil {
				writeError(w, caller, err)
				return
			}
		}
		resp, err := http.DefaultClient.Do(ureq)
		if err != nil {
			writeError(w, caller, err)
			return
		}
		meta := neutral.Meta{RequestID: "req_gateway_1"}
		if !in.Stream() {
			out, err := up.ReadResponse(resp)
			if err != nil {
				writeError(w, caller, err)
				return
			}
			body, _, err := caller.EncodeResponse(w.Header(), out, metadataLoss)
			if err != nil {
				writeError(w, caller, err)
				return
			}
			caller.WriteMeta(w.Header(), meta)
			w.Write(body)
			return
		}
		events := up.ReadStream(resp)
		defer events.Close()
		if !events.Next() {
			writeError(w, caller, events.Err())
			return
		}
		d, err := caller.DescribeStream(req, nil, dialect.WithFraming(in.Framing()))
		if err != nil {
			writeError(w, caller, err)
			return
		}
		caller.ResponseHeader(w.Header(), d)
		caller.WriteMeta(w.Header(), meta)
		w.WriteHeader(http.StatusOK)
		sw := caller.NewStreamWriter(w, d, metadataLoss)
		flush := http.NewResponseController(w).Flush
		for {
			if err := sw.Write(events.Event()); err != nil {
				return // the caller went away: stop reading upstream
			}
			if events.Buffered() == 0 {
				if flush() != nil {
					return
				}
			}
			if !events.Next() {
				break
			}
		}
		if err := events.Err(); err != nil {
			var ne *neutral.Error
			if !errors.As(err, &ne) { // an error event was written as it came
				sw.Write(neutral.Event{Type: neutral.EventError, Error: dialect.ErrorOf(err)})
			}
		}
		sw.Close()
		flush()
	}))
	t.Cleanup(s.Close)
	return s
}

// A caller speaking Anthropic Messages streams through a gateway whose upstream speaks Chat Completions
// (both sides the publishers' documented samples) and gets a correct Messages stream back.
func TestGatewayAnthropicCallerOpenAIUpstreamStream(t *testing.T) {
	up := newUpstream(t, 200, "text/event-stream", testdata(t, "openai_chat_stream_response.sse"))
	gw := gateway(t, chatAPI(t, "anthropic.messages"), chatAPI(t, "openai.chat_completions"), up.URL+"/v1",
		auth.Bearer("upstream-key"), "gpt-6-astra")

	hr, _ := http.NewRequest("POST", gw.URL+"/anthropic/v1/messages", bytes.NewReader(testdata(t, "anthropic_stream_request.json")))
	hr.Header.Set("x-api-key", "caller-key")
	hr.Header.Set("anthropic-version", "2023-06-01")
	hr.Header.Set("content-type", "application/json")
	resp, err := gw.Client().Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("request-id") != "req_gateway_1" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	// The upstream got a Chat Completions stream request at its documented path, with its own key only.
	if up.got.URL.Path != "/v1/chat/completions" || up.got.Header.Get("Authorization") != "Bearer upstream-key" ||
		up.got.Header.Get("X-Api-Key") != "" {
		t.Fatalf("upstream got %s %v", up.got.URL.Path, up.got.Header)
	}
	var sent map[string]any
	if err := json.Unmarshal(up.gotBody, &sent); err != nil || sent["stream"] != true || sent["model"] != "gpt-6-astra" {
		t.Fatalf("upstream body %s", up.gotBody)
	}

	s := chatAPI(t, "anthropic.messages").ReadStream(resp)
	var names []string
	var text strings.Builder
	var stop neutral.StopReason
	for s.Next() {
		e := s.Event()
		names = append(names, s.Raw().Name)
		if e.Type == neutral.EventDelta {
			text.WriteString(e.Delta.Text)
		}
		if e.Type == neutral.EventEnd {
			stop = e.Response.StopReason
		}
	}
	if err := s.Err(); err != nil {
		t.Fatalf("the caller's stream: %v", err)
	}
	if text.String() != "Hello" || stop != neutral.StopEnd {
		t.Fatalf("text %q, stop %q", text.String(), stop)
	}
	if names[0] != "message_start" || names[len(names)-1] != "message_stop" {
		t.Fatalf("events %v", names)
	}
	for _, want := range []string{"content_block_start", "content_block_delta", "content_block_stop", "message_delta"} {
		if !contains(names, want) {
			t.Fatalf("no %s in %v", want, names)
		}
	}
}

// The other way: a Chat Completions caller, an Anthropic upstream; the caller's stream ends with
// data: [DONE].
func TestGatewayOpenAICallerAnthropicUpstreamStream(t *testing.T) {
	up := newUpstream(t, 200, "text/event-stream", testdata(t, "anthropic_stream_response.sse"))
	gw := gateway(t, chatAPI(t, "openai.chat_completions"), chatAPI(t, "anthropic.messages"), up.URL,
		auth.Header{Name: "x-api-key", Key: "k"}, "claude-opus-5-5")
	hr, _ := http.NewRequest("POST", gw.URL+"/v1/chat/completions", bytes.NewReader(testdata(t, "openai_chat_stream_request.json")))
	hr.Header.Set("Authorization", "Bearer caller-key")
	resp, err := gw.Client().Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if up.got == nil || up.got.URL.Path != "/v1/messages" || up.got.Header.Get("X-Api-Key") != "k" ||
		up.got.Header.Get("Anthropic-Version") == "" {
		t.Fatalf("upstream got %s %v", up.got.URL.Path, up.got.Header)
	}
	if resp.StatusCode != 200 || resp.Header.Get("x-request-id") != "req_gateway_1" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	if !bytes.HasSuffix(bytes.TrimSpace(body), []byte("data: [DONE]")) {
		t.Fatalf("no [DONE] terminator:\n%s", body)
	}
	if text := streamText(t, chatAPI(t, "openai.chat_completions"), body); text != "Hello!" {
		t.Fatalf("text %q", text)
	}
}

// A caller of Bedrock's ConverseStream gets AWS event-stream frames.
func TestGatewayBedrockCallerEventStream(t *testing.T) {
	up := newUpstream(t, 200, "text/event-stream", testdata(t, "openai_chat_stream_response.sse"))
	gw := gateway(t, chatAPI(t, "bedrock.converse"), chatAPI(t, "openai.chat_completions"), up.URL+"/v1", nil, "gpt-6-astra")
	hr, _ := http.NewRequest("POST", gw.URL+"/bedrock/model/us.amazon.nova-pro-v1:0/converse-stream", bytes.NewReader(testdata(t, "bedrock_converse_request.json")))
	hr.Header.Set("Authorization", "Bearer bedrock-api-key")
	resp, err := gw.Client().Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/vnd.amazon.eventstream" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	if text := streamText(t, chatAPI(t, "bedrock.converse"), body); text != "Hello" {
		t.Fatalf("text %q", text)
	}
}

// An upstream error status comes back in the caller's dialect, with the status that dialect gives the
// error's kind, and the upstream's Retry-After read into Meta.
func TestGatewayUpstreamError(t *testing.T) {
	oc := chatAPI(t, "openai.chat_completions")
	_, limited := oc.EncodeError(http.Header{}, &neutral.Error{Kind: neutral.ErrRateLimit, Message: "Rate limit reached", Origin: "openai.chat_completions"})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.Header().Set("X-Request-Id", "req_up_1")
		w.Header().Set("X-Ratelimit-Remaining-Requests", "0")
		w.Header().Set("X-Ratelimit-Reset-Requests", "7s")
		w.WriteHeader(429)
		w.Write(limited)
	}))
	defer up.Close()
	// the upstream error as the gateway's client reads it
	req, _, err := oc.NewRequest(context.Background(), &neutral.Request{Model: "m", Messages: hello()}, dialect.WithBaseURL(up.URL+"/v1"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := up.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = oc.ReadResponse(resp)
	var ne *neutral.Error
	if !errors.As(err, &ne) || ne.Kind != neutral.ErrRateLimit || ne.Status != 429 || ne.Meta.RequestID != "req_up_1" ||
		ne.Meta.RetryAfter != 7*time.Second || len(ne.Meta.RateLimits) != 1 || ne.Meta.RateLimits[0].Remaining != 0 {
		t.Fatalf("%v %+v", err, ne)
	}

	gw := gateway(t, chatAPI(t, "anthropic.messages"), oc, up.URL+"/v1", nil, "gpt-6-astra")
	gr, err := gw.Client().Post(gw.URL+"/anthropic/v1/messages", "application/json", bytes.NewReader(testdata(t, "anthropic_stream_request.json")))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(gr.Body)
	gr.Body.Close()
	var e struct {
		Type  string `json:"type"`
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(body, &e); err != nil || gr.StatusCode != 429 || e.Type != "error" || e.Error.Type != "rate_limit_error" {
		t.Fatalf("%d %s", gr.StatusCode, body)
	}
}

// A caller that goes away mid-stream cancels the upstream call: the gateway's write fails and the
// upstream request's context ends.
func TestGatewayCallerDisconnect(t *testing.T) {
	cancelled := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		first, _, _ := bytes.Cut(testdata(t, "openai_chat_stream_response.sse"), []byte("\n\n"))
		w.Write(append(first, "\n\n"...))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(cancelled)
	}))
	defer up.Close()
	gw := gateway(t, chatAPI(t, "anthropic.messages"), chatAPI(t, "openai.chat_completions"), up.URL+"/v1", nil, "gpt-6-astra")
	ctx, cancel := context.WithCancel(context.Background())
	hr, _ := http.NewRequestWithContext(ctx, "POST", gw.URL+"/anthropic/v1/messages", bytes.NewReader(testdata(t, "anthropic_stream_request.json")))
	resp, err := gw.Client().Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	// The first event arrives before the stream ends: it was flushed once nothing more was buffered.
	line := make([]byte, len("event: message_start"))
	if _, err := io.ReadFull(resp.Body, line); err != nil || string(line) != "event: message_start" {
		t.Fatalf("%q, %v", line, err)
	}
	cancel()
	resp.Body.Close()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the upstream call was not cancelled")
	}
}

// A same-dialect gateway forwards the caller's body with only the model renamed, and the answer as it
// came but for the model and a charge in the final usage.
func TestGatewaySameDialectPassthrough(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	up := newUpstream(t, 200, "text/event-stream", testdata(t, "anthropic_stream_response.sse"))
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := a.Inbound(r)
		if err != nil {
			writeError(w, a, err)
			return
		}
		if c, _ := in.Credential(); c.Value != "caller-key" {
			t.Errorf("credential %+v", c)
		}
		body, err := patch.New(patch.Model("claude-upstream")).Request(a, in.Request().Header.Get("Content-Type"), in.Body())
		if err != nil {
			writeError(w, a, err)
			return
		}
		ureq, _ := http.NewRequestWithContext(r.Context(), r.Method, dialect.JoinURL(up.URL, in.Path()), nil)
		body.SetBody(ureq)
		ureq.Header.Set("Anthropic-Version", r.Header.Get("Anthropic-Version"))
		auth.Header{Name: "x-api-key", Key: "upstream-key"}.Sign(ureq)
		resp, err := http.DefaultClient.Do(ureq)
		if err != nil {
			writeError(w, a, err)
			return
		}
		raw := a.ReadRaw(resp, dialect.WithPatch(patch.New(patch.Model(in.Model()))))
		defer raw.Close()
		if in.Stream() {
			d, err := a.DescribeStream(nil, nil, dialect.WithFraming(in.Framing()))
			if err != nil {
				writeError(w, a, err)
				return
			}
			a.ResponseHeader(w.Header(), d)
		} else {
			w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		}
		rw := a.NewRawWriter(w)
		for raw.Next() {
			if raw.Facts().FinalUsage {
				raw.AddUsage(patch.Member{Name: "charge", Value: []byte(`{"amount":"0.01"}`)})
			}
			rw.Write(raw.Event())
		}
		if err := raw.Err(); err != nil {
			t.Error(err)
		}
	}))
	defer gw.Close()
	hr, _ := http.NewRequest("POST", gw.URL+"/anthropic/v1/messages", bytes.NewReader(testdata(t, "anthropic_stream_request.json")))
	hr.Header.Set("x-api-key", "caller-key")
	hr.Header.Set("anthropic-version", "2023-06-01")
	resp, err := gw.Client().Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var sent map[string]any
	if err := json.Unmarshal(up.gotBody, &sent); err != nil || sent["model"] != "claude-upstream" || up.got.Header.Get("X-Api-Key") != "upstream-key" {
		t.Fatalf("upstream got %s %v", up.gotBody, up.got.Header)
	}
	callerModel, _ := json.Marshal(json.RawMessage(testdata(t, "anthropic_stream_request.json")))
	var cm struct{ Model string }
	json.Unmarshal(callerModel, &cm)
	if strings.Count(string(out), `"charge":{"amount":"0.01"}`) != 1 || !regexp.MustCompile(`"model":\s*"`+regexp.QuoteMeta(cm.Model)+`"`).Match(out) {
		t.Fatalf("%s", out)
	}
	if text := streamText(t, a, out); text != "Hello!" {
		t.Fatalf("text %q", text)
	}
}

// A video job: created and polled in the caller's dialect (xAI's documented samples).
func TestGatewayVideoJob(t *testing.T) {
	v, err := dialect.Lookup[*dialect.Videos]("xai.videos")
	if err != nil {
		t.Fatal(err)
	}
	in, err := v.Inbound(httptest.NewRequest("POST", "/xai/v1/videos/generations", bytes.NewReader(testdata(t, "xai_video_request.json"))))
	if err != nil {
		t.Fatal(err)
	}
	req, err := in.Decode()
	if err != nil || in.Op() != dialect.OpRequest || req.Model != "grok-imagine-video-1.5" || !strings.HasPrefix(req.Prompt, "A serene lake") {
		t.Fatalf("%+v %v", req, err)
	}
	started, err := v.ReadResponse(upstream(testdata(t, "xai_video_start_response.json")))
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	body, _, err := v.EncodeResponse(h, started)
	var start map[string]string
	if json.Unmarshal(body, &start); err != nil || start["request_id"] != "a3d1008e-4544-40d4-d075-11527e794e4a" || h.Get("Content-Type") != "application/json" {
		t.Fatalf("%s %v", body, err)
	}

	in, err = v.Inbound(httptest.NewRequest("GET", "/xai/v1/videos/a3d1008e-4544-40d4-d075-11527e794e4a", nil))
	if err != nil || in.Op() != dialect.OpPoll || in.JobID() != "a3d1008e-4544-40d4-d075-11527e794e4a" {
		t.Fatalf("%v %v", in, err)
	}
	done, err := v.ReadResponse(upstream(testdata(t, "xai_video_poll_response.json")))
	if err != nil {
		t.Fatal(err)
	}
	h = http.Header{}
	body, _, err = v.EncodeResponse(h, done)
	if err != nil {
		t.Fatal(err)
	}
	back, err := v.ReadResponse(&http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(body))})
	if err != nil || back.Status != neutral.JobCompleted || len(back.Videos) != 1 || back.Videos[0].Media.URL != done.Videos[0].Media.URL {
		t.Fatalf("%+v %v", back, err)
	}
}

// A cancel is answered in the caller's dialect (MiniMax's documented answer).
func TestGatewayCancelAnswer(t *testing.T) {
	v, err := dialect.Lookup[*dialect.Videos]("minimax.video_v2")
	if err != nil {
		t.Fatal(err)
	}
	in, err := v.Inbound(httptest.NewRequest("DELETE", "/minimax/v2/video_generation/424010985738629", nil))
	if err != nil || in.Op() != dialect.OpCancel || in.JobID() != "424010985738629" {
		t.Fatalf("%v %v", in, err)
	}
	body, err := v.EncodeCancelled(http.Header{}, &neutral.Cancellation{ID: in.JobID(), Done: neutral.CancelCancelled})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil || got["task_id"] != "424010985738629" || got["action"] != "cancelled" || got["status"] != "cancelled" {
		t.Fatalf("%s", body)
	}
}

// The stream flag comes from where the dialect carries it; a Gemini stream asked for without alt=sse is
// answered as one JSON array.
func TestInboundStreamFlagAsTheDialectCarriesIt(t *testing.T) {
	g := chatAPI(t, "google.generate_content")
	body := `{"contents":[{"role":"user","parts":[{"text":"Hello"}]}]}`
	in, err := g.Inbound(httptest.NewRequest("POST", "/gemini/v1beta/models/gemini-3-pro:streamGenerateContent?alt=sse&key=k1", strings.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := in.Credential(); !ok || !in.Stream() || in.Model() != "gemini-3-pro" ||
		c != (neutral.Credential{Kind: "query", In: neutral.InQuery, Name: "key", Value: "k1"}) {
		t.Fatalf("%v %v %+v", in.Stream(), in.Model(), c)
	}
	if in.Request().URL.RawQuery != "alt=sse&key=k1" {
		t.Fatalf("the caller's request was changed: %q", in.Request().URL.RawQuery)
	}
	if strings.Contains(in.Path(), "key=") || in.Path() != "v1beta/models/gemini-3-pro:streamGenerateContent?alt=sse" {
		t.Fatalf("path %q", in.Path())
	}
	in, err = g.Inbound(httptest.NewRequest("POST", "/gemini/v1beta/models/gemini-3-pro:generateContent", strings.NewReader(body)))
	if err != nil || in.Stream() {
		t.Fatalf("%v", err)
	}
	in, err = g.Inbound(httptest.NewRequest("POST", "/gemini/v1beta/models/gemini-3-pro:streamGenerateContent", strings.NewReader(body)))
	if err != nil || !in.Stream() || in.Framing() != neutral.FramingJSONArray {
		t.Fatalf("%v", err)
	}
	h := http.Header{}
	var buf bytes.Buffer
	d, err := g.DescribeStream(&neutral.Request{Stream: true}, nil, dialect.WithFraming(in.Framing()))
	if err != nil {
		t.Fatal(err)
	}
	g.ResponseHeader(h, d)
	sw := g.NewStreamWriter(&buf, d)
	_ = sw.Write(neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{Model: "gemini-3-pro"}})
	_ = sw.Write(neutral.Event{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: neutral.StopEnd}})
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	if ct := h.Get("Content-Type"); ct != "application/json" || !strings.HasPrefix(buf.String(), "[") || !strings.HasSuffix(buf.String(), "]") {
		t.Fatalf("%s: %s", ct, buf.String())
	}
	in, err = chatAPI(t, "openai.chat_completions").Inbound(httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-6-astra","messages":[{"role":"user","content":"Hello!"}],"stream":true}`)))
	if err != nil || !in.Stream() || in.Model() != "gpt-6-astra" {
		t.Fatalf("%v", err)
	}
}

// Requests an API does not serve are refused with the status a router would give; a body naming the model
// twice is refused, since upstream decoders read the last and a first match would disagree.
func TestInboundErrors(t *testing.T) {
	c := chatAPI(t, "openai.chat_completions")
	for _, x := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/v1/nothing", "{}", 404},
		{"GET", "/v1/chat/completions", "", 405},
		{"POST", "/v1/chat/completions", `{"model":"a","messages":[],"model":"b"}`, 400},
		{"POST", "/v1/chat/completions", `{"\u006dodel":"a","messages":[]}`, 400},
		{"POST", "/v1/chat/completions", `not json`, 400},
	} {
		_, err := c.Inbound(httptest.NewRequest(x.method, x.path, strings.NewReader(x.body)))
		var ie *dialect.InboundError
		if !errors.As(err, &ie) || ie.Status != x.status {
			t.Errorf("%s %s %s: want %d, got %v", x.method, x.path, x.body, x.status, err)
			continue
		}
		rec := httptest.NewRecorder()
		writeError(rec, c, err)
		if rec.Code != x.status || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Errorf("%s %s: wrote %d %s", x.method, x.path, rec.Code, rec.Body)
		}
		if x.status == 405 && rec.Header().Get("Allow") != "POST" {
			t.Errorf("Allow %q", rec.Header().Get("Allow"))
		}
	}
	big := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-6-astra","messages":[]}`))
	var ie *dialect.InboundError
	if _, err := c.Inbound(big, dialect.WithMaxBody(8)); !errors.As(err, &ie) || ie.Status != 413 {
		t.Errorf("%v", err)
	}
	// a body that scans but does not decode is answered in the dialect
	in, err := c.Inbound(httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":"x"}`)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.Decode(); err == nil {
		t.Fatal("decoded")
	} else if rec := httptest.NewRecorder(); true {
		writeError(rec, c, err)
		if rec.Code != 400 {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
}

func TestInboundCredentials(t *testing.T) {
	chat := `{"model":"m","messages":[{"role":"user","content":"Hello"}],"max_tokens":16}`
	a := chatAPI(t, "anthropic.messages")
	hr := httptest.NewRequest("POST", "/anthropic/v1/messages", strings.NewReader(chat))
	hr.Header.Set("x-api-key", "sk-ant-1")
	hr.Header.Set("anthropic-version", "2023-06-01")
	in, err := a.Inbound(hr)
	key := neutral.Credential{Kind: "header", In: neutral.InHeader, Name: "X-Api-Key", Value: "sk-ant-1"}
	if c, ok := in.Credential(); err != nil || !ok || c != key {
		t.Fatalf("%+v, %v", c, err)
	}
	// the caller's request is never changed
	if hr.Header.Get("X-Api-Key") != "sk-ant-1" || hr.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("headers %v", hr.Header)
	}
	o := chatAPI(t, "openai.chat_completions")
	for _, x := range []struct{ v, scheme string }{{"Bearer sk-1", "Bearer"}, {"sk-1", ""}, {"bearer sk-1", "bearer"}} {
		hr = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chat))
		hr.Header.Set("Authorization", x.v)
		want := neutral.Credential{Kind: "bearer", In: neutral.InHeader, Name: "Authorization", Scheme: x.scheme, Value: "sk-1"}
		if in, err = o.Inbound(hr); err != nil {
			t.Fatal(err)
		}
		if c, ok := in.Credential(); !ok || c != want {
			t.Fatalf("%s: %+v", x.v, c)
		}
	}
	// A SigV4 signature: the access key and scope are read, the signature is not checked, and the headers
	// it covers stay as they came for the gateway to verify it.
	conv := `{"messages":[{"role":"user","content":[{"text":"Hello"}]}]}`
	hr = httptest.NewRequest("POST", "/bedrock/model/amazon.nova-pro-v1:0/converse", strings.NewReader(conv))
	hr.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(conv)), nil }
	sig := auth.SigV4{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret", SessionToken: "tok", Region: "us-east-1", Service: "bedrock",
		Now: func() time.Time { return time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC) }}
	if err := sig.Sign(hr); err != nil {
		t.Fatal(err)
	}
	signed := hr.Header.Get("Authorization")
	in, err = chatAPI(t, "bedrock.converse").Inbound(hr)
	want := neutral.Credential{Kind: "aws_sigv4", In: neutral.InHeader, Name: "Authorization", Scheme: "AWS4-HMAC-SHA256",
		Value: "AKIDEXAMPLE", Scope: "20261119/us-east-1/bedrock/aws4_request"}
	if c, _ := in.Credential(); err != nil || c != want || in.Model() != "amazon.nova-pro-v1:0" {
		t.Fatalf("%+v, %v", c, err)
	}
	if hr.Header.Get("Authorization") != signed || hr.Header.Get("X-Amz-Security-Token") != "tok" {
		t.Fatal("the signed headers were changed")
	}
	out := hr.Header.Clone()
	in.StripCredentials(out)
	if out.Get("Authorization") != "" || out.Get("X-Amz-Security-Token") != "" || out.Get("X-Amz-Date") == "" {
		t.Fatalf("stripped %v", out)
	}

	// Every credential is discovered, whatever the selection; the default order is a default, and
	// WithAuth changes it; stripping removes them all.
	hr = httptest.NewRequest("POST", "/v1/messages?key=q-1&beta=true", nil)
	hr.Header.Set("Authorization", "Bearer b-1")
	hr.Header.Set("X-Api-Key", "x-1")
	hr.Header.Set("X-Goog-Api-Key", "g-1")
	in, _ = a.Inbound(hr, dialect.WithBody([]byte(chat))) // the body as the caller holds it
	all := in.Credentials()
	if len(all) != 4 || all[0].Value != "b-1" || all[1].Value != "x-1" || all[2].Value != "g-1" || all[3] != (neutral.Credential{Kind: "query", In: neutral.InQuery, Name: "key", Value: "q-1"}) {
		t.Fatalf("%+v", all)
	}
	if c, _ := in.Credential(); c.Value != "b-1" {
		t.Fatalf("default order: %+v", c)
	}
	in, _ = a.Inbound(hr, dialect.WithBody([]byte(chat)), dialect.WithAuth(catalog.Auth{Kind: "header", Name: "x-api-key"}, catalog.Auth{Kind: "bearer"}))
	if c, _ := in.Credential(); c.Value != "x-1" {
		t.Fatalf("WithAuth order: %+v", c)
	}
	out = hr.Header.Clone()
	in.StripCredentials(out)
	if len(out["Authorization"])+len(out["X-Api-Key"])+len(out["X-Goog-Api-Key"]) != 0 || in.Path() != "v1/messages?beta=true" ||
		hr.URL.RawQuery != "key=q-1&beta=true" || hr.Header.Get("X-Api-Key") != "x-1" {
		t.Fatalf("%v %q %q", out, in.Path(), hr.URL.RawQuery)
	}
	// a way the catalog does not use for the dialect is still discovered, and not selected
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	ways := dialect.Auths(cat, "anthropic.messages")
	if len(ways) == 0 {
		t.Fatal("no auth for anthropic.messages")
	}
	hr = httptest.NewRequest("POST", "/anthropic/v1/messages", strings.NewReader(chat))
	hr.Header.Set("X-Goog-Api-Key", "g-1")
	in, _ = a.Inbound(hr, dialect.WithAuth(ways...))
	if c, ok := in.Credential(); ok || len(in.Credentials()) != 1 {
		t.Fatalf("%+v %+v", c, in.Credentials())
	}
}

// Session candidates come from where clients put them, in order, each tagged with its place and kind,
// unbounded; Session picks by the default profile.
func TestInboundSession(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	conv := func(id, in, name string) neutral.Session {
		return neutral.Session{ID: id, In: in, Name: name, Kind: neutral.SessionConversation}
	}
	long := strings.Repeat("x", 257)
	for _, x := range []struct {
		body    string
		headers map[string]string
		want    neutral.Session
		all     []neutral.Session
	}{
		{`{"model":"m","metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"a\",\"session_id\":\"s-21\"}"}}`,
			map[string]string{"X-Claude-Code-Session-Id": "s-21"}, conv("s-21", "body", "metadata.user_id"),
			[]neutral.Session{conv("s-21", "body", "metadata.user_id"), conv("s-21", "header", "X-Claude-Code-Session-Id")}},
		{`{"model":"m","metadata":{"user_id":"user_abc_account_1234_session_9f8e"}}`, nil,
			conv("9f8e", "body", "metadata.user_id"), []neutral.Session{conv("9f8e", "body", "metadata.user_id")}},
		{`{"model":"m","metadata":{"user_id":"u-7"}}`, map[string]string{"Session_id": " codex-1 "},
			conv("codex-1", "header", "Session_id"), []neutral.Session{conv(" codex-1 ", "header", "Session_id")}},
		{`{"model":"m","metadata":{"session_id":"m-1"}}`, map[string]string{"X-Session-Id": "x-1"},
			conv("m-1", "body", "metadata.session_id"), []neutral.Session{conv("m-1", "body", "metadata.session_id"), conv("x-1", "header", "X-Session-Id")}},
		// the default profile passes over an id over 256 bytes; the candidates keep it
		{`{"model":"m"}`, map[string]string{"X-Session-Id": long, "X-Grok-Conv-Id": "g-1"},
			conv("g-1", "header", "X-Grok-Conv-Id"), []neutral.Session{conv(long, "header", "X-Session-Id"), conv("g-1", "header", "X-Grok-Conv-Id")}},
		{`{"model":"m","prompt_cache_key":"pk"}`, nil, neutral.Session{}, []neutral.Session{}}, // not where Messages requests carry one
	} {
		hr := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(x.body))
		for k, v := range x.headers {
			hr.Header.Set(k, v)
		}
		in, err := a.Inbound(hr)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := in.Session()
		if got != x.want || ok != (x.want.ID != "") || !reflect.DeepEqual(in.SessionCandidates(), x.all) {
			t.Errorf("%s: %+v %v %+v", x.body, got, ok, in.SessionCandidates())
		}
	}
	o := chatAPI(t, "openai.responses")
	hr := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"m","input":"hi","prompt_cache_key":"conv-42"}`))
	hr.Header.Set("Conversation_id", "conv-41")
	in, err := o.Inbound(hr)
	if err != nil {
		t.Fatal(err)
	}
	all := in.SessionCandidates()
	if s, _ := in.Session(); s != conv("conv-41", "header", "Conversation_id") || len(all) != 2 ||
		all[1] != (neutral.Session{ID: "conv-42", In: "body", Name: "prompt_cache_key", Kind: neutral.SessionCacheAffinity}) {
		t.Errorf("%+v %+v", s, all)
	}
}

// Betas are every line of the list header, split at commas.
func TestInboundBetas(t *testing.T) {
	hr := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"m"}`))
	hr.Header.Add("anthropic-beta", "a, b")
	hr.Header.Add("anthropic-beta", "c")
	in, err := chatAPI(t, "anthropic.messages").Inbound(hr)
	if err != nil || strings.Join(in.Betas(), " ") != "a b c" {
		t.Fatalf("%v %v", in.Betas(), err)
	}
}

// Every registered API is of a known kind, and every request, poll, result, cancel and list its codec
// renders comes back through its Inbound as the operation it is, with what it names.
func TestEveryDialectRoutesItsOwnRequests(t *testing.T) {
	for _, n := range dialect.Names() {
		t.Run(n, func(t *testing.T) {
			switch {
			case try[neutral.Request, neutral.Response, neutral.Event](t, n, chatRequests()):
			case try[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](t, n, nil):
			case try[neutral.ImageRequest, neutral.PromptRevision, dialect.NoEvent](t, n, nil):
			case try[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](t, n, videoRequests(n)):
			case try[neutral.CountTokensRequest, neutral.CountTokensResponse, dialect.NoEvent](t, n, nil):
			case try[neutral.FileRequest, neutral.FileResponse, dialect.NoEvent](t, n, nil):
			case try[neutral.BatchRequest, neutral.BatchResponse, dialect.NoEvent](t, n, nil):
			case try[neutral.ModelsRequest, neutral.ModelList, dialect.NoEvent](t, n, nil):
			case try[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](t, n, speechRequests(n)):
			case try[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](t, n, transcriptionRequests(n)):
			case try[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](t, n, embeddingRequests()):
			default:
				t.Errorf("%s is an API of no known kind", n)
			}
		})
	}
}

func chatRequests() []*neutral.Request {
	max := 16
	video := []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
		{Type: neutral.PartVideo, Media: &neutral.Media{URL: "s3://bucket/key.mp4", MIMEType: "video/mp4"}},
		{Type: neutral.PartText, Text: "x"}}}}
	var out []*neutral.Request
	for _, m := range [][]neutral.Message{hello(), video} {
		for _, stream := range []bool{false, true} {
			out = append(out, &neutral.Request{Model: "m-1", Messages: m, MaxOutputTokens: &max, Stream: stream})
		}
	}
	return out
}

// speechRequests are a text and a voice, whole and in each framing.
func speechRequests(name string) []*neutral.SpeechRequest {
	voice := &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v-1"}}
	var out []*neutral.SpeechRequest
	for _, s := range []neutral.StreamFraming{"", neutral.FramingRaw, neutral.FramingEvents} {
		r := &neutral.SpeechRequest{Model: "m-1", Text: "x", Voice: voice, Stream: s}
		if name == audiogeneration.Name {
			// it imitates reference clips, taken by URL or bytes, never a voice id
			r.Voice = &neutral.Voice{Reference: &neutral.Media{URL: "https://example.com/ref.wav", MIMEType: "audio/wav"}}
		}
		if name == ttssync.Name {
			// what its wire requires beyond the neutral form: the account's application, a request id, a user
			r.User = "u-1"
			r.Extra.Set(ttssync.Name, "app", json.RawMessage(`{"appid":"a-1","token":"t","cluster":"volcano_tts"}`))
			ttssync.SetRequestID(r, "req-1")
		}
		out = append(out, r)
	}
	return out
}

// transcriptionRequests are mp3 audio inline and by URL, transcribed and translated, whole and streamed.
func transcriptionRequests(name string) []*neutral.TranscriptionRequest {
	mp3 := neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}
	var out []*neutral.TranscriptionRequest
	for _, a := range []neutral.Media{{Data: []byte{0xff, 0xfb, 0x90, 0x64}, Filename: "x.mp3", MIMEType: "audio/mpeg"},
		{URL: "https://example.com/x.mp3", MIMEType: "audio/mpeg"}} {
		for _, task := range []neutral.TranscriptionTask{"", neutral.TaskTranslate} {
			for _, r := range []*neutral.TranscriptionRequest{{Model: "m-1", Audio: a, Input: mp3, Task: task},
				{Model: "m-1", Audio: a, Input: mp3, Task: task, Stream: neutral.FramingEvents}} {
				if name == asrfile.Name {
					asrfile.SetRequestID(r, "task-1") // the task id is the client's (X-Api-Request-Id)
				}
				out = append(out, r)
			}
		}
	}
	return out
}

// embeddingRequests are one text input, with and without the purpose and truncation some APIs require.
func embeddingRequests() []*neutral.EmbeddingRequest {
	in := []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "x"}}}}
	return []*neutral.EmbeddingRequest{{Model: "m-1", Inputs: in}, {Model: "m-1", Inputs: in, Purpose: "document"},
		{Model: "m-1", Inputs: in, Purpose: "document", Truncate: "end"}}
}

func videoRequests(name string) []*neutral.VideoRequest {
	var extra neutral.Extra
	extra.Set(name, "template_id", json.RawMessage(`"x"`))
	return []*neutral.VideoRequest{{Model: "m-1", Prompt: "x", Output: &neutral.Media{URL: "s3://bucket/prefix/"}, Extra: extra}}
}

func hello() []neutral.Message {
	return []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hello"}}}}
}

// metadataLoss is the test gateway's policy for answers it translates: what of an upstream's answer
// describes it rather than answers the caller (the upstream's own stop word, its private fields, an id or
// model the caller's dialect has no place for) may be left out, and so may usage counts the caller's
// dialect requires that the upstream did not state (a Chat Completions stream asked without include_usage
// states none): never written as 0. Content may not.
var metadataLoss = dialect.WithResponseLoss("stop_detail", "foreign_field", "response_field", "usage_unstated")

// try checks the dialect if its API is of the kind; false when it is not.
func try[Req, Resp, E any](t *testing.T, name string, reqs []*Req) bool {
	a, err := dialect.Lookup[*dialect.API[Req, Resp, E]](name)
	if err != nil {
		return false
	}
	requests := 0
	for _, r := range a.Routes() {
		if strings.HasPrefix(r, "request ") {
			requests++
		}
	}
	if requests == 0 {
		t.Errorf("no request route: %v", a.Routes())
	}
	const base = "https://gw.example/mount"
	ctx := context.Background()
	check := func(op dialect.Op, hr *http.Request, err error, stream bool) {
		t.Helper()
		if err != nil {
			if errors.Is(err, errors.ErrUnsupported) {
				return
			}
			t.Errorf("%s: %v", op, err)
			return
		}
		var body io.Reader = http.NoBody
		if hr.GetBody != nil {
			body, _ = hr.GetBody()
		}
		in := httptest.NewRequest(hr.Method, hr.URL.String(), body)
		in.Header = hr.Header.Clone()
		got, err := a.Inbound(in)
		if err != nil {
			t.Errorf("%s %s: %v", hr.Method, hr.URL, err)
			return
		}
		if got.Op() != op {
			t.Errorf("%s %s routed as %s, want %s", hr.Method, hr.URL, got.Op(), op)
		}
		switch op {
		case dialect.OpRequest:
			if got.Model() != "m-1" {
				if r, err := got.Decode(); err != nil || r == nil {
					t.Errorf("%s %s: model %q, %v", hr.Method, hr.URL, got.Model(), err)
				}
			}
			if got.Stream() != stream {
				t.Errorf("%s %s: stream %v", hr.Method, hr.URL, got.Stream())
			}
		case dialect.OpPoll, dialect.OpResult, dialect.OpCancel:
			if got.JobID() != "job-1" {
				t.Errorf("%s %s: job %q", hr.Method, hr.URL, got.JobID())
			}
		}
	}
	rendered := 0
	for _, r := range reqs {
		c, err := a.Check(dialect.NewSnapshot(r))
		if err != nil {
			continue
		}
		var ids []dialect.Action
		for _, is := range c.Encoding {
			if len(is.Actions) > 0 && is.Actions[0].Impact != dialect.ImpactInsertsLimit {
				ids = append(ids, is.Actions[0])
			}
		}
		fixed, err := c.Apply(ids...)
		if err != nil {
			continue
		}
		hr, _, err := a.NewRequest(ctx, fixed, dialect.WithBaseURL(base))
		if err != nil {
			continue // a request the dialect does not take (a stream, a request without video)
		}
		rendered++
		stream := false
		switch x := any(fixed).(type) {
		case *neutral.Request:
			stream = x.Stream && a.Streams()
			for _, is := range c.Encoding {
				if is.Path == "stream" { // a stream flag the dialect has no place for: read it from the path
					stream = strings.Contains(hr.URL.Path, "stream")
				}
			}
		case *neutral.SpeechRequest:
			plain := *x
			plain.Stream = ""
			stream = x.Stream != "" && rendersApart(a, hr, any(&plain).(*Req))
		case *neutral.TranscriptionRequest:
			plain := *x
			plain.Stream = ""
			stream = x.Stream != "" && rendersApart(a, hr, any(&plain).(*Req))
		}
		check(dialect.OpRequest, hr, err, stream)
	}
	if len(reqs) > 0 && rendered == 0 {
		t.Errorf("no request rendered")
	}
	_, isFile := any(a).(*dialect.Files)
	_, isBatch := any(a).(*dialect.Batches)
	if !isFile && !isBatch {
		hr, err := a.NewPoll(ctx, "job-1", dialect.WithBaseURL(base))
		check(dialect.OpPoll, hr, err, false)
		hr, err = a.NewCancel(ctx, "job-1", dialect.WithBaseURL(base))
		check(dialect.OpCancel, hr, err, false)
		hr, err = a.NewList(ctx, nil, dialect.WithBaseURL(base))
		check(dialect.OpList, hr, err, false)
	}
	hr, err := a.NewResult(ctx, "job-1", dialect.WithBaseURL(base))
	check(dialect.OpResult, hr, err, false)
	return true
}

// rendersApart reports whether a request without a stream renders otherwise than hr, its stream form: an
// API whose answer is the same either way (a speech API always answering with the audio's bytes) carries
// no stream flag, and its Inbound cannot read one.
func rendersApart[Req, Resp, E any](a *dialect.API[Req, Resp, E], hr *http.Request, plain *Req) bool {
	h2, _, err := a.NewRequest(context.Background(), plain, dialect.WithBaseURL("https://gw.example/mount"))
	if err != nil {
		return true
	}
	bodyOf := func(r *http.Request) []byte {
		if r.GetBody == nil {
			return nil
		}
		rc, _ := r.GetBody()
		b, _ := io.ReadAll(rc)
		return b
	}
	return h2.URL.String() != hr.URL.String() || !reflect.DeepEqual(h2.Header, hr.Header) || !bytes.Equal(bodyOf(h2), bodyOf(hr))
}

func streamText(t *testing.T, a *dialect.Chat, body []byte) string {
	t.Helper()
	s := a.ReadStream(upstream(body))
	var text strings.Builder
	for s.Next() {
		if e := s.Event(); e.Type == neutral.EventDelta {
			text.WriteString(e.Delta.Text)
		}
	}
	if err := s.Err(); err != nil {
		t.Fatalf("stream: %v\n%q", err, body)
	}
	return text.String()
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Credentials are stripped by where they may come, whatever they hold: a malformed signature, a key that
// does not unescape, a header with a scheme the caller names; schemes are read after spaces or tabs.
func TestInboundCredentialsAdversarial(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	body := dialect.WithBody([]byte(`{"model":"m","messages":[],"max_tokens":1}`))
	hr := httptest.NewRequest("POST", "/v1/messages?key=%zz&beta=true&access%5Ftoken=t", nil)
	hr.Header.Set("Authorization", "AWS4-HMAC-SHA256 SignedHeaders=host, Signature=abc") // no Credential=
	hr.Header.Set("X-Amz-Security-Token", "session")
	hr.Header.Set("X-Security-Token", "sts")
	hr.Header.Set("X-Custom", "Token\tabc")
	in, err := a.Inbound(hr, body)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range in.Credentials() {
		if c.Name == "Authorization" {
			t.Errorf("a signature naming no key is listed: %+v", c)
		}
	}
	out := hr.Header.Clone()
	in.StripCredentials(out)
	for _, n := range []string{"Authorization", "X-Amz-Security-Token", "X-Security-Token"} {
		if out.Get(n) != "" {
			t.Errorf("%s survived stripping", n)
		}
	}
	if in.Path() != "v1/messages?beta=true" {
		t.Errorf("path %q", in.Path())
	}
	if c, ok := in.Credential(); !ok || c.Name != "key" || c.Value != "%zz" {
		t.Errorf("a key that does not unescape: %+v %v", c, ok)
	}

	// a header with the scheme the caller names, after a tab; Bearer after a tab
	in, _ = a.Inbound(hr, body, dialect.WithAuth(catalog.Auth{Kind: "header", Name: "x-custom", Scheme: "Token"}))
	c, ok := in.Credential()
	if want := (neutral.Credential{Kind: "header", In: neutral.InHeader, Name: "X-Custom", Scheme: "Token", Value: "abc"}); !ok || c != want {
		t.Errorf("custom scheme: %+v %v", c, ok)
	}
	out = hr.Header.Clone()
	in.StripCredentials(out)
	// the ways given add their locations; the signature session tokens go whatever the ways
	if out.Get("X-Custom") != "" || out.Get("X-Amz-Security-Token") != "" || out.Get("X-Security-Token") != "" {
		t.Errorf("stripped: %v", out)
	}
	tab := httptest.NewRequest("POST", "/v1/messages", nil)
	tab.Header.Set("Authorization", "Bearer\t secret")
	in, _ = a.Inbound(tab, body)
	if c, _ := in.Credential(); c.Kind != "bearer" || c.Value != "secret" || c.Scheme != "Bearer" {
		t.Errorf("Bearer and a tab: %+v", c)
	}
}
