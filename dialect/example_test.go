package dialect_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/images"
	"github.com/Bowl42/modelwire/dialect/openrouter"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// upstream stands in for a provider: it answers every request with body, as contentType.
func upstream(contentType string, header http.Header, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range header {
			w.Header()[k] = v
		}
		w.Header().Set("Content-Type", contentType)
		io.WriteString(w, body)
	}))
}

// Calling an upstream: render the request, sign it, send it with your own client, read the answer
// and what its headers say.
func Example_outbound() {
	up := upstream("application/json", http.Header{"X-Request-Id": {"req_123"}, "X-Ratelimit-Remaining-Requests": {"59"}},
		`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-6-sol","choices":[{"index":0,`+
			`"message":{"role":"assistant","content":"Hello!"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`)
	defer up.Close()

	nreq := &neutral.Request{Model: "gpt-6-sol", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Say hello"}}}}}
	req, notes, err := chat.Completions.NewRequest(context.Background(), nreq, dialect.WithBaseURL(up.URL+"/v1"))
	if err != nil {
		panic(err)
	}
	if err := auth.Bearer("sk-example").Sign(req); err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	meta := chat.Completions.Meta(resp.Header)
	out, err := chat.Completions.ReadResponse(resp) // an error status is a *neutral.Error
	if err != nil {
		panic(err)
	}
	fmt.Println(req.URL.Path, len(notes), "notes")
	fmt.Println(out.Parts[0].Text, out.StopReason, out.Usage.InputTokens, out.Usage.OutputTokens)
	fmt.Println(meta.RequestID, meta.RateLimits[0].Name, meta.RateLimits[0].Remaining)
	// Output:
	// /v1/chat/completions 0 notes
	// Hello! end 9 2
	// req_123 requests 59
}

// Serving a caller: read its request without decoding it, then decode it only to cross dialects.
func Example_inbound() {
	body := `{"model":"claude-opus-5-5","max_tokens":256,"stream":true,` +
		`"metadata":{"user_id":"{\"device_id\":\"d1\",\"session_id\":\"5d3b6a4e-1f2a-4b3c-8d5e-6f7a8b9c0d1e\"}"},` +
		`"messages":[{"role":"user","content":"Hi"}]}`
	r := httptest.NewRequest("POST", "https://gateway.example/anthropic/v1/messages", strings.NewReader(body))
	r.Header.Set("X-Api-Key", "caller-key")
	r.Header.Set("Anthropic-Beta", "interleaved-thinking-2025-05-14")

	in, err := anthropic.Messages.Inbound(r)
	if err != nil {
		panic(err) // a *dialect.InboundError: write it with EncodeError(dialect.ErrorOf(err))
	}
	cred, _ := in.Credential() // the default selection; in.Credentials() lists every one
	fmt.Println(in.Op(), in.Model(), in.Stream(), in.Path())
	fmt.Println(cred.Kind, cred.Name, cred.Value, r.Header.Get("X-Api-Key")) // the request is not changed

	out := r.Header.Clone() // headers to send on: the caller's credentials never among them
	in.StripCredentials(out)
	fmt.Println(out.Get("X-Api-Key") == "")

	for _, c := range in.SessionCandidates() { // every candidate, unbounded: the gateway picks and bounds
		fmt.Println(c.Kind, c.In, c.Name, c.ID)
	}
	fmt.Println(in.Betas())

	req, err := in.Decode() // the neutral request, for another dialect's NewRequest
	if err != nil {
		panic(err)
	}
	fmt.Println(req.Messages[0].Parts[0].Text, *req.MaxOutputTokens)
	// Output:
	// request claude-opus-5-5 true v1/messages
	// header X-Api-Key caller-key caller-key
	// true
	// conversation body metadata.user_id 5d3b6a4e-1f2a-4b3c-8d5e-6f7a8b9c0d1e
	// [interleaved-thinking-2025-05-14]
	// Hi 256
}

// Forwarding a stream in its own dialect: each wire event is scanned once, its facts observed on its
// bytes as they came (the model the upstream named, its error, its usage), and patched as it is read;
// the gateway adds its charge to the final usage, writes each event and flushes whenever the next event
// is not at hand already.
func Example_passthrough() {
	up := upstream("text/event-stream", nil,
		`data: {"id":"gen-17","object":"chat.completion.chunk","model":"vendor/model-x","provider":"Vendor","choices":[{"index":0,"delta":{"role":"assistant","reasoning":"Think."},"finish_reason":null}]}`+"\n\n"+
			`data: {"id":"gen-17","object":"chat.completion.chunk","model":"vendor/model-x","provider":"Vendor","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}`+"\n\n"+
			`data: {"id":"gen-17","object":"chat.completion.chunk","model":"vendor/model-x","provider":"Vendor","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`+"\n\n"+
			"data: [DONE]\n\n")
	defer up.Close()
	resp, err := http.Get(up.URL)
	if err != nil {
		panic(err)
	}

	p := patch.New(
		patch.Model("model-x"),                        // the model as the gateway names it
		patch.ID(openrouter.IDs{Prefix: "chatcmpl-"}), // ids that do not name the relay
		openrouter.Unstamp(),                          // no provider member
		patch.MirrorReasoning(),                       // reasoning in every member clients read it from
	)
	var w bytes.Buffer // the gateway's ResponseWriter
	raw := chat.Completions.ReadRaw(resp, dialect.WithPatch(p))
	defer raw.Close()
	rw := chat.Completions.NewRawWriter(&w)
	flushes := 0
	for raw.Next() {
		f := raw.Facts()
		if f.Error != nil {
			// the upstream's own error, not sanitised: the gateway decides what the caller sees
			fmt.Println("upstream error:", f.Error.Kind, f.Error.Reason)
			break
		}
		if f.Model != nil {
			fmt.Printf("upstream model %s\n", f.Model) // before the patch renamed it
		}
		if f.FinalUsage {
			if err := raw.AddUsage(patch.Member{Name: "charge", Value: []byte(`"0.000042"`)}); err != nil {
				panic(err)
			}
		}
		if f.Answer {
			fmt.Println("answer starts")
		}
		if err := rw.Write(raw.Event()); err != nil {
			panic(err)
		}
		if !raw.Ready() {
			flushes++ // http.NewResponseController(w).Flush(): the next Next may wait for the network
		}
	}
	flushes++ // and once at the end
	if err := raw.Err(); err != nil {
		panic(err) // wraps dialect.ErrTruncated when the upstream cut the stream
	}
	u := raw.Usage()
	fmt.Println(u.InputTokens, u.OutputTokens, raw.UsageStatus(), flushes) // the stream came in one read
	fmt.Print(w.String())
	// Output:
	// upstream model vendor/model-x
	// upstream model vendor/model-x
	// answer starts
	// upstream model vendor/model-x
	// 5 3 reported 1
	// data: {"id":"chatcmpl-17","object":"chat.completion.chunk","model":"model-x","choices":[{"index":0,"delta":{"role":"assistant","reasoning":"Think.","reasoning_content":"Think.","reasoning_details":[{"type":"reasoning.text","text":"Think."}]},"finish_reason":null}]}
	//
	// data: {"id":"chatcmpl-17","object":"chat.completion.chunk","model":"model-x","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}
	//
	// data: {"id":"chatcmpl-17","object":"chat.completion.chunk","model":"model-x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8,"charge":"0.000042"}}
	//
	// data: [DONE]
}

// Crossing dialects: a caller speaking Anthropic Messages served by an OpenAI-compatible upstream, its
// stream decoded and written again in the caller's dialect.
func Example_crossDialect() {
	up := upstream("text/event-stream", nil,
		`data: {"id":"c1","object":"chat.completion.chunk","model":"gpt-6-sol","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello"},"finish_reason":null}]}`+"\n\n"+
			`data: {"id":"c1","object":"chat.completion.chunk","model":"gpt-6-sol","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`+"\n\n"+
			"data: [DONE]\n\n")
	defer up.Close()

	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(
		`{"model":"gpt-6-sol","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Hi"}]}`))
	in, err := anthropic.Messages.Inbound(r)
	if err != nil {
		panic(err)
	}
	nreq, err := in.Decode()
	if err != nil {
		panic(err)
	}
	req, _, err := chat.Completions.NewRequest(r.Context(), nreq, dialect.WithBaseURL(up.URL))
	if err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	s := chat.Completions.ReadStream(resp, dialect.ForRequest(nreq))
	defer s.Close()

	// the stream the caller gets is resolved once, and the headers and the writer both follow it
	d, err := anthropic.Messages.DescribeStream(nreq, nil)
	if err != nil {
		panic(err)
	}
	w := httptest.NewRecorder()
	anthropic.Messages.ResponseHeader(w.Header(), d)
	// the gateway allows, before writing, what of the answer may be lost in the caller's dialect: here
	// the upstream's own word for why it stopped (the stop reason itself is written), and the usage
	// counts Messages' message_start requires: a Chat Completions upstream states its usage only at the
	// end, so they are not known at the start (left out, never written as 0)
	sw := anthropic.Messages.NewStreamWriter(w, d, dialect.WithResponseLoss("stop_detail", "usage_unstated"))
	for s.Next() {
		if err := sw.Write(s.Event()); err != nil {
			panic(err)
		}
	}
	if err := s.Err(); err != nil {
		panic(err)
	}
	if err := sw.Close(); err != nil {
		panic(err)
	}
	fmt.Println(w.Header().Get("Content-Type"))
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if strings.HasPrefix(line, "event: ") {
			fmt.Println(line)
		}
	}
	// Output:
	// text/event-stream
	// event: message_start
	// event: content_block_start
	// event: content_block_delta
	// event: content_block_stop
	// event: message_delta
	// event: message_stop
}

