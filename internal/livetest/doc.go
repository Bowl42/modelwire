// Package livetest is an opt-in suite that sends real requests to every provider site x endpoint x
// dialect of the embedded catalog whose codec is a chat, image, video, speech, transcription or embedding
// codec (KindOf: the kind is the registered codec's contract), and records where a codec or a catalog fact
// disagrees with the live API. It sends nothing unless AW_LIVE=1, and it never runs with -short; without
// credentials every target is skipped, naming the variable that would enable it.
//
//	AW_LIVE=1 AW_OPENAI_API_KEY=... go test ./internal/livetest -run . -v -timeout 2h
//	AW_LIVE=1 AW_LIVE_MEDIA=1 ... go test ./internal/livetest -run 'TestLive/xai/' -v -update
//
// # Targets
//
// A target is one dialect of one catalog endpoint of a provider site (provider/site/endpoint/dialect, the
// endpoint named by its catalog key, else by its base URL). Base URLs come from the catalog
// (Endpoint.URL), with {region} and the endpoint's variables filled in. A site is sent to in one region
// per run: <prefix>_REGION, else the site's first region; an endpoint that lists regions and not that one
// is skipped, saying which variable selects it.
//
// For each target the suite picks the cheapest catalog model the dialect serves there: the provider's own
// models and its offers (OpenRouter's are read live from its models API when a key is set), viewed for
// the dialect at the site, region and endpoint, not retired, not restricted to admitted accounts, doing
// the target's kind of task, with an id the target can name. Cheapest is by the catalog's own prices
// (Model.Price) for a probe of 1000 input and 100 output tokens (chat), or one unit of the first priced of
// the kind's meters (MetersOf: ImageMeters, VideoMeters, SpeechMeters, TranscriptionMeters,
// EmbeddingMeters); ties and currencies are ordered deterministically (Candidates). Where the site bills the request from a subscription plan's quota (a coding plan
// endpoint), the probe costs that plan's quota, not a price (Cost.Plans). <prefix>_MODEL, or
// <prefix>_<ENDPOINT>_MODEL for one endpoint's targets, names the model to send instead (a request id or
// a catalog id), where it is a candidate there. A site with deployment scopes views each model in the
// scope <prefix>_SCOPE names, else in the run region's scope its listing names.
//
// # Checks
//
// Chat targets get a tiny request without a stream and one with a stream, each checked for a decoded
// answer, an allowed stop reason, text, usage with input and output tokens, a catalog price for that
// usage (Charge; billed from a plan, the note names the plan), and, streamed, every event accumulated and the dialect's end reached (a stream cut
// short is reported as truncated). Where the catalog says the model calls functions, a tool round trip
// follows (a call of get_weather, then its result and the final answer); where the catalog states a
// thinking mode or level that thinks, a thinking request follows (ThinkingPlan), which must show
// reasoning where the mode always thinks. A dialect whose plain request stores a context (an answer with
// an id, no parts and no stop reason, as Ark's context API) is then chatted with on that context. A job
// answer is polled to its end.
//
// Image and video targets, which cost more, also need AW_LIVE_MEDIA=1. They send the smallest output the
// catalog states (PlanMedia): the image output with the fewest pixels, the video generate mode from text
// (else from an image) of the smallest resolution at its shortest length; video jobs are polled with
// NewPoll and ReadResponse until they end, and a finished job must carry or serve its video.
//
// Speech, transcription and embedding targets are sent without AW_LIVE_MEDIA. Speech (PlanSpeech) says
// SpeechText in the catalog's default voice (else its first), asking the output format whose container a
// transcription API reads first (mp3, then wav, flac, ...), whole and then streamed in the first framing the
// catalog states (else events; the check's action is taken where the dialect writes another): the whole
// answer must carry audio (a job is polled, a linked file fetched), read the same as it arrives
// (ReadAudio) where the codec can; the stream must open with its start event and carry audio bytes and an
// end. Transcription targets run in TestLiveTranscription, after TestLive: each sends back the audio a
// speech probe of the run made, the first in a container the model's audio.input_formats take
// (PickFixture), and is skipped, saying why, where none is or the model takes no audio bytes; the
// transcript must have text (the note counts the words of SpeechText heard), a result file is read with
// ReadResultFile, and a stream must open with a start naming its text source and end. The embedding probe
// embeds the two EmbeddingTexts in one request, or one request per input (neutral.SplitEmbeddings, then
// Merge) where the check says the dialect takes one (inputs_unrepresentable) or the model fewer
// (EmbeddingSplit); every input must have a vector whose values match its dimensions, read the same record
// by record (ReadEmbeddings) where the codec can. Each of these probes checks its usage: every count it
// states carries its Reported bit (UsageGaps), and its calls are priced through package pricing (BillCalls:
// EstimateRequest, Settle with the response's stated length, Combine, Assess); a quantity the catalog
// leaves unpriced, or a meter it prices and states no way to count, fails, and an answer that measures
// nothing the catalog prices is noted.
//
// Captures record answers no codec reads yet (Captures): OpenAI's speech stream with stream_format sse and
// Zhipu's TTS stream with stream true. On those targets, with AW_LIVE_CAPTURE_DIR set to a directory
// outside the repository, the speech request is sent with that member added and the answer is written
// there byte for byte, undecoded, beside the request and the status and headers, credentials redacted.
//
// Every mismatch is a test failure with a snippet of the raw response body (for a stream, its last raw
// events). At the end the suite prints a table: target, region, model, check, ok/skip/fail and a note.
// With -update it writes each request and response, every credential and account value replaced by
// REDACTED, under samples/ in this directory, which is gitignored and never committed.
//
// # Environment
//
// <prefix> is AW_<PROVIDER>, with _<SITE> where the provider has several sites (keys upper-cased, other
// characters as underscores). Every variable:
//
//	AW_LIVE                         1: send live requests at all
//	AW_LIVE_MEDIA                   1: also send image and video requests
//	AW_LIVE_IMAGE_URL               a public image URL, where a model takes input images by URL only
//	AW_LIVE_CAPTURE_DIR             a directory outside the repository raw captures are written to (Captures)
//	AW_ALIBABA_CN_API_KEY           Alibaba Model Studio, China site (bearer or x-api-key)
//	AW_ALIBABA_CN_MODEL             its model to send (default: the cheapest candidate)
//	AW_ALIBABA_CN_REGION            its run region (default cn-beijing)
//	AW_ALIBABA_CN_SCOPE             its account's deployment scope (default: the one each model is listed under in the run region)
//	AW_ALIBABA_CN_WORKSPACE_ID      its {workspace_id} endpoints
//	AW_ALIBABA_INTL_API_KEY         Alibaba Model Studio, international site
//	AW_ALIBABA_INTL_MODEL           its model to send (default: the cheapest candidate)
//	AW_ALIBABA_INTL_REGION          its run region (default: the site's first, cn-beijing; ap-southeast-1 for Singapore)
//	AW_ALIBABA_INTL_SCOPE           its account's deployment scope (default: the one each model is listed under in the run region)
//	AW_ALIBABA_INTL_WORKSPACE_ID    its {workspace_id} endpoints
//	AW_AMAZON_API_KEY               Amazon Bedrock API key (bearer), used where no AWS access key is set
//	AW_AMAZON_MODEL                 its model to send (default: the cheapest candidate)
//	AW_AMAZON_REGION                Bedrock run region (default us-east-1)
//	AW_AWS_ACCESS_KEY_ID            AWS access key for aws_sigv4 (Bedrock), preferred over the API key
//	AW_AWS_SECRET_ACCESS_KEY        its secret
//	AW_AWS_SESSION_TOKEN            its session token, for temporary credentials (optional)
//	AW_AWS_S3_OUTPUT_URI            s3:// location Bedrock video jobs signed with AWS keys write to
//	AW_ANTHROPIC_API_KEY            Anthropic
//	AW_ANTHROPIC_MODEL              its model to send (default: the cheapest candidate)
//	AW_BYTEDANCE_ARK_API_KEY        Volcano Engine Ark
//	AW_BYTEDANCE_ARK_MODEL          its model to send (default: the cheapest candidate)
//	AW_BYTEDANCE_ARK_CODING_API_KEY      Ark Coding Plan key for the coding endpoint
//	AW_BYTEDANCE_ARK_CODING_V3_API_KEY   Ark Coding Plan key for the coding_v3 endpoint
//	AW_BYTEDANCE_ARK_REGION         Ark run region (default cn-beijing)
//	AW_BYTEDANCE_MODELARK_API_KEY   BytePlus ModelArk
//	AW_BYTEDANCE_MODELARK_MODEL     its model to send (default: the cheapest candidate)
//	AW_BYTEDANCE_MODELARK_CODING_API_KEY     ModelArk Coding Plan key for the coding endpoint
//	AW_BYTEDANCE_MODELARK_CODING_V3_API_KEY  ModelArk Coding Plan key for the coding_v3 endpoint
//	AW_BYTEDANCE_MODELARK_REGION    ModelArk run region (default ap-southeast-1; eu-west-1 for the eu endpoint)
//	AW_BYTEDANCE_VOLCSPEECH_API_KEY Doubao Speech (Volcano Engine openspeech): the new console's API key (X-Api-Key)
//	AW_BYTEDANCE_VOLCSPEECH_MODEL   its model to send (default: the cheapest candidate)
//	AW_DEEPSEEK_API_KEY             DeepSeek
//	AW_DEEPSEEK_MODEL               its model to send (default: the cheapest candidate)
//	AW_FAL_API_KEY                  fal (Authorization: Key)
//	AW_FAL_MODEL                    its model to send (default: the cheapest candidate)
//	AW_GOOGLE_AGENT_PLATFORM_API_KEY  Gemini Enterprise Agent Platform: an OAuth access token (bearer)
//	AW_GOOGLE_AGENT_PLATFORM_MODEL    its model to send (default: the cheapest candidate)
//	AW_GOOGLE_AGENT_PLATFORM_PROJECT  its {project} endpoints (the Google Cloud project ID)
//	AW_GOOGLE_AGENT_PLATFORM_REGION   its run region (default: the site's first, us-central1)
//	AW_GOOGLE_API_API_KEY           Gemini API (x-goog-api-key)
//	AW_GOOGLE_API_MODEL             its model to send (default: the cheapest candidate)
//	AW_KUAISHOU_CN_API_KEY          Kling (China site): an API key
//	AW_KUAISHOU_CN_MODEL            its model to send (default: the cheapest candidate)
//	AW_KUAISHOU_INTL_API_KEY        Kling (international site): an API key
//	AW_KUAISHOU_INTL_MODEL          its model to send (default: the cheapest candidate)
//	AW_MINIMAX_CN_API_KEY           MiniMax, China site
//	AW_MINIMAX_CN_MODEL             its model to send (default: the cheapest candidate)
//	AW_MINIMAX_INTL_API_KEY         MiniMax, international site
//	AW_MINIMAX_INTL_MODEL           its model to send (default: the cheapest candidate)
//	AW_MOONSHOT_CN_API_KEY          Moonshot, China site
//	AW_MOONSHOT_CN_MODEL            its model to send (default: the cheapest candidate)
//	AW_MOONSHOT_INTL_API_KEY        Moonshot, international site
//	AW_MOONSHOT_INTL_MODEL          its model to send (default: the cheapest candidate)
//	AW_OPENAI_API_KEY               OpenAI
//	AW_OPENAI_MODEL                 its model to send (default: the cheapest candidate)
//	AW_OPENAI_REGION                OpenAI run region (default global; us, eu, ... for the data-residency endpoint)
//	AW_OPENROUTER_API_KEY           OpenRouter (also turns on reading its models API for candidates)
//	AW_OPENROUTER_MODEL             its model to send (default: the cheapest candidate)
//	AW_TWELVELABS_API_KEY           TwelveLabs
//	AW_TWELVELABS_MODEL             its model to send (default: the cheapest candidate)
//	AW_XAI_API_KEY                  xAI
//	AW_XAI_MODEL                    its model to send (default: the cheapest candidate)
//	AW_XAI_REGION                   xAI run region (default global; us for the us endpoints)
//	AW_ZHIPU_CN_API_KEY             Zhipu, China site (bigmodel.cn)
//	AW_ZHIPU_CN_MODEL               its model to send (default: the cheapest candidate)
//	AW_ZHIPU_CN_ANTHROPIC_API_KEY   Zhipu China, a plan key for the anthropic endpoint (optional)
//	AW_ZHIPU_CN_CODING_API_KEY      Zhipu China, a GLM Coding Plan key for the coding endpoint
//	AW_ZHIPU_CN_RESPONSES_API_KEY   Zhipu China, a plan key for the responses endpoint (optional)
//	AW_ZHIPU_INTL_API_KEY           Zhipu, international site (z.ai)
//	AW_ZHIPU_INTL_MODEL             its model to send (default: the cheapest candidate)
//	AW_ZHIPU_INTL_ANTHROPIC_API_KEY Zhipu international, a plan key for the anthropic endpoint (optional)
//	AW_ZHIPU_INTL_CODING_API_KEY    Zhipu international, a GLM Coding Plan key for the coding endpoint
//	AW_ZHIPU_INTL_RESPONSES_API_KEY Zhipu international, a plan key for the responses endpoint (optional)
//
// Any endpoint with a catalog key also takes its own key, <prefix>_<ENDPOINT>_API_KEY, over the site's
// (AW_ALIBABA_CN_CODING_PLAN_API_KEY for Model Studio's coding_plan endpoint), and its own model,
// <prefix>_<ENDPOINT>_MODEL, over <prefix>_MODEL (AW_BYTEDANCE_ARK_CODING_V3_MODEL); the list above names
// the keys of endpoints a site plan names. A site's auth kinds are tried in catalog order, skipping those that
// take deployment ids only: bearer, header and query send the key; aws_sigv4 signs with the AWS
// variables; other kinds are not sent by the suite. A test (TestVarsDocumented) keeps this list and the
// README's in step with the catalog.
package livetest
