package livetest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
)

// fakeDeepSeek answers DeepSeek's Chat Completions with the codec's samples of DeepSeek's documented
// answers (dialect/openai/chat/testdata), after checking the request goes where the catalog says.
type fakeDeepSeek struct{ t *testing.T }

func (f fakeDeepSeek) RoundTrip(r *http.Request) (*http.Response, error) {
	if got := r.URL.String(); got != "https://api.deepseek.com/chat/completions" {
		f.t.Errorf("request to %s", got)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
		f.t.Errorf("authorization %q", got)
	}
	var body struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	b, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(b, &body); err != nil || body.Model != "deepseek-flash" {
		f.t.Errorf("request body %s (%v)", b, err)
	}
	name, ct := "response_deepseek.json", "application/json"
	if body.Stream {
		name, ct = "stream_deepseek.sse", "text/event-stream"
	}
	data, err := os.ReadFile("../../dialect/openai/chat/testdata/" + name)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(bytes.NewReader(data)),
		Request: r}, nil
}

// The runner's chat checks pass on DeepSeek's documented answers, and record their rows; the tool and
// thinking checks skip on a view whose catalog facts are taken away.
func TestRunnerOffline(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	tg, ok := names(Targets(cat, env(nil)))["deepseek/api/api/openai.chat_completions"]
	if !ok {
		t.Fatal("no DeepSeek Chat Completions target")
	}
	cs, _, err := Candidates(cat, tg, nil, time.Now())
	if err != nil || len(cs) == 0 {
		t.Fatalf("candidates %v, %v", cs, err)
	}
	c := cs[0]
	if c.ID != "deepseek-flash" {
		t.Skipf("the catalog's cheapest DeepSeek model is now %s; the samples answer as deepseek-flash", c.ID)
	}
	v := *c.Model
	v.Tools, v.Thinking = nil, nil
	c.Model = &v
	acc, missing, err := Resolve(tg, env(map[string]string{"AW_DEEPSEEK_API_KEY": "test-key"}))
	if err != nil || len(missing) > 0 || acc.Auth != auth.Bearer("test-key") {
		t.Fatalf("access %+v, missing %v, %v", acc, missing, err)
	}
	rowsMu.Lock()
	before := len(rows)
	rowsMu.Unlock()
	t.Run("run", newRunner(tg, c, acc, fakeDeepSeek{t}).run)
	rowsMu.Lock()
	got := append([]row(nil), rows[before:]...)
	rows = rows[:before]
	rowsMu.Unlock()
	want := map[string]string{"basic": "ok", "stream": "ok", "tool": "skip", "thinking": "skip"}
	if len(got) != len(want) {
		t.Errorf("rows %+v", got)
	}
	for _, r := range got {
		if want[r.check] != r.result {
			t.Errorf("%s: %s (%s), want %s", r.check, r.result, r.note, want[r.check])
		}
	}
}

// fakeOpenAIAudio answers OpenAI's speech, transcription and embedding endpoints. The transcription
// answers are the codec's samples of OpenAI's documented answers (dialect/openai/transcriptions/testdata);
// the speech answer's bytes and the SSE capture's answer are stand-ins (no vendor sample: the codec reads
// the audio's bytes as they are, and a capture is never decoded); the embedding answer is the shape of the
// reference's example (dialect/openai/embeddings/testdata/response_openai.json) with a record for each of
// the probe's two inputs.
type fakeOpenAIAudio struct{ t *testing.T }

func (f fakeOpenAIAudio) RoundTrip(r *http.Request) (*http.Response, error) {
	if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
		f.t.Errorf("authorization %q", got)
	}
	b, _ := io.ReadAll(r.Body)
	answer := func(ct string, body []byte) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(bytes.NewReader(body)),
			Request: r}, nil
	}
	file := func(name, ct string) (*http.Response, error) {
		data, err := os.ReadFile("../../dialect/openai/transcriptions/testdata/" + name)
		if err != nil {
			return nil, err
		}
		return answer(ct, data)
	}
	switch r.URL.String() {
	case "https://api.openai.com/v1/audio/speech":
		var body struct {
			Model        string `json:"model"`
			Input        string `json:"input"`
			StreamFormat string `json:"stream_format"`
		}
		if err := json.Unmarshal(b, &body); err != nil || body.Input != SpeechText {
			f.t.Errorf("speech request %s (%v)", b, err)
		}
		if body.StreamFormat == "sse" {
			return answer("text/event-stream", []byte("data: stand-in\n\n"))
		}
		return answer("audio/mpeg", append([]byte("ID3"), make([]byte, 64)...))
	case "https://api.openai.com/v1/audio/transcriptions":
		if !bytes.Contains(b, []byte("filename=\"speech.mp3\"")) {
			f.t.Errorf("transcription request without the speech probe's mp3: %.300q", b)
		}
		if bytes.Contains(b, []byte("name=\"stream\"\r\n\r\ntrue")) {
			return file("stream_openai.sse", "text/event-stream")
		}
		return file("response_json.json", "application/json")
	case "https://api.openai.com/v1/embeddings":
		return answer("application/json", []byte(`{"object": "list", "data": [
  {"object": "embedding", "embedding": [0.26726124, 0.53452248, 0.80178373], "index": 0},
  {"object": "embedding", "embedding": [0.80178373, 0.53452248, 0.26726124], "index": 1}],
  "model": "text-embedding-3-small", "usage": {"prompt_tokens": 22, "total_tokens": 22}}`))
	}
	f.t.Errorf("request to %s", r.URL)
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(nil)), Request: r}, nil
}

