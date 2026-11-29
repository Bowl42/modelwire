// Package writerpalmyra is the codec of Writer Palmyra bodies on Amazon Bedrock InvokeModel
// (bedrock.writer_palmyra), read from
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-palmyra-x4.html and
// model-parameters-palmyra-x5.html (checked 2026-11-18): a Chat Completions body without model and
// stream {messages, temperature, top_p, max_tokens, min_tokens, stop, seed, presence_penalty,
// frequency_penalty}, answered by a chat.completion object; the openai.chat_completions codec does the
// work. A message's content is a string (the pages' code) or an object {"text": ...} (the pages' body
// field); the object form is read as the string and written back as it came. The pages name
// InvokeModelWithResponseStream but document no chunk format, so the dialect has no stream here: its API does not stream (Streams is false).
package writerpalmyra

import (
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "bedrock.writer_palmyra"

// codec is the bedrock.writer_palmyra codec.
var codec = runtime.CompletionBodies{Dialect: Name, Unfix: unfix, Fix: fix,
	ResponseMembers: []string{"prompt_logprobs"}, ChoiceMembers: []string{"stop_reason"}}

// Palmyra is Writer Palmyra bodies on Bedrock (bedrock.writer_palmyra).
var Palmyra = apis.New[neutral.Request, neutral.Response, neutral.Event](codec)

var _ wire.Endpoint[neutral.Request, neutral.Response] = codec

// unfix turns {"text": ...} contents into strings, and lists the messages it changed.
func unfix(body []byte) ([]byte, json.RawMessage, error) {
	fs, err := runtime.Fields(body)
	if err != nil {
		return nil, nil, err
	}
	var changed []int
	for i, f := range fs {
		if f.Name != "messages" {
			continue
		}
		var msgs []map[string]json.RawMessage
		if err := json.Unmarshal(f.Value, &msgs); err != nil {
			return nil, nil, fmt.Errorf("messages: %w", err)
		}
		for j, m := range msgs {
			var obj struct {
				Text *string `json:"text"`
			}
			var all map[string]json.RawMessage
			if c := m["content"]; len(c) > 0 && c[0] == '{' && json.Unmarshal(c, &all) == nil && len(all) == 1 &&
				json.Unmarshal(c, &obj) == nil && obj.Text != nil {
				m["content"] = runtime.MustJSON(*obj.Text)
				changed = append(changed, j)
			}
		}
		if changed != nil {
			fs[i].Value = runtime.MustJSON(msgs)
		}
	}
	if changed == nil {
		return body, nil, nil
	}
	return runtime.Object(fs), runtime.MustJSON(changed), nil
}

// fix writes the listed messages' contents back as {"text": ...}.
func fix(body []byte, changed json.RawMessage) ([]byte, error) {
	if changed == nil {
		return body, nil
	}
	var idx []int
	if err := json.Unmarshal(changed, &idx); err != nil {
		return nil, err
	}
	fs, err := runtime.Fields(body)
	if err != nil {
		return nil, err
	}
	for i, f := range fs {
		if f.Name != "messages" {
			continue
		}
		var msgs []json.RawMessage
		if err := json.Unmarshal(f.Value, &msgs); err != nil {
			return nil, err
		}
		for _, j := range idx {
			if j >= len(msgs) {
				continue
			}
			mf, err := runtime.Fields(msgs[j])
			if err != nil {
				return nil, err
			}
			for k, x := range mf {
				var s string
				if x.Name == "content" && json.Unmarshal(x.Value, &s) == nil {
					mf[k].Value = runtime.MustJSON(map[string]string{"text": s})
				}
			}
			msgs[j] = runtime.Object(mf)
		}
		fs[i].Value = runtime.MustJSON(msgs)
	}
	return runtime.Object(fs), nil
}
