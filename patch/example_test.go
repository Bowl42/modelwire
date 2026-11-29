package patch_test

import (
	"fmt"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/patch"
)

// A response body forwarded in its own dialect: the model renamed, a member the gateway does not
// pass removed from the usage, its own added; nothing else of the body changes, bytes included.
func ExamplePatch_Body() {
	p := patch.New(
		patch.Model("served-model"),
		patch.Delete(patch.Usage, "cost"),
		patch.Set(patch.Usage, "charge", []byte(`"0.0001"`)),
	)
	body := []byte(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4,"cost":0.00002}}`)
	var buf []byte // reused from body to body
	out, err := p.Body(chat.Completions, buf, body)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out))
	// Output:
	// {"id":"c1","object":"chat.completion","model":"served-model","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4,"charge":"0.0001"}}
}

// A caller's request forwarded in its own dialect: the model as the upstream names it, spliced rather
// than copied (Spliced.SetBody makes it an *http.Request's body).
func ExamplePatch_Request() {
	p := patch.New(patch.Model("upstream-model"), patch.Delete(patch.Request, "user"))
	body := []byte(`{"model":"gateway-model","user":"u-1","messages":[{"role":"user","content":"Hi"}]}`)
	s, err := p.Request(chat.Completions, "application/json", body)
	if err != nil {
		panic(err)
	}
	out, err := s.AppendTo(nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out), s.Len())
	// Output:
	// {"model":"upstream-model","messages":[{"role":"user","content":"Hi"}]} 70
}
