// Package openrouter holds what is OpenRouter's own across the dialects it serves: the patch that takes
// its marks out of the answers it relays, for a gateway that forwards them as its own. OpenRouter's chat
// endpoint speaks Chat Completions (openai.chat_completions) and its Messages endpoint the Messages API;
// the endpoints of its own (images, videos, models) are this package's subpackages.
package openrouter

import (
	"bytes"

	"github.com/Bowl42/modelwire/patch"
)

// Unstamp is the patch option that removes what marks an answer as relayed by OpenRouter (an opt-in:
// whether to remove it is the gateway's policy):
//   - provider, the upstream that served the call, on the response object (the top level of a body,
//     the message of an Anthropic message_start event, the response of a Responses response.created
//     event) and at the top level of each stream event (patch.Event: a Chat Completions chunk, an
//     Anthropic or Responses event, whatever it wraps). OpenRouter's API reference does not list it;
//     its answers carry it.
//   - native_finish_reason on each choice and is_byok on the usage, members of OpenRouter's response
//     schema that no other Chat Completions API has
//     (https://openrouter.ai/docs/api-reference/overview, checked 2026-11-19).
//   - cost and cost_details on the usage: what OpenRouter charged, in its chat, image, video and
//     transcription usage objects (ChatUsage, ImageGenerationUsage, VideoGenerationUsage, STTUsage of
//     https://openrouter.ai/openapi.json, read 2026-11-20); its embeddings and speech answers go through
//     the same patch (openai.embeddings, openai.audio_transcriptions; a speech answer is raw audio).
//
// The ids it gives (gen-…) are mapped with IDs.
func Unstamp() patch.Option { return unstamp }

// unstamp is Unstamp's option, made once.
var unstamp = patch.Join(patch.Delete(patch.Response, "provider"), patch.Delete(patch.Event, "provider"),
	patch.Delete(patch.Choice, "native_finish_reason"),
	patch.Delete(patch.Usage, "is_byok"), patch.Delete(patch.Usage, "cost"), patch.Delete(patch.Usage, "cost_details"))

// IDs maps the ids OpenRouter gives to ids of the same answer that do not name it, the same way every
// time (so a client relating later requests by id still can): a generation id's gen- prefix becomes
// Prefix, and the bdrk_ or tmp_ that follows an id's own lowercase prefix is removed. Other ids are kept.
// OpenRouter's documentation shows both forms in its example answers without saying what they mean
// (read 2026-11-20): the Responses answer of https://openrouter.ai/docs/api_reference/overview has an
// output item "id": "msg_tmp_sthg0k9a4qs", the one of
// https://openrouter.ai/docs/guides/overview/multimodal/image-understanding "id": "rs_tmp_kp722gun36",
// and the one of https://openrouter.ai/docs/guides/features/plugins/alignment (as
// https://openrouter.ai/docs/llms-full.txt has it) "id": "fc_tmp_cawpoqzocd" with
// "call_id": "toolu_bdrk_01XKFdFuUDfRLf6fBX4Ay6CX", an Anthropic tool use id (toolu_) with bdrk_ after
// its prefix.
type IDs struct {
	// Prefix replaces gen- ("chatcmpl-" for Chat Completions answers, "resp_" for Responses).
	Prefix string
}

// Map implements patch.Mapper.
func (m IDs) Map(dst, id []byte) []byte {
	if rest, ok := bytes.CutPrefix(id, []byte("gen-")); ok {
		return append(append(dst, m.Prefix...), rest...)
	}
	if i := bytes.IndexByte(id, '_'); i > 0 && lower(id[:i]) {
		for _, mark := range [][]byte{[]byte("bdrk_"), []byte("tmp_")} {
			if bytes.HasPrefix(id[i+1:], mark) {
				return append(append(dst, id[:i+1]...), id[i+1+len(mark):]...)
			}
		}
	}
	return append(dst, id...)
}

func lower(b []byte) bool {
	for _, c := range b {
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}
