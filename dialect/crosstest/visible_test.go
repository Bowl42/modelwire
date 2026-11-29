package crosstest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/dashscope/asrcompatible"
	"github.com/Bowl42/modelwire/dialect/dashscope/audioasr"
	"github.com/Bowl42/modelwire/dialect/minimax/t2a"
	openaispeech "github.com/Bowl42/modelwire/dialect/openai/speech"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Facts.Visible per dialect: whether an event carries what a client sees as output, decided on the bytes
// as written. Each case is read after a run of visible text deltas of one shape, so that a text delta of
// that shape is taken by the memo of event shapes (checked: it is not scanned), and twice, so that an
// event of another shape may be taken by it too; every stream is read with and without the memo, with no
// patch and with one that changes the events, and must agree.

type visEvent struct {
	name, data string
	comment    bool
	visible    bool
}

type visDialect struct {
	name  string
	delta func(text string) visEvent // a text delta, visible as its text is
	cases []visEvent
	open  func(opts ...dialect.ReadOption) (*dialect.EventScanner, error)
}

func ev(name, data string, visible bool) visEvent {
	return visEvent{name: name, data: data, visible: visible}
}

// textCases are a dialect's text delta with text seen and not: white space, control and format
// characters (escaped as JSON writes them, and as UTF-8) are not seen.
func textCases(delta func(string) visEvent) []visEvent {
	var out []visEvent
	for text, seen := range map[string]bool{
		"a": true, "é": true, `\u00e9`: true, `\"`: true, `\\`: true, `\ud83d\ude00`: true, "\u4e2d": true,
		" ": false, `\n\t`: false, ` \r\n`: false, `\u200b`: false, `\ufeff`: false, "\u200b": false,
		"\ufeff": false, `\u00a0\u2028`: false, `\u200d \n`: false, `\u0000`: false, `\u007f`: false,
		` \u200b x`: true, `\ud800`: true,
	} {
		e := delta(text)
		e.visible = seen
		out = append(out, e)
	}
	return out
}

func visChunk(delta string) string {
	return `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":` + delta + `,"finish_reason":null}]}`
}

func anthropicCases(name func(string) string) []visEvent {
	n := func(typ, data string, visible bool) visEvent { return ev(name(typ), data, visible) }
	return []visEvent{
		n("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":3,"output_tokens":1}}}`, false),
		n("ping", `{"type":"ping"}`, false),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, false),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"\u200b\n"}}`, false),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":" \n"}}`, false),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Hi"}}`, true),
		// a reasoning block's start is seen when it carries reasoning itself, else from its first delta seen
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`, false),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`, false),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":" \n\u200b"}}`, false),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"Let me"}}`, true),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"EmwKAhgB"}}`, true),
		n("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":""}}`, false),
		n("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"get","input":{}}}`, true),
		n("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me"}}`, true),
		n("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"\n\n"}}`, false),
		n("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQBCgIYAhIM"}}`, false),
		n("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\""}}`, true),
		n("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":" "}}`, false),
		n("content_block_stop", `{"type":"content_block_stop","index":0}`, false),
	}
}

func chatCases(name string) []visEvent {
	return []visEvent{
		{comment: true},
		ev(name, visChunk(`{"role":"assistant","content":""}`), false),
		ev(name, visChunk(`{"role":"assistant"}`), false),
		ev(name, visChunk(`{"reasoning_content":"Hmm"}`), true),
		ev(name, visChunk(`{"reasoning_content":"\n"}`), false),
		ev(name, visChunk(`{"reasoning":"\n","reasoning_details":[{"type":"reasoning.text","text":"\n","index":0}]}`), false),
		ev(name, visChunk(`{"reasoning":"x","reasoning_details":[{"type":"reasoning.text","text":"x","index":0}]}`), true),
		ev(name, visChunk(`{"reasoning_details":[{"type":"reasoning.encrypted","data":"gAAAA","index":0}]}`), true),
		ev(name, visChunk(`{"reasoning_details":[{"type":"reasoning.encrypted","data":"","index":0}]}`), false),
		ev(name, visChunk(`{"reasoning_details":[{"type":"reasoning.encrypted","data":"","index":0},{"type":"reasoning.summary","summary":"So","index":0}]}`), true),
		ev(name, visChunk(`{"refusal":"No"}`), true),
		ev(name, visChunk(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get","arguments":""}}]}`), true),
		ev(name, visChunk(`{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":1}"}}]}`), true),
		ev(name, visChunk(`{"tool_calls":[{"index":0,"function":{"arguments":" "}}]}`), false),
	}
}

