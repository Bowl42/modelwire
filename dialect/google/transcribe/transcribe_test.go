package transcribe

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Request bodies (testdata/request_*.json) copied from the REST examples of https://aistudio.google.com/docs/transcribe.md (read
// 2026-11-20); the file URI is the page's placeholder.
var (
	quickstart       = sample("request_quickstart.json")
	languageAuto     = sample("request_language_auto.json")
	customVocabulary = sample("request_custom_vocabulary.json")
	timestamps       = sample("request_timestamps.json")
	smart            = sample("request_smart.json")
	voiceEdit        = sample("request_voice_edit.json")
)

// The guide's combined example (diarization with timestamps) is a generation_config fragment; it is put
// in the quickstart's body in testdata (a minimal edit of the documented examples).
var diarizationTimestamps = sample("request_diarization_timestamps.json")

// sample reads a testdata file.
func sample(name string) string {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		panic(err)
	}
	return string(b)
}

func inbound(body string) *wire.Inbound {
	return &wire.Inbound{Method: "POST", Path: Path, Body: []byte(body)}
}

func canon(t *testing.T, b []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// Every documented body decodes, encodes to the same JSON, and a second round trip is byte-equal; a
// strict reading finds no issue.
func TestDocumentedRequests(t *testing.T) {
	c := codec{}
	for name, body := range map[string]string{"quickstart": quickstart, "language_auto": languageAuto,
		"custom_vocabulary": customVocabulary, "timestamps": timestamps, "smart": smart, "voice_edit": voiceEdit,
		"diarization_timestamps": diarizationTimestamps} {
		t.Run(name, func(t *testing.T) {
			r, err := c.DecodeRequest(inbound(body))
			if err != nil {
				t.Fatal(err)
			}
			if r.Model != "gemini-3.5-transcribe" {
				t.Errorf("model %q", r.Model)
			}
			var d wire.Diagnosis
			c.CheckRequest(r, wire.EncodeOptions{}, &d)
			if len(d.Issues) > 0 {
				t.Fatalf("issues: %v", d.Issues)
			}
			out, err := c.EncodeRequest(r, wire.EncodeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := canon(t, out.Body.Flat()), canon(t, []byte(body)); got != want {
				t.Errorf("encoded\n%s\nwant\n%s", got, want)
			}
			r2, err := c.DecodeRequest(out.Inbound())
			if err != nil {
				t.Fatal(err)
			}
			out2, err := c.EncodeRequest(r2, wire.EncodeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out.Body.Flat(), out2.Body.Flat()) {
				t.Errorf("not byte-equal:\n%s\n%s", out.Body.Flat(), out2.Body.Flat())
			}
			issues, err := c.DecodeStrict(inbound(body))
			if err != nil || len(issues) > 0 {
				t.Errorf("strict: %v %v", issues, err)
			}
		})
	}
}

func TestDecodeFields(t *testing.T) {
	c := codec{}
	r, err := c.DecodeRequest(inbound(diarizationTimestamps))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Timestamps, []string{"word"}) || r.Diarize == nil || !*r.Diarize || r.Audio.URL != "YOUR_FILE_URI" {
		t.Errorf("%+v", r)
	}
	if _, ok := r.Extra.Of(Name)["transcription_config"]; ok {
		t.Errorf("a verbatim mode read whole is not kept: %s", r.Extra.Of(Name)["transcription_config"])
	}
	r, _ = c.DecodeRequest(inbound(customVocabulary))
	if len(r.Keywords) != 3 || r.Keywords[1].Text != "Kubernetes" {
		t.Errorf("keywords %+v", r.Keywords)
	}
	// smart mode stays in Extra where the catalog's parameter transcription_config.mode reads it
	r, _ = c.DecodeRequest(inbound(smart))
	if got := string(r.Extra.Of(Name)["transcription_config"]); got != `{"mode":"smart"}` {
		t.Errorf("smart kept as %s", got)
	}
	// a Files API URI is a file id
	r, _ = c.DecodeRequest(inbound(`{"model":"gemini-3.5-transcribe","input":[{"type":"audio","uri":"https://generativelanguage.googleapis.com/v1beta/files/abc","mime_type":"audio/mp3"}]}`))
	if r.Audio.FileID != "https://generativelanguage.googleapis.com/v1beta/files/abc" || r.Audio.URL != "" {
		t.Errorf("%+v", r.Audio)
	}
}

// Inline bytes are written as the reference's AudioContent example writes them, base64 as a lazy
// segment, with the sample rate and channels.
func TestInlineAudio(t *testing.T) {
	c := codec{}
	audio := []byte("RIFF....WAVEfmt ")
	rate, ch := 16000, 1
	r := &neutral.TranscriptionRequest{Model: "gemini-3.5-transcribe", Audio: neutral.Media{MIMEType: "audio/wav", Data: audio},
		Input: neutral.AudioFormat{SampleRate: &rate, Channels: &ch}, Languages: []string{"es-ES"}}
	var d wire.Diagnosis
	c.CheckRequest(r, wire.EncodeOptions{}, &d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	out, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"gemini-3.5-transcribe","input":[{"type":"audio","mime_type":"audio/wav","data":"` +
		base64.StdEncoding.EncodeToString(audio) + `","sample_rate":16000,"channels":1}],"generation_config":{"transcription_config":{"language_codes":["es-ES"]}}}`
	if got := string(out.Body.Flat()); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if out.Path != "v1beta/interactions" || out.Body.Len() != int64(len(want)) {
		t.Errorf("path %s len %d", out.Path, out.Body.Len())
	}
	back, err := c.DecodeRequest(out.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back.Audio.Data, audio) || *back.Input.SampleRate != 16000 || *back.Input.Channels != 1 {
		t.Errorf("%+v", back)
	}
}

func TestCheckRequest(t *testing.T) {
	c := codec{}
	w := 2
	tr := true
	r := &neutral.TranscriptionRequest{Task: neutral.TaskTranslate, Prompt: "p", Format: "srt", Temperature: new(float64),
		Keywords: []neutral.Keyword{{Text: "k", Weight: &w}}, Timestamps: []string{"segment"}, Stream: neutral.FramingEvents,
		Deferred: true, Speakers: &neutral.SpeakerHints{}, Diarize: &tr}
	r.Extra.Set(Name, "transcription_config", json.RawMessage(`{"mode":"smart"}`))
	var d wire.Diagnosis
	c.CheckRequest(r, wire.EncodeOptions{}, &d)
	var got []string
	for _, is := range d.Issues {
		if is.Scope != wire.ScopeDialect {
			t.Errorf("scope %v", is)
		}
		got = append(got, is.Path+" "+is.Code)
	}
	want := []string{"model field_required", "audio field_required", "task operation_unrepresentable", "prompt field_unrepresentable",
		"temperature field_unrepresentable", "speakers field_unrepresentable", "format value_unsupported",
		"keywords[0].weight field_unrepresentable", "timestamps[0] value_unsupported", "timestamps field_unrepresentable",
		"stream stream_unsupported", "deferred field_unrepresentable"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	// deterministic
	var d2 wire.Diagnosis
	c.CheckRequest(r, wire.EncodeOptions{}, &d2)
	if !reflect.DeepEqual(d.Issues, d2.Issues) {
		t.Error("issue order differs")
	}
	clean := &neutral.TranscriptionRequest{Model: "gemini-3.5-transcribe", Audio: neutral.Media{URL: "gs://b/a.mp3"},
		Languages: []string{"en-US"}, Timestamps: []string{"word"}}
	if n := testing.AllocsPerRun(100, func() {
		var d wire.Diagnosis
		c.CheckRequest(clean, wire.EncodeOptions{}, &d)
	}); n != 0 {
		t.Errorf("a clean check allocates %v times", n)
	}
}

// With a catalog model, the catalog's facts are checked too (a fixture built here: the keyword and
// diarization not_with constraint of gemini-3.5-transcribe, its word timestamps).
func TestCheckCatalog(t *testing.T) {
	m := &catalog.Model{ID: "gemini-3.5-transcribe", Tasks: []string{"speech_to_text"},
		Transcription: &catalog.Transcription{TranscriptionLimits: catalog.TranscriptionLimits{Timestamps: []string{"word"}}},
		Constraints:   []catalog.Constraint{{Target: "request_fields.keywords", Effect: "not_with", With: "request_fields.diarize"}}}
	tr := true
	r := &neutral.TranscriptionRequest{Model: "gemini-3.5-transcribe", Audio: neutral.Media{URL: "gs://b/a.mp3"},
		Keywords: []neutral.Keyword{{Text: "Gemini"}}, Diarize: &tr}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{Model: m}, d)
	found := false
	for _, is := range d.Issues {
		found = found || is.Code == "field_conflict" && is.Scope == wire.ScopeModel
	}
	if !found {
		t.Errorf("no field_conflict: %v", d.Issues)
	}
}

// What the view has no place for is an issue, in the body's order; members of the wrong type are errors.
func TestDecodeStrict(t *testing.T) {
	c := codec{}
	body := `{"model":"gemini-3.5-transcribe","system_instruction":"be terse","input":[{"type":"audio","uri":"gs://b/a.mp3"},{"type":"text","text":"and summarize"}],
		"tools":[{"type":"google_search"}],"generation_config":{"thinking_level":"low","transcription_config":{"language_codes":["en-US"]}},"store":false,"stream":true}`
	issues, err := c.DecodeStrict(inbound(body))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, is := range issues {
		if is.Kind != wire.Unrepresentable || is.Scope != wire.ScopeDialect {
			t.Errorf("%+v", is)
		}
		paths = append(paths, is.Path)
	}
	if want := []string{"system_instruction", "input[1]", "tools", "generation_config.thinking_level", "stream"}; !reflect.DeepEqual(paths, want) {
		t.Errorf("got %v want %v", paths, want)
	}
	if issues, _ := c.DecodeStrict(inbound(`{"model":"gemini-3.8-flash","input":"Hello, how are you?"}`)); len(issues) != 1 || issues[0].Path != "input" {
		t.Errorf("text input: %v", issues)
	}
	if _, err := c.DecodeStrict(inbound(`{"model":1,"input":[]}`)); err == nil {
		t.Error("a model that is not a string reads")
	}
	// the non-strict reading keeps what it can and refuses a body that is not one audio input
	if _, err := c.DecodeRequest(inbound(body)); err == nil {
		t.Error("two inputs decode")
	}
	r, err := c.DecodeRequest(inbound(`{"model":"m","input":[{"type":"audio","uri":"gs://b/a.mp3"}],"tools":[],"generation_config":{"seed":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := c.EncodeRequest(r, wire.EncodeOptions{})
	if got := string(out.Body.Flat()); got != `{"model":"m","input":[{"type":"audio","uri":"gs://b/a.mp3"}],"generation_config":{"seed":1},"tools":[]}` {
		t.Errorf("kept: %s", got)
	}
}

func TestDuplicates(t *testing.T) {
	c := codec{}
	for _, b := range []string{`{"model":"a","model":"b","input":[]}`,
		`{"model":"a","input":[{"type":"audio","uri":"x","uri":"y"}]}`,
		`{"model":"a","input":[{"type":"audio","uri":"x"}],"generation_config":{"transcription_config":{"mode":"smart","mode":"verbatim"}}}`} {
		if _, err := c.DecodeRequest(inbound(b)); err == nil || !strings.Contains(err.Error(), "twice") {
			t.Errorf("%s: %v", b, err)
		}
	}
	if _, err := c.Peek(inbound(`{"model":"a","model":"b"}`)); err == nil {
		t.Error("peek: model twice")
	}
	p, err := c.Peek(inbound(quickstart))
	if err != nil || p.Model != "gemini-3.5-transcribe" || p.Stream {
		t.Errorf("%+v %v", p, err)
	}
}

// The answer of the guide's "Parsing transcription output" REST example
// (https://aistudio.google.com/docs/transcribe.md, read 2026-11-20).
var parsed = sample("response_parsed.json")

func TestResponse(t *testing.T) {
	c := codec{}
	r, err := c.DecodeResponse(wire.JSONResponse([]byte(parsed)))
	if err != nil {
		t.Fatal(err)
	}
	want := []neutral.Word{{Text: "Hello", Start: 0.1, End: 0.4, Speaker: "spk_1"}, {Text: "world", Start: 0.5, End: 0.8, Speaker: "spk_1"}}
	for i := range r.Words {
		r.Words[i].Extra = nil
	}
	if r.Text != "Hello world" || !reflect.DeepEqual(r.Words, want) {
		t.Errorf("%q %+v", r.Text, r.Words)
	}
	r, _ = c.DecodeResponse(wire.JSONResponse([]byte(parsed)))
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, w := canon(t, out.Body), canon(t, []byte(parsed)); got != w {
		t.Errorf("encoded\n%s\nwant\n%s", got, w)
	}
	r2, _ := c.DecodeResponse(out)
	out2, _ := c.EncodeResponse(r2, wire.ResponseOptions{})
	if !bytes.Equal(out.Body, out2.Body) {
		t.Errorf("not byte-equal\n%s\n%s", out.Body, out2.Body)
	}
	// another dialect's answer: what the Interaction has no place for is lost
	d := &wire.Diagnosis{}
	sec := neutral.Decimal("3.5")
	_, err = c.EncodeResponse(&neutral.TranscriptionResponse{Text: "hi", Languages: []string{"en"}, Seconds: &sec,
		Words: []neutral.Word{{Text: "hi", End: 0.25, SegmentID: "s0"}}}, wire.ResponseOptions{Diag: d})
	if err != nil {
		t.Fatal(err)
	}
	var lost []string
	for _, is := range d.Issues {
		lost = append(lost, is.Path)
	}
	if !reflect.DeepEqual(lost, []string{"languages[0]", "seconds", "words[0].segment_id"}) {
		t.Errorf("lost %v", lost)
	}
}

// Usage of the reference's Simple Request example response
// (https://aistudio.google.com/api-reference/interactions-api/create-interaction.md, read 2026-11-20).
var usageExample = sample("response_usage.json")

func TestUsage(t *testing.T) {
	c := codec{}
	r, err := c.DecodeResponse(wire.JSONResponse([]byte(usageExample)))
	if err != nil {
		t.Fatal(err)
	}
	u := r.Usage
	all := neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens | neutral.UsageCacheReadTokens | neutral.UsageToolInputTokens
	if u.InputTokens != 7 || u.OutputTokens != 42 || u.ReasoningTokens != 22 || u.Reported != all || u.InputByModality["text"] != 7 ||
		len(u.Units) != 0 || !bytes.HasPrefix(u.Raw, []byte(`{"input_tokens_by_modality"`)) {
		t.Errorf("%+v", u)
	}
	out, _ := c.EncodeResponse(r, wire.ResponseOptions{})
	if got, w := canon(t, out.Body), canon(t, []byte(usageExample)); got != w {
		t.Errorf("encoded\n%s\nwant\n%s", got, w)
	}
	sc, err := c.ScanBody([]byte(usageExample))
	if err != nil || sc.Usage == nil || sc.Usage.InputTokens != 7 || usageExample[sc.Model.Start:sc.Model.End] != "gemini-3.8-flash" {
		t.Errorf("%+v %v", sc, err)
	}
}

// The error body of https://aistudio.google.com/docs/api-errors.md (read 2026-11-20).
func TestErrors(t *testing.T) {
	c := codec{}
	body := `{"error":{"code":"invalid_request","message":"The value 'invalid_tool_type_xyz' is not supported for 'type' at 'tools[0]'."}}`
	e := c.DecodeError(&wire.Response{Status: 400, Body: []byte(body)})
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "invalid_request" || !strings.HasPrefix(e.Message, "The value") {
		t.Errorf("%+v", e)
	}
	out := c.EncodeError(e)
	if out.Status != 400 || canon(t, out.Body) != canon(t, []byte(body)) {
		t.Errorf("%d %s", out.Status, out.Body)
	}
	e = c.DecodeError(&wire.Response{Status: 402, Body: []byte(`{"error":{"code":"payment_required","message":"x"}}`)})
	if e.Kind != neutral.ErrPayment || e.Reason != neutral.ReasonInsufficientBalance {
		t.Errorf("%+v", e)
	}
}
