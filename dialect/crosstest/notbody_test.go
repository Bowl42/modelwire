package crosstest

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
)

// A 2xx body that is not the dialect's answer (an HTML page, text, an error object, another dialect's
// answer) is refused by ScanResponse and ReadRawResponse with an error wrapping ErrNotDialectBody that
// names the dialect, while every answer the dialect's samples hold is taken. Every dialect that forwards
// whole responses is checked: one with no answers listed here fails the test, so that a new dialect is
// given its identity (patch.Spec.Identity, or its codec's own check) and its samples.

// rawScanner is what every API is that scans whole responses.
type rawScanner interface {
	ScanResponse(body []byte, opts ...dialect.ReadOption) (*dialect.RawResponse, error)
}

// rawMedia are the dialects whose answers are the audio itself (raw bytes, of any format the request
// asks for): there is no shape to tell an answer by, and they take any body.
var rawMedia = map[string]bool{
	"openai.audio_speech": true, // the audio file (mp3, opus, aac, flac, wav, pcm)
	"deepseek.tts":        true, // the audio bytes, streamed as they are synthesized
	"zhipu.audio_speech":  true, // the audio file (wav, pcm)
}

// answerFiles are the dialects' answer samples outside the chat matrix's (whose responses are taken too),
// as globs under the dialect directory.
var answerFiles = map[string][]string{
	"ark.multimodal_embeddings":           {"ark/multimodalembeddings/testdata/response*.json"},
	"bedrock.titan_multimodal_embeddings": {"bedrock/titanembed/testdata/mm_response.json"},
	"bedrock.titan_text_embeddings":       {"bedrock/titanembed/testdata/response_*.json"},
	"dashscope.asr_compatible":            {"dashscope/asrcompatible/testdata/response.json"},
	"dashscope.audio_asr":                 {"dashscope/audioasr/testdata/response.json"},
	"dashscope.audio_generation":          {"dashscope/audiogeneration/testdata/response.json"},
	"dashscope.file_transcription":        {"dashscope/filetranscription/testdata/submit.json", "dashscope/filetranscription/testdata/poll*.json"},
	"dashscope.filetrans": {"dashscope/filetrans/testdata/submit.json", "dashscope/filetrans/testdata/running.json",
		"dashscope/filetrans/testdata/succeeded.json", "dashscope/filetrans/testdata/failed.json"},
	"dashscope.minimax_speech":       {"dashscope/minimaxspeech/testdata/response.json"},
	"dashscope.multimodal_embedding": {"dashscope/multimodalembedding/testdata/response*.json"},
	"dashscope.qwen_asr":             {"dashscope/qwenasr/testdata/response.json"},
	"dashscope.qwen_tts":             {"dashscope/qwentts/testdata/response.json"},
	"dashscope.speech_synthesizer":   {"dashscope/speechsynthesizer/testdata/response.json"},
	"dashscope.text_embedding":       {"dashscope/textembedding/testdata/response*.json"},
	"google.embed_content":           {"google/embedcontent/testdata/response_*.json"},
	"google.predict_embeddings":      {"google/predictembeddings/testdata/response_*.json"},
	"google.speech":                  {"google/speech/testdata/response.json"},
	"google.transcribe":              {"google/transcribe/testdata/response_*.json"},
	"kling.audio_tts":                {"kling/audiotts/testdata/response.json"},
	"minimax.speech_to_text": {"minimax/speechtotext/testdata/response_*.json",
		"minimax/speechtotext/testdata/response.srt"},
	"minimax.t2a":                 {"minimax/t2a/testdata/response.json"},
	"minimax.t2a_async":           {"minimax/t2aasync/testdata/response_*.json"},
	"openai.audio_transcriptions": {"openai/transcriptions/testdata/*response*.json"},
	"openai.audio_translations":   {"openai/transcriptions/testdata/translation_response.json"},
	"twelvelabs.embed":            {"twelvelabs/embed/testdata/*.response.json"},
	"zhipu.chat_async":            {"zhipu/chatasync/testdata/accepted.json"},
}

