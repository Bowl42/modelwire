package crosstest

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/eventstream"
)

// The samples are the codecs' own testdata: wire bodies copied from each API's documentation.

// wireSample is a request body as it goes to a path.
type wireSample struct {
	file, path string
	headers    http.Header
}

// framing says how a stream sample becomes the bytes its decoder reads.
type framing int

const (
	sse      framing = iota // server-sent events (or the dialect's text stream) as they are
	converse                // lines of {"event", "payload"}: Converse event-stream frames
	chunks                  // lines of model events: InvokeModelWithResponseStream chunk frames
)

type streamSample struct {
	file string
	as   framing
}

// chatDialect is a chat dialect of the matrix: the catalog model (or platform offer id) requests are
// encoded for and responses served as, and its samples. An empty model: the catalog has none on the
// dialect, and requests are encoded without one.
type chatDialect struct {
	name, model string
	requests    []wireSample
	responses   []string
	streams     []streamSample
}

const root = ".."

func td(pkg, file string) string { return filepath.Join(root, pkg, "testdata", file) }

func invoke(model string) string { return "model/" + model + "/invoke" }

var chatDialects = []chatDialect{
	{name: "anthropic.messages", model: "claude-opus-4-8",
		requests:  []wireSample{{file: td("anthropic", "request_tools.json"), path: "v1/messages"}},
		responses: []string{td("anthropic", "response.json")},
		streams:   []streamSample{{td("anthropic", "stream.sse"), sse}}},
	{name: "openai.chat_completions", model: "gpt-5.5-2026-04-23",
		requests: []wireSample{{file: td("openai/chat", "request_reasoning.json"), path: "chat/completions"},
			{file: td("openai/chat", "request_tools.json"), path: "chat/completions"}},
		responses: []string{td("openai/chat", "response.json"), td("openai/chat", "response_choices.json"),
			td("openai/chat", "response_deepseek.json"), td("openai/chat", "response_openrouter_reasoning.json")},
		streams: []streamSample{{td("openai/chat", "stream.sse"), sse}, {td("openai/chat", "stream_deepseek.sse"), sse},
			{td("openai/chat", "stream_openrouter_reasoning.sse"), sse}}},
	{name: "openai.responses", model: "gpt-5.5-2026-04-23",
		requests:  []wireSample{{file: td("openai/responses", "request.json"), path: "responses"}},
		responses: []string{td("openai/responses", "response.json")},
		streams:   []streamSample{{td("openai/responses", "stream.sse"), sse}}},
	{name: "openai.completions", model: "deepseek-v4-pro",
		requests: []wireSample{{file: td("openai/completions", "request_openai.json"), path: "completions"},
			{file: td("openai/completions", "request_deepseek_fim.json"), path: "completions"}},
		responses: []string{td("openai/completions", "response_openai.json"), td("openai/completions", "response_deepseek.json")},
		streams:   []streamSample{{td("openai/completions", "stream_openai.sse"), sse}, {td("openai/completions", "stream_deepseek.sse"), sse}}},
	{name: "google.generate_content", model: "gemini-3.1-pro-preview",
		requests: []wireSample{{file: td("google/generatecontent", "request.json"), path: "v1beta/models/gemini-3.6-flash:generateContent"},
			{file: td("google/generatecontent", "request_budget.json"), path: "v1beta/models/gemini-3.6-flash:generateContent"}},
		responses: []string{td("google/generatecontent", "response.json")},
		streams: []streamSample{{td("google/generatecontent", "stream.sse"), sse}, {td("google/generatecontent", "stream_grounding.sse"), sse},
			{td("google/generatecontent", "stream_blocked.sse"), sse}}},
	{name: "google.interactions", model: "gemini-3.1-pro-preview",
		requests: []wireSample{{file: td("google/interactions", "request_simple.json"), path: "v1beta/interactions"},
			{file: td("google/interactions", "request_steps.json"), path: "v1beta/interactions"}},
		responses: []string{td("google/interactions", "response.json")},
		streams:   []streamSample{{td("google/interactions", "stream.sse"), sse}}},
	{name: "minimax.chatcompletion_v2", model: "MiniMax-M3",
		requests:  []wireSample{{file: td("minimax/chat", "request.json"), path: "v1/text/chatcompletion_v2"}},
		responses: []string{td("minimax/chat", "response.json")},
		streams:   []streamSample{{td("minimax/chat", "stream.txt"), sse}}},
	{name: "dashscope.text_generation", model: "qwen-flash",
		requests: []wireSample{{file: td("dashscope/textgeneration", "request_stream.json"), path: "api/v1/services/aigc/text-generation/generation",
			headers: http.Header{"X-Dashscope-Sse": {"enable"}}},
			{file: td("dashscope/textgeneration", "request_long_document.json"), path: "api/v1/services/aigc/text-generation/generation"}},
		responses: []string{td("dashscope/textgeneration", "response.json"), td("dashscope/textgeneration", "response_cached.json")},
		streams:   []streamSample{{td("dashscope/textgeneration", "stream_search.sse"), sse}}},
	{name: "dashscope.multimodal_generation", model: "qwen3.7-plus",
		requests: []wireSample{{file: td("dashscope/multimodalgeneration", "request_image.json"), path: "api/v1/services/aigc/multimodal-generation/generation"},
			{file: td("dashscope/multimodalgeneration", "request_images.json"), path: "api/v1/services/aigc/multimodal-generation/generation"},
			{file: td("dashscope/multimodalgeneration", "request_tools.json"), path: "api/v1/services/aigc/multimodal-generation/generation"}},
		responses: []string{td("dashscope/multimodalgeneration", "response.json"), td("dashscope/multimodalgeneration", "response_vision.json")},
		streams: []streamSample{{td("dashscope/multimodalgeneration", "stream_thinking.sse"), sse},
			{td("dashscope/multimodalgeneration", "stream_tools.sse"), sse}}},
	{name: "bedrock.converse", model: "global.anthropic.claude-opus-4-5-20251101-v1:0",
		requests: []wireSample{{file: td("bedrock", "converse_request_simple.json"), path: "model/anthropic.claude-3-sonnet-20240229-v1:0/converse"},
			{file: td("bedrock", "converse_request_tools.json"), path: "model/anthropic.claude-3-sonnet-20240229-v1:0/converse"}},
		responses: []string{td("bedrock", "converse_response_simple.json"), td("bedrock", "converse_response_tools.json"),
			td("bedrock", "converse_response_citations.json")},
		streams: []streamSample{{td("bedrock", "converse_stream.jsonl"), converse},
			{td("bedrock", "converse_stream_citations.jsonl"), converse}}},
	{name: "bedrock.anthropic_messages", model: "global.anthropic.claude-opus-4-5-20251101-v1:0",
		requests:  []wireSample{{file: td("bedrock", "invoke_request.json"), path: invoke("anthropic.claude-3-sonnet-20240229-v1:0")}},
		responses: []string{td("bedrock", "invoke_response.json")},
		streams:   []streamSample{{td("bedrock", "invoke_stream.jsonl"), chunks}}},
	{name: "bedrock.openai_chat_completions", model: "openai.gpt-oss-120b-1:0",
		requests:  []wireSample{{file: td("bedrock", "openai_request.json"), path: invoke("openai.gpt-oss-20b-1:0")}},
		responses: []string{td("bedrock", "openai_response.json")}},
	{name: "bedrock.meta_llama", model: "meta.llama3-3-70b-instruct-v1:0",
		requests:  []wireSample{{file: td("bedrock/metallama", "request.json"), path: invoke("meta.llama3-3-70b-instruct-v1:0")}},
		responses: []string{td("bedrock/metallama", "response.json")},
		streams:   []streamSample{{td("bedrock/metallama", "stream.jsonl"), chunks}}},
	{name: "bedrock.mistral_text_completion", model: "mistral.mistral-large-2402-v1:0",
		requests:  []wireSample{{file: td("bedrock/mistraltext", "request.json"), path: invoke("mistral.mistral-7b-instruct-v0:2")}},
		responses: []string{td("bedrock/mistraltext", "response.json")},
		streams:   []streamSample{{td("bedrock/mistraltext", "stream.jsonl"), chunks}}},
	{name: "bedrock.nova_messages", model: "amazon.nova-pro-v1:0",
		requests: []wireSample{{file: td("bedrock/novamessages", "request.json"), path: invoke("us.amazon.nova-lite-v1:0")},
			{file: td("bedrock/novamessages", "request_reasoning.json"), path: invoke("us.amazon.nova-lite-v1:0")}},
		responses: []string{td("bedrock/novamessages", "response.json")},
		streams:   []streamSample{{td("bedrock/novamessages", "stream.jsonl"), chunks}}},
	{name: "bedrock.mistral_chat_completion", model: "mistral.mistral-large-2407-v1:0",
		requests:  []wireSample{{file: td("bedrock/mistralchat", "request.json"), path: invoke("mistral.mistral-large-2407-v1:0")}},
		responses: []string{td("bedrock/mistralchat", "response.json")}},
	{name: "bedrock.ai21_jamba", model: "ai21.jamba-1-5-large-v1:0",
		requests:  []wireSample{{file: td("bedrock/ai21jamba", "request.json"), path: invoke("ai21.jamba-1-5-mini-v1:0")}},
		responses: []string{td("bedrock/ai21jamba", "response.json")}},
	{name: "bedrock.writer_palmyra", model: "us.writer.palmyra-x5-v1:0",
		requests: []wireSample{{file: td("bedrock/writerpalmyra", "request.json"), path: invoke("writer.palmyra-x5-v1:0")},
			{file: td("bedrock/writerpalmyra", "request_object.json"), path: invoke("writer.palmyra-x5-v1:0")}},
		responses: []string{td("bedrock/writerpalmyra", "response.json")}},
	{name: "bedrock.twelvelabs_pegasus", model: "twelvelabs.pegasus-1-2-v1:0",
		requests: []wireSample{{file: td("bedrock/twelvelabspegasus", "request_base64.json"), path: invoke("twelvelabs.pegasus-1-2-v1:0")},
			{file: td("bedrock/twelvelabspegasus", "request_s3.json"), path: invoke("twelvelabs.pegasus-1-2-v1:0")}},
		responses: []string{td("bedrock/twelvelabspegasus", "response.json"), td("bedrock/twelvelabspegasus", "response_length.json")}},
	{name: "zhipu.chat_async", model: "glm-4.5-air",
		requests:  []wireSample{{file: td("zhipu/chatasync", "request.json"), path: "async/chat/completions"}},
		responses: []string{td("zhipu/chatasync", "result.json")}},
	{name: "ark.batch_chat",
		requests: []wireSample{{file: td("ark/batchchat", "request.json"), path: "batch/chat/completions"},
			{file: td("ark/batchchat", "request_fields.json"), path: "batch/chat/completions"}},
		responses: []string{td("ark/batchchat", "response.json"), td("ark/batchchat", "response_reasoning.json")}},
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// streamBytes renders a stream sample as its decoder reads it.
func streamBytes(t *testing.T, s streamSample) []byte {
	t.Helper()
	return framed(t, s, read(t, s.file))
}

// framed renders a stream sample's text b as its decoder reads it.
func framed(t *testing.T, s streamSample, b []byte) []byte {
	t.Helper()
	if s.as == sse {
		return b
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		event, payload := "chunk", []byte(nil)
		if s.as == converse {
			var l struct {
				Event   string          `json:"event"`
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal(line, &l); err != nil {
				t.Fatal(err)
			}
			event, payload = l.Event, l.Payload
		} else {
			payload, _ = json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString(line)})
		}
		if err := eventstream.Write(&out, eventstream.Message{Headers: []eventstream.Header{
			{Name: ":event-type", Value: eventstream.StringValue(event)},
			{Name: ":content-type", Value: eventstream.StringValue("application/json")},
			{Name: ":message-type", Value: eventstream.StringValue("event")},
		}, Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

// model returns the catalog model or platform offer with an id, viewed for a dialect.
func model(t testing.TB, id, dialectName string) *catalog.Model {
	t.Helper()
	if id == "" {
		return nil
	}
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := c.Model(id); ok && m.Serves(dialectName) {
		v, err := m.For(dialectName)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, p := range c.Providers {
		for _, o := range p.Offers() {
			for _, x := range o.IDs {
				if x.ID != id {
					continue
				}
				m, err := o.Model()
				if err != nil {
					t.Fatal(err)
				}
				v, err := m.For(dialectName)
				if err != nil {
					t.Fatalf("%s: %v", id, err)
				}
				return v
			}
		}
	}
	t.Fatalf("no catalog model or offer %s serves %s", id, dialectName)
	return nil
}
