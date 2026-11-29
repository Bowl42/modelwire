package crosstest

import (
	"bytes"
	"encoding/json"
	"testing"
	"unsafe"

	"github.com/Bowl42/modelwire/neutral"
)

// The raw usage of an answer is the upstream's own usage object, byte for byte: a whole response's
// (decoded: Usage.Raw; forwarded: RawResponse.RawUsage, a subslice of the body), and a stream's final
// one (decoded: Stream.RawUsage and the accumulated Usage.Raw; forwarded: Facts.RawUsage of the event
// with the final usage, a subslice of the event's data).
func TestRawUsage(t *testing.T) {
	for _, x := range []struct {
		dialect  string
		response string
		member   string // the response's usage member
		stream   streamSample
		final    string // the usage object of the stream's last event that carries usage
	}{
		{"anthropic.messages", td("anthropic", "response.json"), "usage", streamSample{td("anthropic", "stream.sse"), sse},
			// message_delta's own object: the final output count (message_start gave the input counts)
			`{"output_tokens":89}`},
		{"openai.chat_completions", td("openai/chat", "response.json"), "usage", streamSample{td("openai/chat", "stream.sse"), sse},
			`{"prompt_tokens":82,"completion_tokens":117,"total_tokens":199,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},` +
				`"completion_tokens_details":{"reasoning_tokens":64,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}}`},
		{"openai.responses", td("openai/responses", "response.json"), "usage", streamSample{td("openai/responses", "stream.sse"), sse},
			// response.completed's response.usage
			`{"input_tokens":35,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"output_tokens":89,` +
				`"output_tokens_details":{"reasoning_tokens":42},"total_tokens":124}`},
		{"google.generate_content", td("google/generatecontent", "response.json"), "usageMetadata",
			streamSample{td("google/generatecontent", "stream.sse"), sse},
			// the last chunk's usageMetadata (every chunk repeats the usage so far)
			`{"promptTokenCount": 87,"candidatesTokenCount": 41,"totalTokenCount": 243,"thoughtsTokenCount": 115,"promptTokensDetails": [{"modality": "TEXT","tokenCount": 87}]}`},
		{"bedrock.converse", td("bedrock", "converse_response_simple.json"), "usage", streamSample{td("bedrock", "converse_stream.jsonl"), converse},
			// the metadata event's usage
			`{"inputTokens":12,"outputTokens":70,"totalTokens":3582,"cacheReadInputTokens":2000,"cacheWriteInputTokens":1500}`},
	} {
		t.Run(x.dialect, func(t *testing.T) {
			a := chatAPI(t, x.dialect)

			// a whole response
			body := read(t, x.response)
			var top map[string]json.RawMessage
			if err := json.Unmarshal(body, &top); err != nil || top[x.member] == nil {
				t.Fatalf("%s has no %s: %v", x.response, x.member, err)
			}
			want := []byte(top[x.member])
			r, err := a.ReadResponse(upstream(body))
			if err != nil {
				t.Fatal(err)
			}
			if r.Usage == nil || !bytes.Equal(r.Usage.Raw, want) {
				t.Errorf("decoded response: raw usage %s, want %s", rawOf(r.Usage), want)
			}
			rr, err := a.ReadRawResponse(upstream(body))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(rr.RawUsage(), want) {
				t.Errorf("forwarded response: raw usage %s, want %s", rr.RawUsage(), want)
			}
			sr, err := a.ScanResponse(body)
			if err != nil {
				t.Fatal(err)
			}
			if !subslice(body, sr.RawUsage()) || !bytes.Equal(sr.RawUsage(), want) {
				t.Errorf("scanned response: raw usage %s is not the body's own %s", sr.RawUsage(), want)
			}

			// a stream, decoded
			stream := streamBytes(t, x.stream)
			s := a.ReadStream(upstream(stream))
			var acc neutral.Accumulator
			for s.Next() {
				if err := acc.Add(s.Event()); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Err(); err != nil {
				t.Fatal(err)
			}
			s.Close()
			if string(s.RawUsage()) != x.final {
				t.Errorf("decoded stream: raw usage %s, want %s", s.RawUsage(), x.final)
			}
			resp, _ := acc.Response()
			if resp.Usage == nil || string(resp.Usage.Raw) != x.final {
				t.Errorf("accumulated stream: raw usage %s, want %s", rawOf(resp.Usage), x.final)
			}

			// a stream, forwarded
			raw := a.ReadRaw(upstream(stream))
			defer raw.Close()
			var final []byte
			for raw.Next() {
				f := raw.Facts()
				switch {
				case f.Usage && f.RawUsage == nil:
					t.Errorf("an event with usage has no raw usage")
				case !f.Usage && f.RawUsage != nil:
					t.Errorf("an event without usage has raw usage %s", f.RawUsage)
				case f.FinalUsage:
					if !subslice(raw.Event().Data, f.RawUsage) {
						t.Errorf("raw usage %s is not a part of the event's data", f.RawUsage)
					}
					final = bytes.Clone(f.RawUsage) // valid until the next event
				}
			}
			if err := raw.Err(); err != nil {
				t.Fatal(err)
			}
			if string(final) != x.final {
				t.Errorf("forwarded stream: raw usage %s, want %s", final, x.final)
			}
		})
	}
}

// A patch that changes the usage object (AddUsage) changes what is written, not the raw usage observed.
func TestRawUsageIsAsItCame(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	body := read(t, td("anthropic", "response.json"))
	r, err := a.ScanResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	before := bytes.Clone(r.RawUsage())
	if err := r.AddUsage(charge); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.RawUsage(), before) || bytes.Contains(r.RawUsage(), []byte(charge.Name)) {
		t.Errorf("raw usage after AddUsage %s, before %s", r.RawUsage(), before)
	}
	raw := a.ReadRaw(upstream(read(t, td("anthropic", "stream.sse"))))
	defer raw.Close()
	for raw.Next() {
		if f := raw.Facts(); f.FinalUsage {
			if err := raw.AddUsage(charge); err != nil {
				t.Fatal(err)
			}
			if string(raw.Facts().RawUsage) != `{"output_tokens":89}` || !bytes.Contains(raw.Event().Data, []byte(charge.Name)) {
				t.Errorf("raw usage after AddUsage %s; event %s", raw.Facts().RawUsage, raw.Event().Data)
			}
		}
	}
}

// subslice reports whether sub is a subslice of b (the same bytes, not a copy).
func subslice(b, sub []byte) bool {
	if len(sub) == 0 || len(b) == 0 {
		return false
	}
	start, at := uintptr(unsafe.Pointer(unsafe.SliceData(b))), uintptr(unsafe.Pointer(unsafe.SliceData(sub)))
	return at >= start && at+uintptr(len(sub)) <= start+uintptr(len(b))
}

func rawOf(u *neutral.Usage) []byte {
	if u == nil {
		return nil
	}
	return u.Raw
}