// answerBodies are answers the dialects' own tests carry inline (the pages' examples), for the dialects
// without answer files.
var answerBodies = map[string][]string{
	"deepseek.asr":           {`{"request_id": "0b8c1c7e", "text": "What is the weather like in Shanghai today?", "duration_ms": 3200}`},
	"minimax.speech_to_text": {"WEBVTT\n\n00:00:00.100 --> 00:00:01.660\nHello everyone.\n"},
	"openai.audio_transcriptions": {"Hello everyone.", "1\n00:00:00,000 --> 00:00:01,000\nHello.\n",
		"WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello.\n"},
	"volcspeech.asr_file":  {``, `{}`, `{"audio_info": {"duration": 10000}, "result": {"text": "这是字节跳动， 今日头条母公司。"}}`},
	"volcspeech.asr_flash": {`{"audio_info": {"duration": 2499}, "result": {"additions": {"duration": "2499"}, "text": "关闭透传。"}}`},
	"volcspeech.tts": {`{"code": 0, "message": "", "data": "//NExA=="}` + "\n" +
		`{"code": 0, "message": "", "data": null, "sentence": {"text": "其他人", "words": []}}` + "\n" +
		`{"code": 20000000, "message": "ok", "data": null, "usage": {"text_words": 10}}`},
	"volcspeech.tts_async": {`{"code": 20000000, "data": {"req_text_length": 9, "task_id": "e7438a29", "task_status": 1}, "message": "ok"}`,
		`{"code": 20000000, "message": "ok", "data": {"task_id": "3c23527b", "task_status": 2, "audio_url": "https://example.com/a.mp3"}}`},
	"volcspeech.tts_sync": {`{"reqid": "reqid", "code": 3000, "operation": "query", "message": "Success", "sequence": -1, "data": "UklGRg==", "addition": {"duration": "1960"}}`},
}

// ownErrors are error bodies in the dialects' own shapes (some of which come with HTTP 200), each refused
// as not an answer.
var ownErrors = map[string][]string{
	"anthropic.messages":         {"anthropic/testdata/error_not_found.json"},
	"google.generate_content":    {"google/generatecontent/testdata/error_retry.json"},
	"google.interactions":        {"google/interactions/testdata/error_invalid_tool.json"},
	"dashscope.audio_generation": {"dashscope/audiogeneration/testdata/error.json"},
	"minimax.speech_to_text":     {"minimax/speechtotext/testdata/error_400.json"},
	"zhipu.chat_async":           {"zhipu/chatasync/testdata/error.json"},
}

// ownErrorBodies are error bodies the dialects' docs and tests show inline.
var ownErrorBodies = map[string][]string{
	"minimax.chatcompletion_v2":     {`{"id":"","choices":null,"base_resp":{"status_code":1002,"status_msg":"rate limit"}}`},
	"minimax.t2a":                   {`{"data":null,"trace_id":"t","base_resp":{"status_code":1004,"status_msg":"invalid api key"}}`},
	"minimax.t2a_async":             {`{"base_resp":{"status_code":1004,"status_msg":"invalid api key"}}`},
	"kling.audio_tts":               {`{"code":1102,"message":"resource pack used up","request_id":"r"}`},
	"volcspeech.tts":                {`{"code":45000000,"message":"quota exceeded for types: concurrency"}`},
	"volcspeech.tts_sync":           {`{"reqid":"r","code":3003,"message":"quota exceeded for types: concurrency"}`},
	"volcspeech.tts_async":          {`{"code":45000001,"message":"invalid","data":null}`},
	"volcspeech.asr_file":           {`{"code":45000001,"message":"invalid parameters"}`},
	"volcspeech.asr_flash":          {`{"code":45000001,"message":"invalid parameters"}`},
	"dashscope.text_generation":     {`{"request_id":"r","code":"InvalidParameter","message":"x"}`},
	"dashscope.text_embedding":      {`{"request_id":"r","code":"InvalidParameter","message":"x"}`},
	"dashscope.filetrans":           {`{"request_id":"r","code":"InvalidApiKey","message":"x"}`},
	"deepseek.asr":                  {`{"error":{"message":"x","type":"invalid_request_error"}}`},
	"twelvelabs.embed":              {`{"code":"parameter_invalid","message":"x"}`},
	"bedrock.titan_text_embeddings": {`{"message":"Malformed input request"}`},
}

// anthropicFamily are the dialects whose answers are Anthropic messages: another dialect's answer for
// them is a chat completion.
var anthropicFamily = map[string]bool{"anthropic.messages": true, "bedrock.anthropic_messages": true}

// textAnswers are the dialects one of whose answer formats is plain text (response_format text): any
// text is a transcript, so text is not refused (markup is).
var textAnswers = map[string]bool{"openai.audio_transcriptions": true, "openai.audio_translations": true}

