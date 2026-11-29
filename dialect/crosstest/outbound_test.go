package crosstest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// Calling upstreams with net/http and the library: requests rendered and signed, answers read, errors
// as neutral errors, streams to their end, jobs polled.

func opusRequest() *neutral.Request {
	max := 1024
	return &neutral.Request{Model: "claude-opus-4-6", MaxOutputTokens: &max, Messages: hello()}
}

// send signs and sends a request.
func send(t *testing.T, hr *http.Request, err error, s auth.Signer) *http.Response {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if s != nil {
		if err := s.Sign(hr); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestOutboundRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(body, &b)
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" ||
			r.Header.Get("X-Call") != "call" || b["stream"] != nil || int64(len(body)) != r.ContentLength {
			t.Errorf("request %s %v %s", r.URL, r.Header, body)
		}
		w.Header().Set("request-id", "req_1")
		_, _ = w.Write(testdata(t, "anthropic_response.json"))
	}))
	defer srv.Close()
	a := chatAPI(t, "anthropic.messages")
	hr, _, err := a.NewRequest(context.Background(), opusRequest(), dialect.WithBaseURL(srv.URL+"/"), dialect.WithHeader("X-Call", "call"))
	resp := send(t, hr, err, auth.Header{Name: "x-api-key", Key: "k"})
	if a.Meta(resp.Header).RequestID != "req_1" {
		t.Errorf("%v", resp.Header)
	}
	out, err := a.ReadResponse(resp)
	if err != nil || len(out.Parts) != 3 || out.StopReason != neutral.StopToolCall {
		t.Fatalf("%+v %v", out, err)
	}
}

// A model's facts against a request are Check's to report; NewRequest renders what it is given, and
// refuses only what the dialect's format cannot carry.
func TestOutboundModelIssues(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("claude-opus-4-6")
	if !ok {
		t.Fatal("no model")
	}
	a := chatAPI(t, "anthropic.messages")
	req := opusRequest()
	req.Thinking = &neutral.Thinking{Display: "no-such-display"} // the catalog lists the model's displays
	c, err := a.Check(dialect.NewSnapshot(req), dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	var act dialect.Action
	for _, is := range c.Compatibility {
		if is.Path == "thinking.display" && is.Code == "thinking_display_unsupported" {
			act = is.Actions[0]
		}
	}
	if act.ID == "" {
		t.Fatalf("issues %v", c.Issues())
	}
	fixed, err := c.Apply(act)
	if err != nil || fixed.Thinking.Display != "" || req.Thinking.Display == "" {
		t.Fatalf("applied: %v", err)
	}
	if _, _, err := a.NewRequest(context.Background(), fixed, dialect.WithBaseURL("https://api.anthropic.com"), dialect.WithModel(m)); err != nil {
		t.Fatal(err)
	}
}

// An error status is a *neutral.Error, from a whole answer and from a stream alike, with its Meta.
func TestOutboundHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("request-id", "req_2")
		w.WriteHeader(529)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))
	}))
	defer srv.Close()
	a := chatAPI(t, "anthropic.messages")
	for _, stream := range []bool{false, true} {
		req := opusRequest()
		req.Stream = stream
		hr, _, err := a.NewRequest(context.Background(), req, dialect.WithBaseURL(srv.URL))
		resp := send(t, hr, err, nil)
		if stream {
			s := a.ReadStream(resp)
			if s.Next() {
				t.Fatal("an event from an error status")
			}
			err = s.Err()
		} else {
			_, err = a.ReadResponse(resp)
		}
		var ne *neutral.Error
		if !errors.As(err, &ne) || ne.Status != 529 || ne.Kind != neutral.ErrOverloaded || ne.Meta.RequestID != "req_2" {
			t.Errorf("stream %v: %v %+v", stream, err, ne)
		}
	}
}

func TestOutboundTransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	hr, _, err := chatAPI(t, "anthropic.messages").NewRequest(ctx, opusRequest(), dialect.WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = http.DefaultClient.Do(hr)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v", err)
	}
	if e := dialect.ErrorOf(err); e.Kind != neutral.ErrTimeout {
		t.Errorf("%+v", e)
	}
}

func TestOutboundStream(t *testing.T) {
	stream := testdata(t, "anthropic_stream.sse")
	cut := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &b)
		if b["stream"] != true {
			t.Errorf("not a stream request: %s", body)
		}
		w.Header().Set("content-type", "text/event-stream")
		if cut {
			_, _ = w.Write(stream[:len(stream)/2])
			return
		}
		_, _ = w.Write(stream)
	}))
	defer srv.Close()
	a := chatAPI(t, "anthropic.messages")
	req := opusRequest()
	req.Stream = true
	hr, _, err := a.NewRequest(context.Background(), req, dialect.WithBaseURL(srv.URL))
	s := a.ReadStream(send(t, hr, err, nil))
	defer s.Close()
	var acc neutral.Accumulator
	first := true
	for s.Next() {
		if first && (s.Raw().Name != "message_start" || !strings.Contains(string(s.Raw().Data), `"message_start"`)) {
			t.Errorf("raw %q %s", s.Raw().Name, s.Raw().Data)
		}
		first = false
		if err := acc.Add(s.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if r, er := acc.Response(); er != nil || r.StopReason == "" {
		t.Errorf("%+v %v", r, er)
	}

	cut = true
	hr, _, err = a.NewRequest(context.Background(), req, dialect.WithBaseURL(srv.URL))
	s = a.ReadStream(send(t, hr, err, nil))
	defer s.Close()
	for s.Next() {
	}
	if err := s.Err(); !errors.Is(err, dialect.ErrTruncated) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a cut stream ends in %v", err)
	}
}