func visDialects() []visDialect {
	same := func(s string) string { return s }
	chunk := func(string) string { return "chunk" }
	anthropicDelta := func(name func(string) string) func(string) visEvent {
		return func(text string) visEvent {
			return ev(name("content_block_delta"), `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+text+`"}}`, false)
		}
	}
	chatDelta := func(name string) func(string) visEvent {
		return func(text string) visEvent { return ev(name, visChunk(`{"content":"`+text+`"}`), false) }
	}
	return []visDialect{
		{name: "anthropic.messages", delta: anthropicDelta(same), cases: anthropicCases(same)},
		{name: "bedrock.anthropic_messages", delta: anthropicDelta(chunk), cases: anthropicCases(chunk)},
		{name: "openai.chat_completions", delta: chatDelta(""), cases: append(chatCases(""),
			ev("", `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`, false),
			ev("", `[DONE]`, false))},
		{name: "minimax.chatcompletion_v2", delta: chatDelta(""), cases: chatCases("")},
		{name: "openai.completions", delta: func(text string) visEvent {
			return ev("", `{"id":"c1","object":"text_completion","created":1,"model":"m","choices":[{"index":0,"text":"`+text+`","finish_reason":null}]}`, false)
		}, cases: []visEvent{ev("", `{"id":"c1","object":"text_completion","created":1,"model":"m","choices":[{"index":0,"text":"","finish_reason":null}]}`, false)}},
		{name: "openai.responses", delta: func(text string) visEvent {
			return ev("response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":5,"item_id":"msg_1","output_index":1,"content_index":0,"delta":"`+text+`"}`, false)
		}, cases: []visEvent{
			ev("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","model":"m","status":"in_progress","output":[]}}`, false),
			ev("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":1,"item":{"id":"msg_1","type":"message","status":"in_progress","content":[],"role":"assistant"}}`, false),
			ev("response.content_part.added", `{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_1","output_index":1,"content_index":0,"part":{"type":"output_text","annotations":[],"text":""}}`, false),
			ev("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_1","type":"reasoning","encrypted_content":"gAAAA","summary":[]}}`, true),
			ev("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`, false),
			ev("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_1","type":"reasoning","encrypted_content":"","summary":[{"type":"summary_text","text":" "}],"content":[]}}`, false),
			ev("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_1","type":"reasoning","encrypted_content":null,"summary":[{"type":"summary_text","text":"So"}]}}`, true),
			ev("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Hmm"}]}}`, true),
			ev("response.output_item.added", `{"type":"response.output_item.added","sequence_number":3,"output_index":2,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get","arguments":""}}`, true),
			ev("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","sequence_number":4,"item_id":"rs_1","output_index":0,"summary_index":0,"delta":"So"}`, true),
			ev("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","sequence_number":4,"item_id":"rs_1","output_index":0,"summary_index":0,"delta":"\n\n"}`, false),
			ev("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","sequence_number":6,"item_id":"fc_1","output_index":2,"delta":"{\"a\""}`, true),
			ev("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","sequence_number":6,"item_id":"fc_1","output_index":2,"delta":" "}`, false),
			ev("response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":7,"item_id":"msg_1","output_index":1,"content_index":0,"delta":""}`, false),
		}},
		{name: "google.generate_content", delta: func(text string) visEvent {
			return ev("", `{"candidates":[{"content":{"role":"model","parts":[{"text":"`+text+`"}]},"index":0}],"modelVersion":"g"}`, false)
		}, cases: []visEvent{
			ev("", `{"candidates":[{"content":{"role":"model","parts":[{"text":"Hmm","thought":true}]},"index":0}],"modelVersion":"g"}`, true),
			ev("", `{"candidates":[{"content":{"role":"model","parts":[{"text":" ","thought":true}]},"index":0}],"modelVersion":"g"}`, false),
			ev("", `{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"Cs0B"}]},"index":0}],"modelVersion":"g"}`, false),
			ev("", `{"candidates":[{"content":{"role":"model","parts":[{"text":"","thought":true}]},"index":0}],"modelVersion":"g"}`, false),
			ev("", `{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"thoughtSignature":"Cs0B"}]},"index":0}],"modelVersion":"g"}`, false),
			ev("", `{"candidates":[{"content":{"role":"model","parts":[]},"index":0}],"modelVersion":"g"}`, false),
			ev("", `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get","args":{}}}]},"index":0}],"modelVersion":"g"}`, true),
		}},
		{name: "google.interactions", delta: func(text string) visEvent {
			return ev("step.delta", `{"event_type":"step.delta","index":1,"delta":{"type":"text","text":"`+text+`"}}`, false)
		}, cases: []visEvent{
			ev("interaction.created", `{"event_type":"interaction.created","interaction":{"id":"i1","model":"g","status":"in_progress"}}`, false),
			ev("step.start", `{"event_type":"step.start","index":1,"step":{"type":"model_output"}}`, false),
			ev("step.start", `{"event_type":"step.start","index":0,"step":{"type":"thought"}}`, false),
			ev("step.start", `{"event_type":"step.start","index":0,"step":{"type":"thought","signature":"Cs0B","summary":[]}}`, false),
			ev("step.start", `{"event_type":"step.start","index":0,"step":{"type":"thought","summary":[{"type":"text","text":"\n"}]}}`, false),
			ev("step.start", `{"event_type":"step.start","index":0,"step":{"type":"thought","summary":[{"type":"text","text":" ","annotations":[{"type":"url_citation","url":"u"}]}]}}`, false),
			ev("step.start", `{"event_type":"step.start","index":0,"step":{"type":"thought","summary":[{"type":"text","text":"So"}]}}`, true),
			ev("step.start", `{"event_type":"step.start","index":0,"step":{"type":"thought","summary":[{"type":"image","data":"iVBO","mime_type":"image/png"}]}}`, true),
			ev("step.start", `{"event_type":"step.start","index":2,"step":{"type":"function_call","id":"f1","name":"get"}}`, true),
			ev("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"thought_summary","content":{"type":"text","text":"So"}}}`, true),
			ev("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"thought_summary","content":{"type":"text","text":" "}}}`, false),
			ev("step.delta", `{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"Cs0B"}}`, false),
			ev("step.delta", `{"event_type":"step.delta","index":2,"delta":{"type":"arguments_delta","arguments":"{\"a\""}}`, true),
			ev("step.delta", `{"event_type":"step.delta","index":2,"delta":{"type":"arguments_delta","arguments":"\n"}}`, false),
		}},
		{name: "bedrock.converse", delta: func(text string) visEvent {
			return ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"`+text+`"},"p":"abcd"}`, false)
		}, cases: []visEvent{
			ev("messageStart", `{"role":"assistant","p":"ab"}`, false),
			ev("contentBlockStart", `{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"t1","name":"get"}},"p":"ab"}`, true),
			ev("contentBlockStart", `{"contentBlockIndex":0,"start":{},"p":"ab"}`, false),
			ev("contentBlockStart", `{"contentBlockIndex":0,"start":{"reasoningContent":{}},"p":"ab"}`, false),
			ev("contentBlockStart", `{"contentBlockIndex":0,"start":{"reasoningContent":{"text":"","signature":"EqQB"}},"p":"ab"}`, false),
			ev("contentBlockStart", `{"contentBlockIndex":0,"start":{"reasoningContent":{"text":"Hmm"}},"p":"ab"}`, true),
			ev("contentBlockStart", `{"contentBlockIndex":0,"start":{"reasoningContent":{"redactedContent":"EmwK"}},"p":"ab"}`, true),
			ev("contentBlockStart", `{"contentBlockIndex":0,"start":{"text":" "},"p":"ab"}`, false),
			ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"Hmm"}},"p":"ab"}`, true),
			ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"\n"}},"p":"ab"}`, false),
			ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"signature":"EqQB"}},"p":"ab"}`, false),
			ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"redactedContent":"EmwK"}},"p":"ab"}`, true),
			ev("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"a\""}},"p":"ab"}`, true),
			ev("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"toolUse":{"input":" "}},"p":"ab"}`, false),
			ev("contentBlockStop", `{"contentBlockIndex":0,"p":"ab"}`, false),
		}},
		{name: "bedrock.nova_messages", delta: func(text string) visEvent {
			return ev("chunk", `{"contentBlockDelta":{"contentBlockIndex":0,"delta":{"text":"`+text+`"}}}`, false)
		}, cases: []visEvent{
			ev("chunk", `{"messageStart":{"role":"assistant"}}`, false),
			ev("chunk", `{"contentBlockDelta":{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"Hmm"}}}}`, true),
			ev("chunk", `{"contentBlockStart":{"contentBlockIndex":0,"start":{"reasoningContent":{}}}}`, false),
			ev("chunk", `{"contentBlockStart":{"contentBlockIndex":0,"start":{"reasoningContent":{"redactedContent":"EmwK"}}}}`, true),
			ev("chunk", `{"contentBlockStart":{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"t1","name":"get"}}}}`, true),
			// a chunk of two events: what the second shows counts
			ev("chunk", `{"contentBlockStop":{"contentBlockIndex":0},"contentBlockStart":{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"t1","name":"get"}}}}`, true),
		}},
		{name: "bedrock.meta_llama", delta: func(text string) visEvent {
			return ev("chunk", `{"generation":"`+text+`","prompt_token_count":null,"generation_token_count":1,"stop_reason":null}`, false)
		}},
		{name: "bedrock.mistral_text_completion", delta: func(text string) visEvent {
			return ev("chunk", `{"outputs":[{"text":"`+text+`","stop_reason":null}]}`, false)
		}},
		{name: "dashscope.text_generation", delta: func(text string) visEvent {
			return ev("", `{"output":{"choices":[{"message":{"content":"`+text+`","role":"assistant"},"finish_reason":"null"}]},"request_id":"r1"}`, false)
		}, cases: []visEvent{
			ev("", `{"output":{"choices":[{"message":{"content":"","role":"assistant"},"finish_reason":"null"}]},"request_id":"r1"}`, false),
			ev("", `{"output":{"choices":[{"message":{"content":"","reasoning_content":"Hmm","role":"assistant"},"finish_reason":"null"}]},"request_id":"r1"}`, true),
			ev("", `{"output":{"choices":[{"message":{"content":"","reasoning_content":"\n","role":"assistant"},"finish_reason":"null"}]},"request_id":"r1"}`, false),
			ev("", `{"output":{"choices":[{"message":{"content":"","reasoning_content":"","role":"assistant"},"finish_reason":"null"}]},"request_id":"r1"}`, false),
			ev("", `{"output":{"choices":[{"message":{"content":"","role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"get","arguments":""}}]},"finish_reason":"null"}]},"request_id":"r1"}`, true),
			ev("", `{"output":{"choices":[{"message":{"content":"","role":"assistant","tool_calls":[{"index":0,"function":{"arguments":"{\"a\""}}]},"finish_reason":"null"}]},"request_id":"r1"}`, true),
			ev("", `{"output":{"choices":[{"message":{"content":"","role":"assistant","tool_calls":[{"index":0,"function":{"arguments":" "}}]},"finish_reason":"null"}]},"request_id":"r1"}`, false),
		}},
		{name: "openai.transcriptions", delta: func(text string) visEvent {
			return ev("", `{"type":"transcript.text.delta","delta":"`+text+`"}`, false)
		}, cases: []visEvent{
			ev("", `{"type":"transcript.text.segment","id":"s1","start":0,"end":1,"text":"Hi","speaker":"A"}`, true),
			ev("", `{"type":"transcript.text.segment","id":"s1","start":0,"end":1,"text":" ","speaker":"A"}`, false),
		}, open: transcriptions.Transcriptions.NewEventScanner},
		{name: "dashscope.audio_asr", delta: func(text string) visEvent {
			return ev("result", `{"output":{"text":"`+text+`"},"request_id":"r1"}`, false)
		}, cases: []visEvent{
			ev("result", `{"output":{"sentence":{"sentence_id":1,"sentence_end":false,"begin_time":760,"text":"Hello","channel_id":0}},"request_id":"r1"}`, true),
			ev("result", `{"output":{"sentence":{"sentence_id":1,"sentence_end":false,"begin_time":760,"text":" ","channel_id":0}},"request_id":"r1"}`, false),
			ev("result", `{"output":{"sentences":[{"sentence_id":1,"text":""},{"sentence_id":2,"text":"Hi"}]},"request_id":"r1"}`, true),
		}, open: audioasr.AudioASR.NewEventScanner},
		{name: "dashscope.asr_compatible", delta: func(text string) visEvent {
			return ev("", visChunk(`{"content":"`+text+`"}`), false)
		}, cases: []visEvent{ev("", visChunk(`{"role":"assistant","content":""}`), false)}, open: asrcompatible.ASRCompatible.NewEventScanner},
		{name: "minimax.t2a", cases: []visEvent{
			ev("", `{"data":{"audio":"fffb9064","status":1,"ced":""},"trace_id":"t1","base_resp":{"status_code":0,"status_msg":"success"}}`, true),
		}, open: t2a.T2A.NewEventScanner},
		{name: "openai.speech", cases: []visEvent{ev("", "\xff\xfb\x90\x64", true)}, open: openaispeech.Speech.NewEventScanner},
	}
}