func TestNotDialectBodyRefused(t *testing.T) {
	answers := map[string][]string{}
	for _, d := range chatDialects {
		answers[d.name] = append(answers[d.name], d.responses...)
	}
	glob := func(pattern string) []string {
		files, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no sample (%v)", pattern, err)
		}
		return files
	}
	for name, patterns := range answerFiles {
		for _, p := range patterns {
			answers[name] = append(answers[name], glob(p)...)
		}
	}
	message := read(t, td("anthropic", "response.json"))
	completion := read(t, td("openai/chat", "response.json"))
	refused := []struct{ what, body string }{
		{"an HTML page", "<!DOCTYPE html><html><head><title>502 Bad Gateway</title></head><body><h1>502 Bad Gateway</h1></body></html>"},
		{"text", "upstream connect error or disconnect/reset before headers"},
		{"an error object", `{"error":{"message":"x","type":"server_error"}}`},
	}

	checked := 0
	for _, name := range dialect.Names() {
		d, err := dialect.Lookup[dialect.Dialect](name)
		if err != nil {
			t.Fatal(err)
		}
		a, ok := d.(rawScanner)
		if !ok {
			t.Errorf("%s: no ScanResponse", name)
			continue
		}
		if _, err := a.ScanResponse([]byte(`{}`)); errors.Is(err, errors.ErrUnsupported) {
			continue // the dialect does not forward whole responses
		}
		checked++
		t.Run(name, func(t *testing.T) {
			if rawMedia[name] {
				for _, c := range refused {
					if _, err := a.ScanResponse([]byte(c.body)); err != nil {
						t.Errorf("%s (raw media) refused %s: %v", name, c.what, err)
					}
				}
				return
			}
			if len(answers[name])+len(answerBodies[name]) == 0 {
				t.Fatalf("%s forwards whole responses, but no answer of it is listed here (answerFiles, answerBodies)", name)
			}
			for _, f := range answers[name] {
				if _, err := a.ScanResponse(read(t, f)); err != nil {
					t.Errorf("%s: %v", f, err)
				}
			}
			for i, b := range answerBodies[name] {
				if _, err := a.ScanResponse([]byte(b)); err != nil {
					t.Errorf("answer %d: %v", i, err)
				}
			}
			foreign := struct{ what, body string }{"an Anthropic message", string(message)}
			if anthropicFamily[name] {
				foreign = struct{ what, body string }{"a chat completion", string(completion)}
			}
			cases := append(append([]struct{ what, body string }(nil), refused...), foreign)
			for _, f := range ownErrors[name] {
				cases = append(cases, struct{ what, body string }{f, string(read(t, filepath.Join(root, f)))})
			}
			for i, b := range ownErrorBodies[name] {
				cases = append(cases, struct{ what, body string }{fmt.Sprintf("own error %d", i), b})
			}
			for _, c := range cases {
				if c.what == "text" && textAnswers[name] {
					if _, err := a.ScanResponse([]byte(c.body)); err != nil {
						t.Errorf("a text answer refused: %v", err)
					}
					continue
				}
				r, err := a.ScanResponse([]byte(c.body))
				switch {
				case err == nil:
					t.Errorf("%s taken as an answer: %s", c.what, r.Body())
				case !errors.Is(err, dialect.ErrNotDialectBody):
					t.Errorf("%s: %v, not ErrNotDialectBody", c.what, err)
				case !strings.Contains(err.Error(), name):
					t.Errorf("%s: the error does not name the dialect: %v", c.what, err)
				}
			}
		})
	}
	if checked < 50 {
		t.Errorf("%d dialects forward whole responses; the registry lists fewer than expected", checked)
	}
	for _, m := range []map[string][]string{answerFiles, answerBodies, ownErrors, ownErrorBodies} {
		for name := range m {
			if _, err := dialect.Lookup[dialect.Dialect](name); err != nil {
				t.Errorf("listed here: %v", err)
			}
		}
	}
}

// ReadRawResponse of a 200 whose body is an HTML page (a proxy's) refuses it, naming the dialect.
func TestReadRawResponseRefusesHTML(t *testing.T) {
	a := chatAPI(t, "openai.chat_completions")
	_, err := a.ReadRawResponse(upstream([]byte("<!DOCTYPE html><html><body>Service Unavailable</body></html>")))
	if !errors.Is(err, dialect.ErrNotDialectBody) || !strings.Contains(err.Error(), "openai.chat_completions") {
		t.Fatalf("an HTML page read as an answer: %v", err)
	}
}