func TestOutboundBedrock(t *testing.T) {
	model := "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.example"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := r.Header.Get("Authorization")
		if !strings.HasPrefix(a, "AWS4-HMAC-SHA256 Credential=AKID/") || !strings.Contains(a, "/us-east-1/bedrock/aws4_request") ||
			r.Header.Get("X-Amz-Security-Token") != "tok" || r.Header.Get("X-Amz-Date") == "" {
			t.Errorf("auth %v", r.Header)
		}
		if r.URL.EscapedPath() != "/model/arn:aws:bedrock:us-east-1:123456789012:inference-profile%2Fus.anthropic.example/converse" {
			t.Errorf("path %s", r.URL.EscapedPath())
		}
		if r.Header.Get("x-fail") != "" {
			w.Header().Set("x-amzn-errortype", "ThrottlingException:http://internal.amazon.com/coral/com.amazon.bedrock/")
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"message":"Too many requests, please wait before trying again."}`))
			return
		}
		_, _ = w.Write(testdata(t, "converse_response.json"))
	}))
	defer srv.Close()
	signer := auth.SigV4{AccessKeyID: "AKID", SecretAccessKey: "secret", SessionToken: "tok", Region: "us-east-1", Service: "bedrock"}
	a := chatAPI(t, "bedrock.converse")
	req := opusRequest()
	req.Model = model
	hr, _, err := a.NewRequest(context.Background(), req, dialect.WithBaseURL(srv.URL))
	out, err := a.ReadResponse(send(t, hr, err, signer))
	if err != nil || out.Usage == nil || out.Usage.InputTokens != 30 {
		t.Fatalf("%+v %v", out, err)
	}
	hr, _, err = a.NewRequest(context.Background(), req, dialect.WithBaseURL(srv.URL), dialect.WithHeader("x-fail", "1"))
	_, err = a.ReadResponse(send(t, hr, err, signer))
	var ne *neutral.Error
	if !errors.As(err, &ne) || ne.Kind != neutral.ErrRateLimit || ne.Type != "ThrottlingException" {
		t.Errorf("error %v", err)
	}
}

func TestOutboundJobs(t *testing.T) {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			_, _ = w.Write(testdata(t, "openrouter_video_start.json"))
		case strings.HasSuffix(r.URL.Path, "/content"):
			if r.URL.Query().Get("index") == "1" {
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"error":{"message":"no such output","code":404}}`))
				return
			}
			w.Header().Set("content-type", "video/mp4")
			_, _ = w.Write([]byte("mp4 bytes"))
		default:
			polls++
			if polls < 3 {
				_, _ = w.Write(testdata(t, "openrouter_video_start.json"))
				return
			}
			_, _ = w.Write(testdata(t, "openrouter_video_poll.json"))
		}
	}))
	defer srv.Close()
	v, err := dialect.Lookup[*dialect.Videos]("openrouter.videos")
	if err != nil {
		t.Fatal(err)
	}
	base, key := dialect.WithBaseURL(srv.URL), auth.Bearer("k")
	hr, _, err := v.NewRequest(context.Background(), &neutral.VideoRequest{Model: "google/veo-3.1", Prompt: "a cat"}, base)
	start, err := v.ReadResponse(send(t, hr, err, key))
	if err != nil || start.Status != neutral.JobPending {
		t.Fatalf("%+v %v", start, err)
	}
	job := start
	for n := 1; job.Status != neutral.JobCompleted; n++ {
		if n > 5 {
			t.Fatal("the job never ended")
		}
		hr, err := v.NewPoll(context.Background(), start.ID, base)
		if job, err = v.ReadResponse(send(t, hr, err, key)); err != nil {
			t.Fatal(err)
		}
	}
	if polls != 3 {
		t.Fatalf("%d polls", polls)
	}
	hr, err = v.NewContent(context.Background(), "job-abc123", 0, base)
	resp := send(t, hr, err, key)
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(data) != "mp4 bytes" || resp.Header.Get("Content-Type") != "video/mp4" || !strings.HasSuffix(hr.URL.Path, "/content") {
		t.Errorf("content %s %v", data, resp.Header)
	}
	hr, err = v.NewContent(context.Background(), "job-abc123", 1, base)
	if resp = send(t, hr, err, key); resp.StatusCode != 404 || v.ReadError(resp).Status != 404 {
		t.Errorf("missing content: %d", resp.StatusCode)
	}
}

func TestOutboundCancelAndList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "DELETE" && r.URL.Path == "/v2/video_generation/t1":
			_, _ = w.Write([]byte(`{"task_id":"t1","action":"cancelled","status":"cancelled"}`))
		case r.Method == "DELETE":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"bad_request_error","message":"task is running (2013)","http_code":"400"}}`))
		case r.URL.Path == "/v2/query/video_generation" && r.URL.Query().Get("filter.status") == "queued":
			_, _ = w.Write([]byte(`{"items":[{"id":"t1","model":"MiniMax-H3","status":"queued","created_at":1785225940}],"total":1}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	v, err := dialect.Lookup[*dialect.Videos]("minimax.video_v2")
	if err != nil {
		t.Fatal(err)
	}
	base, key := dialect.WithBaseURL(srv.URL), auth.Bearer("k")
	hr, err := v.NewCancel(context.Background(), "t1", base)
	if c, err := v.ReadCancelled(send(t, hr, err, key)); err != nil || c.ID != "t1" || c.Done != neutral.CancelCancelled {
		t.Fatal(c, err)
	}
	hr, err = v.NewCancel(context.Background(), "t2", base)
	var ne *neutral.Error
	if _, err := v.ReadCancelled(send(t, hr, err, key)); !errors.As(err, &ne) || ne.Code != "2013" {
		t.Error(err)
	}
	hr, err = v.NewList(context.Background(), &neutral.JobQuery{Status: neutral.JobPending}, base)
	if p, err := v.ReadJobs(send(t, hr, err, key)); err != nil || len(p.Jobs) != 1 || p.Jobs[0].ID != "t1" {
		t.Fatal(p, err)
	}
}