// readVisible scans the events, returning each one's Visible.
func readVisible(open func(...dialect.ReadOption) (*dialect.EventScanner, error), evs []visEvent, opts ...dialect.ReadOption) ([]bool, error) {
	s, err := open(opts...)
	if err != nil {
		return nil, err
	}
	var out []bool
	for _, e := range evs {
		if _, err := s.Scan(dialect.RawEvent{Name: e.name, Data: []byte(e.data), Comment: e.comment}); err != nil {
			return nil, fmt.Errorf("%s: %w", e.data, err)
		}
		out = append(out, s.Facts().Visible)
	}
	return out, nil
}

func TestVisible(t *testing.T) {
	const warm = 10 // past the events a stream reads before it remembers shapes
	for _, d := range visDialects() {
		open := d.open
		if open == nil {
			open = chatAPI(t, d.name).NewEventScanner
		}
		cases := d.cases
		if d.delta != nil {
			cases = append(textCases(d.delta), cases...)
		}
		for _, c := range cases {
			// warm visible deltas (or none), the case twice, then a visible delta
			var evs []visEvent
			if d.delta != nil {
				for range warm {
					evs = append(evs, d.delta("a"))
				}
			}
			evs = append(evs, c, c)
			if d.delta != nil {
				evs = append(evs, d.delta("a"))
			}
			for pname, p := range map[string]*patch.Patch{"none": nil, "model": patch.New(patch.Model("served"))} {
				for mode, opts := range map[string][]dialect.ReadOption{"memo": nil, "full scan": {apis.FullScan()}} {
					got, err := readVisible(open, evs, append(opts, dialect.WithPatch(p))...)
					if err != nil {
						t.Fatalf("%s %s %s: %v", d.name, pname, mode, err)
					}
					for i, v := range got {
						want := evs[i].visible || d.delta != nil && (i < warm || i == len(evs)-1)
						if v != want {
							t.Errorf("%s, patch %s, %s: event %d %q: Visible %v, want %v", d.name, pname, mode, i, evs[i].data, v, want)
						}
					}
				}
			}
		}
	}
}

