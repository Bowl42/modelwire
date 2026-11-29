package dialect_test

import (
	"sort"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	_ "github.com/Bowl42/modelwire/dialect/all"
	"github.com/Bowl42/modelwire/neutral"
)

// Every dialect of the catalog registry has a registered codec and every codec is registered under a
// registry dialect; each codec implements the contract of its registry kind and the extras listed below; a
// sibling dialect names a registered base that is no sibling itself.
func TestCoverage(t *testing.T) {
	reg := catalog.Vocabulary()
	registered := map[string]bool{}
	for _, name := range dialect.Names() {
		registered[name] = true
		if _, ok := reg.Dialects[name]; !ok {
			t.Errorf("%s is registered but not a registry dialect", name)
		}
	}
	names := make([]string, 0, len(reg.Dialects))
	for name := range reg.Dialects {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if nc := reg.Dialects[name].NoCodec; nc != nil {
			// catalogued without a codec: none may be registered (one written makes the marker wrong)
			if registered[name] {
				t.Errorf("%s: a codec is registered, but the registry says it has none (%s)", name, nc.Reason)
			}
			continue
		}
		if !registered[name] {
			t.Errorf("%s: no codec is registered", name)
			continue
		}
		d := reg.Dialects[name]
		if c, ok := kinds[d.Kind]; !ok {
			t.Errorf("%s: kind %q has no contract in this test", name, d.Kind)
		} else if err := c(name); err != nil {
			t.Errorf("%s as %s: %v", name, d.Kind, err)
		}
		if b := d.SiblingsOf; b != "" {
			if base, ok := reg.Dialects[b]; !ok || !registered[b] || base.SiblingsOf != "" {
				t.Errorf("%s: sibling of %s, which is no registered base dialect", name, b)
			}
		}
	}
	for name, more := range extras {
		if _, ok := reg.Dialects[name]; !ok {
			t.Errorf("%s is not a registry dialect", name)
		}
		for _, k := range more {
			if err := look[k](name); err != nil {
				t.Errorf("%s as %s: %v", name, k, err)
			}
		}
	}
	if _, err := wire.CodecOf[wire.ImageStreams]("xai.images"); err == nil {
		t.Error("xai.images does not stream")
	}
	if _, err := wire.CodecOf[wire.VideoCodec]("openai.images_edits"); err == nil {
		t.Error("an image codec taken for video")
	}
}

func is[C any](name string) error { _, err := wire.CodecOf[C](name); return err }

// kinds are the contract a codec of each registry kind implements.
var kinds = map[string]func(string) error{
	catalog.KindChat:           is[wire.Endpoint[neutral.Request, neutral.Response]],
	catalog.KindImages:         is[wire.ImageCodec],
	catalog.KindImagePrompts:   is[wire.ImagePromptCodec],
	catalog.KindVideos:         is[wire.VideoCodec],
	catalog.KindFiles:          is[wire.FileCodec],
	catalog.KindBatches:        is[wire.BatchCodec],
	catalog.KindModels:         is[wire.ModelsCodec],
	catalog.KindTokenCounts:    is[wire.CountTokensCodec],
	catalog.KindSpeech:         is[wire.SpeechCodec],
	catalog.KindTranscriptions: is[wire.TranscriptionCodec],
	catalog.KindEmbeddings:     is[wire.EmbeddingCodec],
}

// look are the contracts a codec adds to its kind's.
var look = map[string]func(string) error{
	"streams":                    is[wire.Codec],
	"jobs":                       is[wire.Jobs],
	"contents":                   is[wire.Contents],
	"image_streams":              is[wire.ImageStreams],
	"image_bodies":               is[wire.ImageBodies],
	"speech_streams":             is[wire.SpeechStreams],
	"transcription_streams":      is[wire.TranscriptionStreams],
	"embedding_bodies":           is[wire.EmbeddingBodies],
	"framings":                   is[wire.Framings],
	"field_paths":                is[wire.FieldPaths],
	"patcher":                    is[wire.Patcher],
	"body_patcher":               is[wire.BodyPatcher],
	"strict":                     is[wire.StrictDecoder],
	"audio_bodies":               is[wire.AudioBodies],
	"transcription_result_files": is[wire.ResultFiles[neutral.TranscriptionResponse]],
	"embedding_result_files":     is[wire.ResultFiles[neutral.EmbeddingResponse]],
	"cancels":                    is[wire.Cancels],
	"results":                    is[wire.Results],
}

