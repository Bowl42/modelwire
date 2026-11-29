// Package textgeneration is the codec of DashScope's native text generation API,
// dashscope.text_generation: POST api/v1/services/aigc/text-generation/generation, for models whose
// input is text only. Message content is a string, or a list of {"type": "text"} blocks where a block
// carries a cache_control breakpoint; documents uploaded for Qwen-Long go in system messages as
// fileid:// references. Streams are server-sent events (X-DashScope-SSE: enable). The wire format and the
// pages it was read from are described in the shared implementation (dialect/dashscope/internal/dschat).
// Base URL: the site's DashScope host (https://dashscope.aliyuncs.com, https://dashscope-intl.aliyuncs.com,
// https://dashscope-us.aliyuncs.com); reference: https://help.aliyun.com/zh/model-studio/qwen-api-via-dashscope .
package textgeneration

import (
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dschat"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.text_generation"
	Path = "api/v1/services/aigc/text-generation/generation"
)

// TextGeneration is the DashScope text generation API (dashscope.text_generation).
var TextGeneration = apis.New[neutral.Request, neutral.Response, neutral.Event](dschat.New(Name, Path, false))