// The memo of event shapes decides Visible on each event's own text: a text delta of a remembered shape
// is not scanned again, and white space after a visible delta is not visible.
func TestVisibleMemoTaken(t *testing.T) {
	for _, d := range visDialects() {
		if d.delta == nil || d.open != nil {
			continue
		}
		c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](d.name)
		if err != nil {
			t.Fatal(err)
		}
		p, ok := c.(wire.Patcher)
		if !ok {
			continue
		}
		scans := 0
		a := apis.Unregistered[neutral.Request, neutral.Response, neutral.Event](counting{c.(wire.Codec), p, &scans})
		var evs []visEvent
		for range 12 {
			evs = append(evs, d.delta("a"))
		}
		// of the remembered shape (taken without a scan, unless the dialect does not span its text)
		memo := []visEvent{d.delta(" "), d.delta(`\u200b`), d.delta("b"), d.delta(`\ufeff\n`), d.delta("é")}
		want := []bool{false, false, true, false, true}
		s, err := a.NewEventScanner()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			if _, err := s.Scan(dialect.RawEvent{Name: e.name, Data: []byte(e.data)}); err != nil {
				t.Fatal(err)
			}
		}
		before := scans
		for i, e := range memo {
			if _, err := s.Scan(dialect.RawEvent{Name: e.name, Data: []byte(e.data)}); err != nil {
				t.Fatal(err)
			}
			if got := s.Facts().Visible; got != want[i] {
				t.Errorf("%s: %q after visible deltas: Visible %v, want %v", d.name, e.data, got, want[i])
			}
		}
		decoded := strings.Contains(d.name, "llama") || strings.Contains(d.name, "mistral_text") // its text not spanned
		if !decoded && scans != before {
			t.Errorf("%s: %d of %d deltas of a remembered shape scanned again", d.name, scans-before, len(memo))
		}
	}
}

