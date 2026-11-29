// Package multimodalgeneration is the codec of DashScope's native multimodal generation API,
// dashscope.multimodal_generation: POST api/v1/services/aigc/multimodal-generation/generation, for models
// that take images, video or audio (and for some text models), and for the image models served
// synchronously on the same path (qwen-image), whose answer is an image item. Message content is a list
// of items keyed by modality: {"text"}, {"image"}, {"video"} (a URL, or a list of frame URLs), {"audio"}.
// Streams are server-sent events (X-DashScope-SSE: enable). The wire format and the pages it was read
// from are described in the shared implementation (dialect/dashscope/internal/dschat).
// Base URL: the site's DashScope host (https://dashscope.aliyuncs.com, https://dashscope-intl.aliyuncs.com,
// https://dashscope-us.aliyuncs.com); reference: https://help.aliyun.com/zh/model-studio/qwen-api-via-dashscope .
package multimodalgeneration

import (
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dschat"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.multimodal_generation"
	Path = "api/v1/services/aigc/multimodal-generation/generation"
)

// MultimodalGeneration is the DashScope multimodal generation API (dashscope.multimodal_generation).
var MultimodalGeneration = apis.New[neutral.Request, neutral.Response, neutral.Event](dschat.New(Name, Path, true))
