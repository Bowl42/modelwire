package crosstest

import (
	"bytes"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The speech, transcription and embedding dialects of the matrix: every request sample decoded and
// encoded into every other dialect of its kind, decoded back, and every difference no issue names
// reported as a silent loss; the same for every response sample. Models are left empty: what the catalog
// says against a request is the checks' business (TestKindChecks), the matrix is about the wire.
var speechDialects = []mediaDialect{
	{"dashscope.audio_generation", "dashscope/audiogeneration", ""},
	{"dashscope.minimax_speech", "dashscope/minimaxspeech", ""},
	{"dashscope.qwen_tts", "dashscope/qwentts", ""},
	{"dashscope.speech_synthesizer", "dashscope/speechsynthesizer", ""},
	{"deepseek.tts", "deepseek/tts", ""},
	{"fal.queue_speech", "fal/speech", ""},
	{"google.speech", "google/speech", ""},
	{"kling.audio_tts", "kling/audiotts", ""},
	{"minimax.t2a", "minimax/t2a", ""},
	{"minimax.t2a_async", "minimax/t2aasync", ""},
	{"openai.audio_speech", "openai/speech", ""},
	{"volcspeech.tts", "volcspeech/tts", ""},
	{"volcspeech.tts_async", "volcspeech/ttsasync", ""},
	{"volcspeech.tts_sync", "volcspeech/ttssync", ""},
	{"zhipu.audio_speech", "zhipu/speech", ""},
}

var transcriptionDialects = []mediaDialect{
	{"dashscope.asr_compatible", "dashscope/asrcompatible", ""},
	{"dashscope.audio_asr", "dashscope/audioasr", ""},
	{"dashscope.file_transcription", "dashscope/filetranscription", ""},
	{"dashscope.filetrans", "dashscope/filetrans", ""},
	{"dashscope.qwen_asr", "dashscope/qwenasr", ""},
	{"deepseek.asr", "deepseek/asr", ""},
	{"fal.queue_transcriptions", "fal/transcriptions", ""},
	{"google.transcribe", "google/transcribe", ""},
	{"minimax.speech_to_text", "minimax/speechtotext", ""},
	{"openai.audio_transcriptions", "openai/transcriptions", ""},
	{"openai.audio_translations", "openai/transcriptions", ""},
	{"volcspeech.asr_file", "volcspeech/asrfile", ""},
	{"volcspeech.asr_flash", "volcspeech/asrflash", ""},
}

var embeddingDialects = []mediaDialect{
	{"ark.multimodal_embeddings", "ark/multimodalembeddings", ""},
	{"bedrock.cohere_embed", "bedrock/cohereembed", ""},
	{"bedrock.nova_embeddings", "bedrock/novaembed", ""},
	{"bedrock.titan_multimodal_embeddings", "bedrock/titanembed", ""},
	{"bedrock.titan_text_embeddings", "bedrock/titanembed", ""},
	{"dashscope.multimodal_embedding", "dashscope/multimodalembedding", ""},
	{"dashscope.text_embedding", "dashscope/textembedding", ""},
	{"google.embed_content", "google/embedcontent", ""},
	{"google.predict_embeddings", "google/predictembeddings", ""},
	{"openai.embeddings", "openai/embeddings", ""},
	{"twelvelabs.embed", "twelvelabs/embed", ""},
}

// wireIDs are the model ids requests carry into a dialect of the matrix that has no catalog model given,
// where its wire needs one (an InvokeModel path, a resource header): the ids its documentation uses.
var wireIDs = map[string]string{
	"bedrock.cohere_embed":                "cohere.embed-v4:0",
	"bedrock.nova_embeddings":             "amazon.nova-2-multimodal-embeddings-v1:0",
	"bedrock.titan_multimodal_embeddings": "amazon.titan-embed-image-v1",
	"bedrock.titan_text_embeddings":       "amazon.titan-embed-text-v2:0",
}

// Every speech, transcription and embedding codec of the module is in the matrix.
func TestAudioMatrixCoversEveryDialect(t *testing.T) {
	in := map[string]bool{}
	for _, l := range [][]mediaDialect{speechDialects, transcriptionDialects, embeddingDialects} {
		for _, d := range l {
			in[d.name] = true
		}
	}
	for _, n := range dialect.Names() {
		_, sp := wire.CodecOf[wire.SpeechCodec](n)
		_, tr := wire.CodecOf[wire.TranscriptionCodec](n)
		_, em := wire.CodecOf[wire.EmbeddingCodec](n)
		if (sp == nil || tr == nil || em == nil) && !in[n] {
			t.Errorf("%s is a speech, transcription or embedding dialect the matrix does not cover", n)
		}
	}
}

func richSpeechRequest() *neutral.SpeechRequest {
	return &neutral.SpeechRequest{Model: "m", Text: "Hello there.", SSML: true,
		Turns: []neutral.SpeechTurn{{Speaker: "A", Text: "Hi.", Style: "cheerful", Extra: neutral.Extra{"x.dialect": {"pause": raw(`1`)}}},
			{Speaker: "B", Text: "Hello."}},
		Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy", Custom: true, Provider: "openai", Site: "openai", Origin: "openai.audio_speech"},
			Reference:     &neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF")},
			ReferenceText: "a sample",
			Mix:           []neutral.VoiceWeight{{Voice: neutral.VoiceRef{ID: "v1"}, Weight: 60}, {Voice: neutral.VoiceRef{ID: "v2"}, Weight: 40}},
			Extra:         neutral.Extra{"x.dialect": {"tone": raw(`"warm"`)}}},
		Voices:       []neutral.SpeakerVoice{{Speaker: "A", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "v1"}}}, {Speaker: "B", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "v2"}}}},
		Instructions: "calm", Language: "en", Speed: ptr(1.25),
		Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3", SampleRate: ptr(24000), Channels: ptr(1), Bitrate: ptr(128000),
			PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}},
		Timestamps: []string{"word"}, Seed: ptr(int64(7)), Deliver: neutral.DeliverURL, Stream: neutral.FramingEvents, Deferred: true,
		User: "u-1", Extra: neutral.Extra{"openai.audio_speech": {"x_flag": raw(`true`)}}}
}

