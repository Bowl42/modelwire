package crosstest

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// An upstream may send a stream's last usage on a chunk whose choice is still open
// (choices:[{"delta":{},"finish_reason":null}] with usage), then [DONE]. The last usage seen is the
// final one once the stream ends cleanly ([DONE], or the end of input after the answer's finish): the
// forwarded stream's usage is reported, and is the usage the decoded stream ends with. A stream cut
// before the answer finished keeps its usage partial. The dialects that scan Chat Completions chunks
// (patch.ScanChat) share this. MiniMax's streams end with a chunk of their own, the whole message with
// base_resp, not [DONE]: input that ends before it is cut, after the finish too, read so by the decoder
// and the raw path alike.
func TestLastUsageOnOpenChoice(t *testing.T) {
	const usage = `{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}`
	delta := func(content, finish string) string {
		return `{"index":0,"delta":{` + content + `},"finish_reason":` + finish + `}`
	}
	for _, c := range []struct {
		dialect string
		choice  func(content, finish string) string
		// end ends the stream; finished: the input may end after the finish
		end      string
		finished bool
	}{
		{"openai.chat_completions", delta, "data: [DONE]\n\n", true},
		{"minimax.chatcompletion_v2", delta, `data: {"id":"c1","object":"chat.completion","created":1,"model":"m","choices":[{"finish_reason":"stop","index":0,` +
			`"message":{"role":"assistant","content":"Hi"}}],"base_resp":{"status_code":0,"status_msg":""}}` + "\n\n", false},
		{"openai.completions", func(content, finish string) string {
			if content == "" {
				content = `"text":""`
			} else {
				content = `"text":"Hi"`
			}
			return `{"index":0,` + content + `,"logprobs":null,"finish_reason":` + finish + `}`
		}, "data: [DONE]\n\n", true},
	} {
		object := "chat.completion.chunk"
		if c.dialect == "openai.completions" {
			object = "text_completion"
		}
		chunk := func(choice, usage string) string {
			d := `{"id":"c1","object":"` + object + `","created":1,"model":"m","choices":[` + choice + `]`
			if usage != "" {
				d += `,"usage":` + usage
			}
			return "data: " + d + "}\n\n"
		}
		text := chunk(c.choice(`"content":"Hi"`, "null"), "")
		finished := chunk(c.choice("", `"stop"`), "")
		open := chunk(c.choice("", "null"), usage)
		done := c.end
		atFinish := map[bool]neutral.UsageStatus{true: neutral.UsageReported, false: neutral.UsagePartial}[c.finished]
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []struct {
			what, stream string
			status       neutral.UsageStatus
			cut          bool
		}{
			{"after the finish, then the end", text + finished + open + done, neutral.UsageReported, false},
			{"after the finish, the input ending", text + finished + open, atFinish, !c.finished},
			{"before the finish, then the end", text + open + finished + done, neutral.UsageReported, false},
			{"cut before the finish", text + open, neutral.UsagePartial, true},
		} {
			what := c.dialect + ": " + s.what
			facts, raw := rawFacts(a, []byte(s.stream))
			if (raw.Err() != nil) != s.cut || raw.UsageStatus() != s.status {
				t.Errorf("%s: err %v, status %s", what, raw.Err(), raw.UsageStatus())
			}
			for _, f := range facts {
				if f.Usage && f.FinalUsage {
					t.Errorf("%s: a usage on an open choice is final by itself", what)
				}
			}
			u := raw.Usage()
			if u.InputTokens != 11 || u.OutputTokens != 7 {
				t.Errorf("%s: forwarded usage %+v", what, u)
			}
			du, _, ok := streamMetering(c.dialect, []byte(s.stream))
			if ok == s.cut || !sameCounts(du, u) {
				t.Errorf("%s: decoded %v, usage %+v; forwarded %+v", what, ok, du, u)
			}
		}
		// one event at a time (EventScanner): the usage is final once the stream may end (MiniMax's only
		// at its end chunk)
		sc, err := a.NewEventScanner()
		if err != nil {
			t.Fatal(err)
		}
		for i, d := range []string{text, finished, open} {
			if _, err := sc.Scan(dialect.RawEvent{Data: []byte(strings.TrimSuffix(strings.TrimPrefix(d, "data: "), "\n\n"))}); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]neutral.UsageStatus{true: atFinish, false: neutral.UsageUnavailable}[i == 2]; sc.UsageStatus() != want {
				t.Errorf("%s: event %d: status %s, want %s", c.dialect, i, sc.UsageStatus(), want)
			}
		}
		sc.Release()
	}
}

// A usage final only at a clean end is not final where the stream reports an error after it.
func TestLastUsageBeforeError(t *testing.T) {
	a, err := dialect.Lookup[rawReading]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	stream := `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":null}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}` + "\n\n" +
		`data: {"error":{"message":"the upstream failed","type":"server_error"}}` + "\n\n"
	facts, raw := rawFacts(a, []byte(stream))
	var failed bool
	for _, f := range facts {
		failed = failed || f.Error != nil
	}
	if !failed || raw.UsageStatus() != neutral.UsagePartial || raw.Usage().OutputTokens != 7 {
		t.Errorf("error seen %v, status %s, usage %+v", failed, raw.UsageStatus(), raw.Usage())
	}
}
