// Package ai21jamba is the codec of AI21 Labs Jamba bodies on Amazon Bedrock InvokeModel
// (bedrock.ai21_jamba).
//
// The request is read from https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-jamba.html
// (checked 2026-11-18): a chat body {messages, n, max_tokens, temperature, top_p, stop,
// frequency_penalty, presence_penalty}, each message {role (system, user, assistant), content}; the page's
// Jamba 1.5 Large example is the body without model and stream. That is a Chat Completions request
// without model and stream, which the openai.chat_completions codec renders and reads; fields it does
// not model (n) travel in its Extra.
//
// The page gives no response sample: for the response body it sends to AI21's Jamba API reference,
// whose Chat response page (https://docs.ai21.com/reference/jamba-api-response, checked 2026-11-18)
// lists the members of a non-streamed response, with no JSON sample: id; choices, each {index, message
// {role, content, tool_calls}, finish_reason (stop, length)}; usage {prompt_tokens, completion_tokens,
// total_tokens}. The chat codec reads that as a chat completion object; written back, the body keeps the
// listed members only (and members the decoded body carried that the codec does not model), not the
// members a chat completion object adds (object, created, model, logprobs, refusal, annotations).
//
// The AWS page names InvokeModelWithResponseStream but documents no chunk format on Bedrock (AI21's
// page describes server-sent events of its own API), so the dialect has no stream here: its API does not stream (Streams is false).
package ai21jamba

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "bedrock.ai21_jamba"

// codec is the bedrock.ai21_jamba codec.
var codec = runtime.CompletionBodies{Dialect: Name, Answer: answer,
	AnswerWrites: []string{"id", "usage.input_tokens", "usage.output_tokens"},
	AnswerParts:  []neutral.PartType{neutral.PartText, neutral.PartToolCall}}

// Jamba is AI21 Jamba bodies on Bedrock (bedrock.ai21_jamba).
var Jamba = apis.New[neutral.Request, neutral.Response, neutral.Event](codec)

var _ wire.Endpoint[neutral.Request, neutral.Response] = codec

// The members of a response, by object, as AI21's Chat response page lists them.
var (
	responseMembers = []string{"id", "choices", "usage"}
	choiceMembers   = []string{"index", "message", "finish_reason"}
	messageMembers  = []string{"role", "content", "tool_calls"}
	usageMembers    = []string{"prompt_tokens", "completion_tokens", "total_tokens"}
)

// answer keeps the members of the chat codec's body that the response has: the listed ones, and the
// top-level members the decoded body carried that the chat codec does not model (kept in its Extra).
func answer(resp *neutral.Response, body []byte) ([]byte, error) {
	carried := map[string]bool{}
	for k := range resp.Extra.Of(chat.Name) {
		if !strings.HasPrefix(k, "@") {
			carried[k] = true
		}
	}
	fs, err := runtime.Fields(body)
	if err != nil {
		return nil, err
	}
	var out []runtime.Field
	for _, f := range fs {
		switch {
		case f.Name == "choices":
			var choices []json.RawMessage
			if err := json.Unmarshal(f.Value, &choices); err != nil {
				return nil, fmt.Errorf("choices: %w", err)
			}
			for i, c := range choices {
				if choices[i], err = only(c, choiceMembers, map[string][]string{"message": messageMembers}); err != nil {
					return nil, fmt.Errorf("choices[%d]: %w", i, err)
				}
			}
			out = append(out, runtime.Field{Name: f.Name, Value: runtime.MustJSON(choices)})
		case f.Name == "usage" && string(f.Value) != "null":
			u, err := only(f.Value, usageMembers, nil)
			if err != nil {
				return nil, fmt.Errorf("usage: %w", err)
			}
			out = append(out, runtime.Field{Name: f.Name, Value: u})
		case slices.Contains(responseMembers, f.Name) || carried[f.Name]:
			out = append(out, f)
		}
	}
	return runtime.Object(out), nil
}

// only keeps an object's listed members, in their order on the wire; the members named in nested keep
// their own listed members.
func only(raw json.RawMessage, members []string, nested map[string][]string) (json.RawMessage, error) {
	fs, err := runtime.Fields(raw)
	if err != nil {
		return nil, err
	}
	var out []runtime.Field
	for _, f := range fs {
		if !slices.Contains(members, f.Name) {
			continue
		}
		if sub, ok := nested[f.Name]; ok && string(f.Value) != "null" {
			if f.Value, err = only(f.Value, sub, nil); err != nil {
				return nil, fmt.Errorf("%s: %w", f.Name, err)
			}
		}
		out = append(out, f)
	}
	return runtime.Object(out), nil
}