// Checking a request against a target before sending it: the library diagnoses, the caller decides, the
// library applies. Here the request carries a field only Chat Completions takes, which the Messages API
// has no place for: an issue of the dialect's own (Encoding), which NewRequest refuses until the caller
// takes the action that removes it. Check and Apply never change the request given.
func ExampleAPI_Check() {
	temp, max := 0.2, 256
	req := &neutral.Request{Model: "m", Temperature: &temp, MaxOutputTokens: &max, Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}}
	req.Extra.Set("openai.chat_completions", "logprobs", []byte("true"))
	ctx, base := context.Background(), dialect.WithBaseURL("https://api.anthropic.com")

	var refused *dialect.IssueError
	if _, _, err := anthropic.Messages.NewRequest(ctx, req, base); errors.As(err, &refused) {
		fmt.Println("refused:", refused.Issues[0].Code, refused.Issues[0].Path)
	}

	checked, err := anthropic.Messages.Check(dialect.NewSnapshot(req))
	if err != nil {
		panic(err)
	}
	var chosen []dialect.Action
	for _, is := range checked.Encoding {
		fmt.Println(is.Kind, is.Scope, is.Code, is.Path)
		if is.Code == "foreign_field" { // the caller's policy: another API's fields may go
			chosen = append(chosen, is.Actions[0])
		}
	}
	fixed, err := checked.Apply(chosen...)
	if err != nil {
		panic(err)
	}
	hr, notes, err := anthropic.Messages.NewRequest(ctx, fixed, base)
	if err != nil {
		panic(err)
	}
	fmt.Println(hr.URL, len(notes), len(req.Extra), len(fixed.Extra))
	// Output:
	// refused: foreign_field extra[openai.chat_completions][logprobs]
	// unrepresentable dialect foreign_field extra[openai.chat_completions][logprobs]
	// https://api.anthropic.com/v1/messages 0 1 0
}