// extras are the contracts each dialect's codec implements beyond its kind's.
var extras = map[string][]string{
	"anthropic.messages": {"streams"}, "openai.chat_completions": {"streams"}, "openai.responses": {"streams"},
	"openai.completions": {"streams"}, "google.generate_content": {"streams"}, "google.interactions": {"streams"},
	"bedrock.converse": {"streams"}, "bedrock.anthropic_messages": {"streams"}, "bedrock.meta_llama": {"streams"},
	"bedrock.mistral_text_completion": {"streams"}, "bedrock.nova_messages": {"streams"}, "ark.batch_chat": {"streams"},
	"dashscope.text_generation": {"streams"}, "dashscope.multimodal_generation": {"streams"},
	"minimax.chatcompletion_v2": {"streams"}, "zhipu.chat_async": {"jobs"},

	"openai.images_generations": {"image_bodies", "image_streams"}, "openai.images_edits": {"image_bodies", "image_streams"},
	"ark.images": {"image_streams"}, "openrouter.images": {"image_streams"},
	"xai.images": {"jobs"}, "dashscope.image2image": {"jobs"}, "dashscope.image_generation": {"jobs"},
	"dashscope.image_synthesis": {"jobs"}, "fal.queue_images": {"jobs"}, "kling.images": {"jobs"},
	"kling.images_generations": {"jobs"}, "kling.multi_image2image": {"jobs"}, "kling.omni_image": {"jobs"},
	"zhipu.images": {"jobs"},

	"ark.tasks": {"jobs"}, "bedrock.luma_ray": {"jobs"}, "dashscope.image2video": {"jobs"},
	"dashscope.video_synthesis": {"jobs"}, "fal.queue_videos": {"jobs"}, "google.predict_long_running": {"jobs"},
	"kling.videos": {"jobs"}, "minimax.video": {"jobs"}, "minimax.video_template": {"jobs"}, "minimax.video_v2": {"jobs"},
	"newapi.videos": {"jobs"}, "xai.videos": {"jobs"}, "zhipu.videos": {"jobs"},
	"openai.videos": {"jobs", "contents"}, "openrouter.videos": {"jobs", "contents"},

	"openai.files": {"contents"}, "anthropic.files": {"contents"}, "minimax.files": {"contents"},
	"openai.batches": {"jobs"},

	"bedrock.titan_text_embeddings":       {"embedding_bodies", "field_paths", "body_patcher"},
	"bedrock.titan_multimodal_embeddings": {"embedding_bodies", "field_paths", "body_patcher"},
	"bedrock.nova_embeddings":             {"embedding_bodies", "jobs", "field_paths", "embedding_result_files"},
	"bedrock.cohere_embed":                {"embedding_bodies", "field_paths"},
	"dashscope.text_embedding":            {"embedding_bodies", "jobs", "cancels", "field_paths", "body_patcher"},
	"dashscope.multimodal_embedding":      {"embedding_bodies", "body_patcher"},
	"ark.multimodal_embeddings":           {"embedding_bodies", "field_paths", "body_patcher"},
	"openai.audio_speech":                 {"speech_streams", "framings", "field_paths", "patcher", "audio_bodies"},
	"openai.audio_transcriptions":         {"transcription_streams", "field_paths", "patcher"},
	"openai.audio_translations":           {"field_paths", "body_patcher"},
	"openai.embeddings":                   {"embedding_bodies", "field_paths"},
	"minimax.t2a":                         {"speech_streams", "patcher", "audio_bodies", "field_paths"},
	"minimax.t2a_async":                   {"jobs", "body_patcher", "field_paths"},
	"minimax.speech_to_text":              {"transcription_streams", "patcher", "field_paths"},
	"deepseek.tts":                        {"speech_streams", "framings", "patcher", "audio_bodies", "field_paths"},
	"deepseek.asr":                        {"body_patcher"},
	"dashscope.speech_synthesizer":        {"speech_streams", "patcher", "field_paths", "audio_bodies"},
	"dashscope.qwen_tts":                  {"speech_streams", "patcher", "audio_bodies"},
	"dashscope.file_transcription":        {"jobs", "cancels", "field_paths", "transcription_result_files", "body_patcher"},
	"dashscope.filetrans":                 {"jobs", "cancels", "transcription_result_files", "body_patcher"},
	"dashscope.qwen_asr":                  {"transcription_streams", "patcher"},
	"dashscope.audio_asr":                 {"transcription_streams", "patcher", "field_paths"},
	"dashscope.asr_compatible":            {"transcription_streams", "patcher", "strict"},
	"fal.queue_speech":                    {"jobs", "results", "cancels"},
	"fal.queue_transcriptions":            {"jobs", "results", "cancels"},
	"google.speech":                       {"speech_streams", "framings", "field_paths", "patcher", "strict", "audio_bodies"},
	"google.transcribe":                   {"strict", "body_patcher"},
	"google.embed_content":                {"embedding_bodies", "body_patcher", "field_paths"},
	"google.predict_embeddings":           {"embedding_bodies", "body_patcher", "field_paths"},
	"google.async_batch_embed_content":    {"jobs", "cancels", "embedding_result_files"},
	"volcspeech.tts":                      {"speech_streams", "framings", "patcher", "audio_bodies", "field_paths"},
	"volcspeech.asr_flash":                {"body_patcher", "field_paths"},
	"volcspeech.asr_file":                 {"jobs", "body_patcher", "field_paths"},
	"volcspeech.tts_async":                {"jobs", "body_patcher", "field_paths"},
	"volcspeech.tts_sync":                 {"audio_bodies", "body_patcher", "field_paths"},
	"dashscope.audio_generation":          {"audio_bodies", "field_paths", "body_patcher"},
	"dashscope.minimax_speech":            {"speech_streams", "patcher", "audio_bodies", "field_paths"},
	"kling.audio_tts":                     {"audio_bodies", "field_paths", "body_patcher"},
	"twelvelabs.embed":                    {"embedding_bodies", "jobs", "field_paths", "body_patcher"},
	"zhipu.audio_speech":                  {"audio_bodies", "field_paths", "body_patcher"},
}