func richTranscriptionRequest() *neutral.TranscriptionRequest {
	return &neutral.TranscriptionRequest{Model: "m", Audio: neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF....WAVE"), Filename: "a.wav"},
		Input: neutral.AudioFormat{Container: "wav", Codec: "pcm", SampleRate: ptr(16000), Channels: ptr(1), Bitrate: ptr(256000),
			PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}},
		Task: neutral.TaskTranscribe, Target: "en", Languages: []string{"en", "zh"}, Prompt: "names: Ada",
		Keywords: []neutral.Keyword{{Text: "Ada", Weight: ptr(3)}}, Format: "json", Timestamps: []string{"word", "segment"},
		Diarize: ptr(true), Speakers: &neutral.SpeakerHints{Count: ptr(2), Known: []neutral.KnownSpeaker{{Name: "ada",
			Reference: neutral.Media{URL: "https://example.com/ada.wav"}}}},
		Temperature: ptr(0.2), Stream: neutral.FramingEvents, Deferred: true, User: "u-1",
		Extra: neutral.Extra{"openai.audio_transcriptions": {"x_flag": raw(`true`)}}}
}

func richEmbeddingRequest() *neutral.EmbeddingRequest {
	return &neutral.EmbeddingRequest{Model: "m",
		Inputs: []neutral.EmbeddingInput{
			{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a cat"}}, Title: "cats", Extra: neutral.Extra{"x.dialect": {"id": raw(`1`)}}},
			{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a dog"}, {Type: neutral.PartImage, Media: &neutral.Media{URL: "https://example.com/dog.png"}}}},
			{Tokens: []int{1, 2, 3}},
		},
		Dimensions: ptr(256), Types: []neutral.VectorType{neutral.VectorFloat, neutral.VectorInt8}, Purpose: "document",
		Instructions: "represent the text", Truncate: "end", Normalize: ptr(true), Packing: neutral.PackBase64,
		Output: &neutral.Media{URL: "s3://bucket/out/"}, Deferred: true, User: "u-1",
		Extra: neutral.Extra{"openai.embeddings": {"x_flag": raw(`true`)}}}
}

// Every field of the neutral speech, transcription and embedding request types is set in their fixtures.
func TestAudioFixturesSetEveryField(t *testing.T) {
	want, got := map[string]bool{}, map[string]bool{}
	for _, x := range []any{richSpeechRequest(), richTranscriptionRequest(), richEmbeddingRequest()} {
		allFields(reflect.TypeOf(x), want)
		setFields(reflect.ValueOf(x), got)
	}
	var missing []string
	for k := range want {
		if !got[k] && !strings.HasPrefix(k, "Media.") && !strings.HasPrefix(k, "Part.") && !chatPartMember(k) {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("the fixtures set no %s", strings.Join(missing, ", "))
	}
}

// chatPartMember reports whether a field belongs to what a neutral.Part carries for chat only (tool calls
// and results, reasoning, citations, cache marks, a spoken answer's audio and words), reached through an
// embedding input's parts: no embedding dialect has a place for any of it, so the fixtures set none.
func chatPartMember(k string) bool {
	for _, p := range []string{"Cache.", "Citation.", "Reasoning.", "ServerToolCall.", "ServerToolResult.", "SpokenAudio.",
		"ToolCall.", "ToolResult.", "Word."} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

func TestSpeechMatrix(t *testing.T) {
	mediaMatrix[neutral.SpeechRequest, neutral.SpeechResponse](t, "speech", registered(t, speechDialects),
		func(m string) *neutral.SpeechRequest {
			return &neutral.SpeechRequest{Model: m, Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}}}
		},
		func(r *neutral.SpeechRequest, m string) { r.Model = m }, MediaLosses[neutral.SpeechRequest], richSpeechRequest())
}

func TestTranscriptionMatrix(t *testing.T) {
	mediaMatrix[neutral.TranscriptionRequest, neutral.TranscriptionResponse](t, "transcription", registered(t, transcriptionDialects),
		func(m string) *neutral.TranscriptionRequest {
			return &neutral.TranscriptionRequest{Model: m, Audio: neutral.Media{URL: "https://example.com/a.wav"}}
		},
		func(r *neutral.TranscriptionRequest, m string) { r.Model = m }, TranscriptionRequestLosses, richTranscriptionRequest())
}

func TestEmbeddingMatrix(t *testing.T) {
	mediaMatrix[neutral.EmbeddingRequest, neutral.EmbeddingResponse](t, "embedding", registered(t, embeddingDialects),
		func(m string) *neutral.EmbeddingRequest {
			return &neutral.EmbeddingRequest{Model: m, Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}
		},
		func(r *neutral.EmbeddingRequest, m string) { r.Model = m }, EmbeddingRequestLosses, richEmbeddingRequest())
}

// registered are the dialects of a list that are registered: every one, once the module is complete
// (TestAudioMatrixCoversEveryDialect and TestCoverage hold the list to the registry).
func registered(t *testing.T, ds []mediaDialect) []mediaDialect {
	t.Helper()
	var out []mediaDialect
	for _, d := range ds {
		if _, err := wire.CodecOf[wire.Named](d.name); err == nil {
			out = append(out, d)
		} else {
			t.Errorf("%s: %v", d.name, err)
		}
	}
	return out
}

// EmbeddingRequestLosses compares an embedding request with what came back from another dialect: vector
// types that are float only read as no types (the neutral contract: empty Types is float), the rest as
// MediaLosses does.
func EmbeddingRequestLosses(a, b *neutral.EmbeddingRequest, ws []wire.Issue) []wire.Difference {
	ca, cb := *a, *b
	for _, r := range []*neutral.EmbeddingRequest{&ca, &cb} {
		if len(r.Types) > 0 && !slices.ContainsFunc(r.Types, func(t neutral.VectorType) bool { return t != neutral.VectorFloat }) {
			r.Types = nil
		}
	}
	// a type an issue removes leaves float alone, which is no types
	kept := ca.Types[:0:0]
	for i, t := range ca.Types {
		if !Covered(fmt.Sprintf("types[%d]", i), ws) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 1 && kept[0] == neutral.VectorFloat && cb.Types == nil {
		ca.Types = nil
	}
	// parts an issue removes shift the parts after them: compare what is left, in order
	ca.Inputs = slices.Clone(ca.Inputs)
	for i := range ca.Inputs {
		in := &ca.Inputs[i]
		var left []neutral.Part
		for j, p := range in.Parts {
			if !Covered(fmt.Sprintf("inputs[%d].parts[%d]", i, j), ws) {
				left = append(left, p)
			}
		}
		if len(left) < len(in.Parts) {
			in.Parts = left
		}
	}
	return MediaLosses(&ca, &cb, ws)
}

// TranscriptionRequestLosses compares a transcription request with what came back from another dialect:
// the transcribe task reads as no task (the neutral contract: Task is transcribe when empty), the rest as
// MediaLosses does.
func TranscriptionRequestLosses(a, b *neutral.TranscriptionRequest, ws []wire.Issue) []wire.Difference {
	ca, cb := *a, *b
	for _, r := range []*neutral.TranscriptionRequest{&ca, &cb} {
		if r.Task == neutral.TaskTranscribe {
			r.Task = ""
		}
	}
	return MediaLosses(&ca, &cb, ws)
}

// An upload's media metadata (a title, a context, a detail a transcription wire has no place for) is
// reported at the audio's own fields (audio.<field>), never dropped: a plain request that every
// transcription dialect taking uploads encodes, so the pair is not refused for something else.
func TestTranscriptionMediaFields(t *testing.T) {
	src := &neutral.TranscriptionRequest{Model: "m", Audio: neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF....WAVE"),
		Filename: "a.wav", Title: "a meeting", Context: "recorded on site", Detail: "high"}}
	encoded := map[string]bool{}
	for _, d := range registered(t, transcriptionDialects) {
		c := wire.MustCodec[wire.TranscriptionCodec](d.name)
		req := wire.WithoutFetchedTypes(src)
		if id := wireIDs[d.name]; id != "" {
			req.Model = id
		}
		if d.name == "openai.audio_translations" {
			req.Task = neutral.TaskTranslate
		}
		w, issues, err := encodeFixed(c, req, wire.EncodeOptions{})
		if err != nil {
			continue // a dialect that takes no upload (URL-only): refused, not lost
		}
		back, err := c.DecodeRequest(w.Inbound())
		if err != nil {
			t.Errorf("%s: its own encoding does not decode: %v", d.name, err)
			continue
		}
		encoded[d.name] = true
		if ls := TranscriptionRequestLosses(req, back, issues); len(ls) > 0 {
			t.Errorf("%s: silent losses: %v", d.name, ls)
		}
	}
	for _, n := range []string{"openai.audio_transcriptions", "fal.queue_transcriptions"} {
		if !encoded[n] {
			t.Errorf("%s: the plain upload was refused: the pair does not exercise the media fields", n)
		}
	}
}

// Encoding is deterministic: every request and response sample of every speech, transcription and
// embedding dialect, decoded once, encodes to the same bytes 20 times over (Go's map iteration order is
// random each time, so an order leak of any Extra, usage or header map shows).
func TestAudioDeterminism(t *testing.T) {
	audioDeterminism[neutral.SpeechRequest, neutral.SpeechResponse](t, registered(t, speechDialects))
	audioDeterminism[neutral.TranscriptionRequest, neutral.TranscriptionResponse](t, registered(t, transcriptionDialects))
	audioDeterminism[neutral.EmbeddingRequest, neutral.EmbeddingResponse](t, registered(t, embeddingDialects))
}

func audioDeterminism[Req, Resp any](t *testing.T, ds []mediaDialect) {
	t.Helper()
	checked := 0
	for _, d := range ds {
		c := wire.MustCodec[wire.Endpoint[Req, Resp]](d.name)
		path := ""
		if w, err := c.EncodeRequest(new(Req), wire.EncodeOptions{}); err == nil {
			path = w.Path
		}
		for _, f := range samples(t, d.pkg, "request") {
			req, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: path, Headers: http.Header{}, Body: read(t, f)})
			if err != nil {
				continue
			}
			var first []byte
			for i := range 20 {
				w, err := c.EncodeRequest(req, wire.EncodeOptions{})
				if err != nil {
					break
				}
				b := append(append([]byte(w.Method+" "+w.Path+"\n"), headerText(w.Headers)...), w.Body.Flat()...)
				if i == 0 {
					first, checked = b, checked+1
				} else if !bytes.Equal(b, first) {
					t.Errorf("%s (%s): encoding %d differs from encoding 0:\n%s\nencoding 0:\n%s", d.name, f, i, b, first)
					break
				}
			}
		}
		for _, f := range samples(t, d.pkg, "response", "poll", "result") {
			resp, err := c.DecodeResponse(wire.JSONResponse(read(t, f)))
			if err != nil {
				continue
			}
			var first []byte
			for i := range 20 {
				w, err := c.EncodeResponse(resp, wire.ResponseOptions{ListLoss: true, Diag: &wire.Diagnosis{}})
				if err != nil {
					break
				}
				b := append(append([]byte(strconv.Itoa(w.Status)+"\n"), headerText(w.Headers)...), w.Body...)
				if i == 0 {
					first, checked = b, checked+1
				} else if !bytes.Equal(b, first) {
					t.Errorf("%s (%s): response encoding %d differs from encoding 0", d.name, f, i)
					break
				}
			}
		}
	}
	if checked == 0 {
		t.Error("no sample encoded")
	}
	t.Logf("%d samples encoded 20 times each", checked)
}