// A stream that opens an empty reasoning block and then only keeps the connection alive has shown the
// client nothing: a gateway may still fail over. What is seen starts with the first delta whose text is.
func TestVisibleEmptyReasoningStart(t *testing.T) {
	evs := []visEvent{
		ev("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":3,"output_tokens":1}}}`, false),
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`, false),
	}
	for range 20 {
		evs = append(evs, ev("ping", `{"type":"ping"}`, false))
	}
	evs = append(evs,
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"\n"}}`, false),
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let"}}`, true),
	)
	for mode, opts := range map[string][]dialect.ReadOption{"memo": nil, "full scan": {apis.FullScan()}} {
		s, err := chatAPI(t, "anthropic.messages").NewEventScanner(opts...)
		if err != nil {
			t.Fatal(err)
		}
		for i, e := range evs {
			if _, err := s.Scan(dialect.RawEvent{Name: e.name, Data: []byte(e.data)}); err != nil {
				t.Fatal(err)
			}
			f := s.Facts()
			if f.Visible != e.visible {
				t.Errorf("%s: event %d %s: Visible %v, want %v", mode, i, e.data, f.Visible, e.visible)
			}
			if want := i == 1; f.ReasoningStart != want {
				t.Errorf("%s: event %d: ReasoningStart %v, want %v", mode, i, f.ReasoningStart, want)
			}
		}
	}
}