// A dialect looked up by its catalog name, as a gateway's routing table names it.
func ExampleLookup() {
	api, err := dialect.Lookup[*dialect.Chat]("anthropic.messages")
	if err != nil {
		panic(err)
	}
	h := http.Header{}
	status, body := api.EncodeError(h, &neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down"})
	fmt.Println(api.Name(), status, h.Get("Content-Type"))
	fmt.Println(string(body))
	// Output:
	// anthropic.messages 429 application/json
	// {"error":{"message":"slow down","type":"rate_limit_error"},"type":"error"}
}

// An image response read as it arrives: each image's bytes decoded from base64 while read, never held
// whole.
func ExampleAPI_ReadImages() {
	up := upstream("application/json", nil,
		`{"created":1,"data":[{"b64_json":"aGVsbG8=","revised_prompt":"a greeting"}],"usage":{"input_tokens":5,"output_tokens":10,"total_tokens":15}}`)
	defer up.Close()
	req, _, err := images.Generations.NewRequest(context.Background(),
		&neutral.ImageRequest{Model: "gpt-image-2", Prompt: "hello"}, dialect.WithBaseURL(up.URL+"/v1"))
	if err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	b, err := images.Generations.ReadImages(resp)
	if err != nil {
		panic(err)
	}
	defer b.Close()
	for b.Next() {
		data, _ := io.ReadAll(b.Image())
		fmt.Println(b.Index(), string(data))
	}
	if err := b.Err(); err != nil {
		panic(err)
	}
	rest, err := b.Response()
	if err != nil {
		panic(err)
	}
	fmt.Println(len(rest.Images), rest.Images[0].Media.Data == nil, rest.Images[0].RevisedPrompt)
	// Output:
	// 0 hello
	// 1 true a greeting
}