// runRows runs a runner and returns the rows it recorded, taking them out of the summary.
func runRows(t *testing.T, name string, r *runner) map[string]row {
	t.Helper()
	rowsMu.Lock()
	before := len(rows)
	rowsMu.Unlock()
	t.Run(name, r.run)
	rowsMu.Lock()
	got := append([]row(nil), rows[before:]...)
	rows = rows[:before]
	rowsMu.Unlock()
	out := map[string]row{}
	for _, x := range got {
		t.Logf("%s: %s: %s", x.check, x.result, x.note)
		out[x.check] = x
	}
	return out
}

// The speech, transcription and embedding checks pass on OpenAI's answers: the speech probe's audio is
// transcribed back, the usage is priced through package pricing, and the capture of the SSE speech
// stream writes the request with stream_format sse and the raw answer under AW_LIVE_CAPTURE_DIR.
func TestRunnerAudioOffline(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	fixtures.Lock()
	saved := fixtures.list
	fixtures.list = nil
	fixtures.Unlock()
	t.Cleanup(func() {
		fixtures.Lock()
		fixtures.list = saved
		fixtures.Unlock()
	})
	capture := t.TempDir()
	t.Setenv(EnvCapture, capture)
	ts := names(Targets(cat, env(nil)))
	pick := func(name, id string) (Target, Candidate, Access) {
		t.Helper()
		tg, ok := ts[name]
		if !ok {
			t.Fatalf("no target %s", name)
		}
		cs, _, err := Candidates(cat, tg, nil, time.Now())
		if err != nil || len(cs) == 0 {
			t.Fatalf("%s: candidates %v, %v", name, cs, err)
		}
		c := cs[0]
		for _, x := range cs {
			if x.ID == id {
				c = x
			}
		}
		if id != "" && c.ID != id {
			t.Skipf("%s is no longer a candidate of %s", id, name)
		}
		acc, missing, err := Resolve(tg, env(map[string]string{"AW_OPENAI_API_KEY": "test-key"}))
		if err != nil || len(missing) > 0 {
			t.Fatalf("access %+v, missing %v, %v", acc, missing, err)
		}
		return tg, c, acc
	}
	expect := func(got map[string]row, want map[string]string) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("rows %+v", got)
		}
		for check, res := range want {
			if r := got[check]; r.result != res {
				t.Errorf("%s: %s (%s), want %s", check, r.result, r.note, res)
			}
		}
	}

	tg, c, acc := pick("openai/api/api/openai.audio_speech", "")
	// The catalog states no character counting rule for OpenAI's speech models; the probe is priced with
	// one here, as the pricing page counts characters.
	v := *c.Model
	sp := catalog.Speech{}
	if v.Speech != nil {
		sp = *v.Speech
	}
	sp.BilledCharacters = &catalog.BilledCharacters{Counts: "code_points"}
	v.Speech, c.Model = &sp, &v
	got := runRows(t, "speech", newRunner(tg, c, acc, fakeOpenAIAudio{t}))
	expect(got, map[string]string{"speech": "ok", "speech_stream": "ok", "capture": "ok"})
	if !strings.Contains(got["speech"].note, "text_in_characters=44") {
		t.Errorf("speech note %q", got["speech"].note)
	}
	req, err := os.ReadFile(filepath.Join(capture, "openai", "api", "api", "openai.audio_speech", "speech_sse.request.json"))
	if err != nil || !bytes.Contains(req, []byte(`\"stream_format\":\"sse\"`)) && !bytes.Contains(req, []byte(`"stream_format": "sse"`)) {
		t.Errorf("captured request %s (%v)", req, err)
	}
	if b, err := os.ReadFile(filepath.Join(capture, "openai", "api", "api", "openai.audio_speech", "speech_sse.body")); err != nil ||
		string(b) != "data: stand-in\n\n" {
		t.Errorf("captured body %q (%v)", b, err)
	}

	tg, c, acc = pick("openai/api/api/openai.audio_transcriptions", "gpt-4o-transcribe")
	got = runRows(t, "transcription", newRunner(tg, c, acc, fakeOpenAIAudio{t}))
	expect(got, map[string]string{"transcription": "ok", "transcription_stream": "ok"})

	tg, c, acc = pick("openai/api/api/openai.embeddings", "text-embedding-3-small")
	got = runRows(t, "embedding", newRunner(tg, c, acc, fakeOpenAIAudio{t}))
	expect(got, map[string]string{"embedding": "ok"})
	if !strings.Contains(got["embedding"].note, "2 vector(s) of 3 dimensions") {
		t.Errorf("embedding note %q", got["embedding"].note)
	}
}
