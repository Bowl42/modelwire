package upstream_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	_ "github.com/Bowl42/modelwire/dialect/all"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/upstream"
)

// A catalog target: Bedrock in a region. Each dialect comes with its base URL, the ways it
// authenticates and where the models are listed; the signer is built with the secret when needed.
func ExampleResolve_catalog() {
	cat, _ := embedded.Catalog()
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "amazon", Region: "eu-west-1",
		Endpoint: "runtime_openai"})
	if err != nil {
		panic(err) // an *upstream.Error per problem, joined
	}
	d, _ := u.Dialect("openai.chat_completions")
	fmt.Println(d.BaseURL)
	for _, a := range d.Auth {
		fmt.Println(strings.TrimSpace(a.Kind + " " + a.Service))
	}
	fmt.Println(d.Models.URL)

	signer, _ := d.Signer(d.Auth[1], upstream.Credential{Key: "bedrock-api-key"})
	req, _, _ := chatAPI().NewRequest(context.Background(), smallRequest(), d.Options()...)
	signer.Sign(req)
	fmt.Println(req.URL, req.Header.Get("Authorization"))
	// Output:
	// https://bedrock-runtime.eu-west-1.amazonaws.com/openai/v1
	// aws_sigv4 bedrock
	// bearer
	// https://bedrock.eu-west-1.amazonaws.com/foundation-models
	// https://bedrock-runtime.eu-west-1.amazonaws.com/openai/v1/chat/completions Bearer bedrock-api-key
}

// A relay: one base URL as a user typed it, two dialects, each with its publisher's auth unless
// overridden (the publisher's order is no recommendation: this relay takes only x-api-key for Anthropic).
// The Anthropic dialect's paths carry v1 themselves; the target accepts that correction, which Changes
// lists (without BaseCorrected it is ErrAmbiguousBase, the candidates the corrected and the typed base).
func ExampleResolve_relay() {
	cat, _ := embedded.Catalog()
	u, err := upstream.Resolve(cat, upstream.ManualTarget{
		BaseURL:  "https://relay.example.com/v1/",
		Dialects: []string{"openai.chat_completions", "anthropic.messages"},
		Preset:   upstream.NativeAuth,
		Mode:     upstream.BaseCorrected,
		Auth:     map[string][]catalog.Auth{"anthropic.messages": {{Kind: "header", Name: "x-api-key"}}},
	})
	if err != nil {
		panic(err)
	}
	for _, d := range u.Dialects {
		fmt.Println(d.Name, d.BaseURL, d.Auth[0].Kind, d.Headers)
		for _, c := range d.Changes {
			fmt.Println("  removed", c.Removed+":", c.Reason)
		}
	}
	// Output:
	// openai.chat_completions https://relay.example.com/v1 bearer map[]
	// anthropic.messages https://relay.example.com header map[Anthropic-Version:[2023-06-01]]
	//   removed v1: the dialect's paths start with it
}

func chatAPI() *dialect.Chat {
	api, err := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	if err != nil {
		panic(err)
	}
	return api
}

func smallRequest() *neutral.Request {
	return &neutral.Request{Model: "openai.gpt-oss-120b-1:0", Messages: []neutral.Message{{Role: neutral.RoleUser,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hello"}}}}}
}