// A fal queue job end to end: submit (Authorization: Key), poll the status until COMPLETED, then read the
// result; a failed job's result answers with the model's error.
func TestOutboundFalQueueResult(t *testing.T) {
	var srv *httptest.Server
	polls := 0
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Key k" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"detail":"No valid key"}`)
			return
		}
		base := srv.URL + "/fal-ai/veo3.1/requests/r1"
		urls := fmt.Sprintf(`"response_url":%q,"status_url":%q,"cancel_url":%q`, base, base+"/status", base+"/cancel")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/fal-ai/veo3.1/first-last-frame-to-video":
			fmt.Fprintf(w, `{"status":"IN_QUEUE","request_id":"r1",%s,"queue_position":0}`, urls)
		case r.Method == "GET" && r.URL.Path == "/fal-ai/veo3.1/requests/r1/status":
			polls++
			if polls < 2 {
				w.WriteHeader(202)
				fmt.Fprintf(w, `{"status":"IN_PROGRESS","request_id":"r1",%s}`, urls)
				return
			}
			fmt.Fprintf(w, `{"status":"COMPLETED","request_id":"r1",%s,"metrics":{"inference_time":40}}`, urls)
		case r.Method == "GET" && r.URL.Path == "/fal-ai/veo3.1/requests/r1":
			w.Header().Set("X-Fal-Billable-Units", "8")
			fmt.Fprint(w, `{"video":{"url":"https://v3b.fal.media/files/b/x/out.mp4"}}`)
		case r.Method == "GET" && r.URL.Path == "/fal-ai/veo3.1/requests/r2":
			w.WriteHeader(422)
			fmt.Fprint(w, `{"detail":[{"loc":["body","prompt"],"msg":"blocked by the content policy","type":"content_policy_violation"}]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	v, err := dialect.Lookup[*dialect.Videos]("fal.queue_videos")
	if err != nil {
		t.Fatal(err)
	}
	base, key := dialect.WithBaseURL(srv.URL), auth.Header{Name: "Authorization", Scheme: "Key", Key: "k"}
	s := 8.0
	hr, _, err := v.NewRequest(context.Background(), &neutral.VideoRequest{Model: "fal-ai/veo3.1/first-last-frame-to-video", Prompt: "p", Seconds: &s}, base)
	start, err := v.ReadResponse(send(t, hr, err, key))
	if err != nil {
		t.Fatal(err)
	}
	// The status URLs the test server wrote are under its own host; the id is their path all the same.
	id := start.ID
	if id != "fal-ai/veo3.1/requests/r1" || start.Status != neutral.JobPending {
		t.Fatalf("%+v", start)
	}
	job := start
	for job.Status != neutral.JobCompleted && job.Status != neutral.JobFailed {
		hr, err := v.NewPoll(context.Background(), id, base)
		if job, err = v.ReadResponse(send(t, hr, err, key)); err != nil {
			t.Fatal(err)
		}
	}
	if job.Status != neutral.JobCompleted || len(job.Videos) != 0 || polls != 2 {
		t.Fatal(job, polls)
	}
	hr, err = v.NewResult(context.Background(), id, base)
	res, err := v.ReadResponse(send(t, hr, err, key))
	if err != nil || len(res.Videos) != 1 || res.Usage.Units["billing_units"] != "8" {
		t.Fatal(res, err)
	}
	hr, err = v.NewResult(context.Background(), "fal-ai/veo3.1/requests/r2", base)
	var ne *neutral.Error
	if _, err := v.ReadResponse(send(t, hr, err, key)); !errors.As(err, &ne) || ne.Kind != neutral.ErrInvalidRequest || ne.Param != "prompt" {
		t.Error(err)
	}
}
