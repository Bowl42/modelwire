# modelwire

> All earlier versions are obsolete. Please use v0.5.0 or later.

A public catalog of AI models: what each model can do, how its publisher's
API and the platforms that resell it serve it, and at what price. The
catalog is JSON, defined by JSON Schema in `schema/`. It aims to say more
than existing catalogs, and only what the providers' own pages say. A Go
protocol layer is built on it: a codec per API dialect around one neutral
request and response form, which translates requests, responses, streams,
errors and headers for gateways and agents (see Go packages).

Status: early; the schema may still change. Publishers: AI21 Labs,
Alibaba (Qwen, Wan), Amazon (Nova), Anthropic, ByteDance Seed, DeepSeek,
Google, Kuaishou (Kling), Luma, Meta, MiniMax, Mistral AI, Moonshot AI, NVIDIA, OpenAI,
Stability AI, TwelveLabs, Writer, xAI and Zhipu; platforms: Amazon
Bedrock, Alibaba Model Studio, Volcano Engine Ark and BytePlus ModelArk,
Zhipu (Vidu video models), OpenRouter, fal. Google serves Veo on a second
site, the Gemini Enterprise Agent Platform.

## Principles

1. **The provider's page is the truth.** Every file, and every block in it
   that comes from another page, cites the pages it was read from and
   when they were checked (`source`, `sources`: keys of the provider's
   `sources.json`, each page with its `verified_at`). A fact no page
   states is not written.
2. **Unknown stays unknown.** An absent field means *not known*; `false`
   means *the source says no*. There are no placeholder values: no `0`, no
   `-1`, no `1970-01-01`, no `null`.
3. **Nothing derived.** Numbers are copied as published, in the published
   unit: prices as exact decimal strings, durations as ISO 8601 (`PT1H`),
   sizes as written (`512 MB`). A published price table is copied cell by
   cell, even where a page also states the rule behind it: the cells are
   what is charged, and they may round or deviate from the rule. Where a
   publisher states only a rule ("batch cache writes cost 1.25x the batch
   input price"), the rule is written (a factor or an adjustment), not a
   result computed from it.
4. **Disagreements are recorded, not hidden.** Where a publisher's own pages
   disagree, `conflicts` lists the statements. The file follows one only
   where a page itself says which governs; otherwise `written` starts with
   "Neither" and the value is left out (or `unknown`). Where the schema
   needs a value anyway (an id, a display name, a member of `dialects`,
   `ids`, `regions`, `sites` or `modes`), `undecided: true` marks the value
   as disputed rather than stated. A use whose availability is disputed
   under some conditions is a constraint with `effect: unstated`.
5. **A fact the schema cannot hold is a schema gap.** It is added to the
   schema by review, never stored as a free-form tag or left in a note.
6. **One vocabulary.** Every condition attribute, price meter, built-in tool
   name, built-in tool type of each dialect, dialect, thinking control,
   outcome, audio container, codec and format, named operation,
   embedding purpose and endpoint purpose is
   defined once in `catalog/registry.json`; lint
   rejects a name not defined there. Built-in tools get neutral names by what
   they do (`code_interpreter` runs Python on the publisher's servers; `shell`
   runs shell commands, server-side in a hosted container or client-side on
   the caller's machine). `tool_types` maps each dialect's API tool types
   (`web_search_20250305`, `googleSearch`) to those names, with `runs`
   (`server` or `client`) where a type always runs on one side; a model's
   `tools` may list for a dialect only types declared there, with the same
   name and side.

## Scope

These kinds of model, the HTTP APIs that serve them and their list prices:

1. **Text and chat models**: Chat Completions, Responses, Messages,
   Converse, Gemini generateContent and Interactions and the vendors'
   own chat APIs, with their multimodal inputs (images, video, audio,
   documents) and audio output, reasoning, tools, structured output, and
   the batch, files and token-counting APIs that serve chat.
2. **Image generation and editing.**
3. **Video generation**, video jobs included.
4. **Speech synthesis** (text to speech) over HTTP: whole answers, audio
   streamed as it is made, and speech jobs.
5. **Transcription** (speech to text, and translation into English where
   an API offers it) over HTTP: uploads, links, streamed transcripts and
   transcription jobs with result files.
6. **Embeddings**: text and multimodal, synchronous, in batches and as
   jobs.

Live sessions over WebSocket or WebRTC (Gemini's Live API, Genie 4's
`interactions.connect`) are catalogued as facts only: their models, prices
and `session` limits, under dialects marked `no_codec`
(`transport_unsupported`), which no codec sends; a model also served over
WebSocket says so in `delivery.websocket`. Nothing else is catalogued: no
rerank, no voice-management codecs (cloning, designing, listing or
deleting voices are priced as services, with no codec), no Google Cloud
Text-to-Speech or Speech-to-Text (voice-catalog and recognizer APIs that
take no model id), and no moderation, OCR or document parsing,
search, 3D, detection, fine-tuning, or other niche services. A model
whose primary API is a chat API stays, whatever it reads (a chat model
that also takes audio input is a chat model); a model documented both as
a chat call and as speech lists both views.

Serving facts cover the publishers' own APIs, and platforms that serve
other publishers' models under their own ids, regions and prices (Amazon
Bedrock; OpenRouter, whose catalog is read live, see below). Rate limits and concurrency limits are not catalogued:
they depend on the account's usage tier and change often.

A model that no site or region serves any more is not catalogued: when its
last region retires it, its offers go, and a model file that existed only
for them goes with them. A model still served somewhere (even one region)
stays, with its per-region lifecycle.

## Sources

Each provider directory has one source table, `sources.json`: every page its
files cite, once, by key, with when it was last checked:

```json
{ "sources": { "pricing": {"url": "https://example.com/pricing", "verified_at": "2026-11-18T10:00:00Z"} } }
```

A fact cites a page as `{"ref": "pricing"}`, or `{"ref": "pricing", "note":
"..."}` where the citation says more (the section of the page); `sources`
lists several. A page has one `verified_at`: the last time it was checked,
so a writer who re-reads a page updates its entry. Registry entries cite
the registry's own `sources` table. Lint requires every cited key to be in
the table, every entry to be cited, and no URL twice. In Go,
`Provider.Page(source)` (and `Registry.Page`) resolves a citation; an offer
read live from a platform's API carries `retrieved_at`.

## Layout

```
schema/                         JSON Schemas (compiled in as Go package schema)
catalog/registry.json           the shared vocabularies
catalog/*.go                    the parser (Go package catalog)
catalog/embedded/<provider>/    the data (Go package catalog/embedded)
  sources.json                  every page the provider's files cite
  provider.json                 who the provider is, the families it publishes,
                                its sites (endpoints, auth, regions, scopes,
                                key kinds, plans), lifecycle policy, time
                                windows and calendars, fees, packs, services,
                                and prices that do not depend on the model
  models/<model>.json           a model it publishes, as it documents and
                                serves it
  offers/<publisher>/<id>.json  one deployment of another publisher's model
                                it serves
  offers/_/<id>.json            a deployment it serves that names no catalog
                                model
cmd/catalog-export/             writes the catalog bundle (see "The catalog
                                bundle")
types/catalog.d.ts              the bundle's TypeScript types, generated
tools/                          validation (validate.mjs), lint (lint.py), the
                                file layout (layout.py), the
                                canonical formatter (format.py), the tests
                                of schema and lint on small catalogs
                                (lint_test.py, cases in testdata/lint), the
                                TypeScript type generator (types.mjs) and the
                                bundle check (bundle_check.mjs)
```

A data file goes under `catalog/embedded/<provider>/`; its `$schema` is the
relative path to `schema/` (`../../../../schema/model.schema.json` from a
model file). A new dialect, meter, tool name or tool type goes in
`catalog/registry.json`.

A registry dialect is `{description, kind, publisher, base_path, siblings_of,
field_defaults, embedding_purpose_values}`:

- `kind` is the kind of request it carries, one per dialect: `chat`,
  `images`, `image_prompts`, `videos`, `speech`, `transcriptions`,
  `embeddings`, `files`, `batches`, `models` or `token_counts`. A codec
  implements its kind's contract (`dialect/coverage_test.go` checks it).
- `base_path` (`{path, note, source}`) is the path a server's root
  carries before the dialect's paths (`/v1`), where no endpoint of its
  publisher serving it shows it: OpenAI's Files, Batch and legacy
  Completions APIs, and the relay dialects `openai.videos` and
  `newapi.videos` (from new-api's documentation).
- `publisher` is the provider whose pages define the dialect (absent for
  new-api's own video API, which no catalogued provider defines). Its
  endpoints serving the dialect (else its sites) say how the dialect
  authenticates and what its base URL carries where no catalog endpoint is
  used: the native auth and the documented base path of a relay target
  (see "Resolving an upstream").
- `siblings_of` names the dialect whose wire a sibling shares: another view
  of the same requests (`google.speech` of `google.generate_content`).
  Every endpoint that serves a sibling serves its base, and a base is no
  sibling itself.
- `field_defaults` (`[{field, value, note, source}]`) are what the
  dialect's own definition says an omitted request field means
  (`response_format` is `mp3`), each cited from the registry's `sources`.
  An endpoint states its own in `dialect_behavior.field_defaults`, and a
  model in `request_field_defaults`; the most specific of the three holds.
- `embedding_purpose_values` (`[{word, value, note, source}]`, on an
  `embeddings` dialect only) give the dialect's wire value for registry
  `embedding_purposes` words, for models that state none of their own.

Audio is described by its parts, never by a format word alone. The
registry's `audio_containers` (`none`: a bare stream; `wav`, `ogg`,
`webm`, `mp4`, `mpeg_audio`, `flac`, `adts`, ...) and `audio_codecs`
(`pcm`, `opus`, `mp3`, `aac`, ...) are the words of `neutral.AudioFormat`.
Each `audio_formats` word is `{description, container, codec, pcm}` with
exactly what the word fixes: `pcm` is container `none` and codec `pcm`
(no sample layout, which the word leaves open), `pcm_s16le` adds `{"encoding":
"signed_int", "bit_depth": 16, "endian": "little"}`, `opus` is codec
`opus` with the container left open, `ogg_opus` is both.

File names are slugs of an id (`catalog.Slug` in Go, `slug` in
`tools/layout.py`): ASCII letters lower-cased, every other character
outside `a-z 0-9 . _ -` turned into one `-`. A model file is named after its id: the
snapshot id where the publisher has snapshots (`gpt-5.4-2026-03-05`, with
the moving alias `gpt-5.4` in `aliases`), else the id the publisher serves
(a moving id, see `versioning`). An offer file is named after the first id
in its `ids` (`us.anthropic.claude-opus-4-5-20251101-v1-0.json`).

## Instants

Every point in time (lifecycle stages, price validity, access dates,
releases) is an *instant*, written at the precision the source states it:

- an RFC 3339 date-time with its offset: `2026-09-10T04:00:00Z`,
  `2026-11-24T14:00+08:00` (seconds optional);
- a date: `2026-09-10`;
- a month: `2026-12` ("end of December 2026").

A date or a month is in the zone of the `time_zone` (IANA) of the price
rule or book that carries it; elsewhere its zone is unstated (the source
says no zone) and the reference evaluation reads it as UTC. As a start
(`effective_from`) an instant is inclusive. As an end (`effective_until`)
a date or month runs through its last day, and a date-time is the first
moment no longer included. Never turn a date into a date-time the source
does not give, and never add a zone it does not state.

## A provider

A provider is anyone in the catalog: a publisher of models (it has
`families` and `models/`), a platform that serves models (it has `sites`
and `offers/`), or both (Amazon publishes Nova and runs Bedrock;
Alibaba Model Studio publishes Qwen and serves DeepSeek, Kimi, GLM and
MiniMax models). A publisher with no API of its own has no `sites`; its models then
have no serving facts (no dialects, prices, modes) and reach users only
through offers. Its model files cite the publisher's own pages, or a
platform's model card where that is the publisher's official page (the
source says so).

### Sites, regions, scopes and key kinds

Four axes say where and how a request is served; keep them apart.

- **Site**: one account system with its own hosts, keys and price books.
  A China-mainland site and an international site are two sites
  (DeepSeek has one; Moonshot `.cn` and `.ai`, Zhipu `bigmodel.cn` and
  `z.ai`, MiniMax `.cn` and `.io`, Volcano Engine Ark and BytePlus
  ModelArk, Alibaba Model Studio China and International are two each).
  Conditions name it as `site`.
- **Region**: a place of one site a request is sent to, with its own
  domain (OpenAI `eu.api.openai.com`, Bedrock's AWS Regions, Model Studio's
  `cn-beijing`, `ap-southeast-1`, `us-east-1`, ...). `regions` of the site;
  conditions name it as `region`. Where one site prices regions in its own
  currency, the region is a condition in that site's book.
- **Scope**: a deployment scope inside a region, chosen per workspace or
  account rather than per request (Model Studio's Global vs US in
  Virginia, Chinese Mainland vs elastic in Beijing). Site `scopes`:
  `{key, regions, select, note, source}`, `select` shaped like a mode's
  (usually `{"setting": "account"}`). Models and offers list the `scopes`
  that serve them; conditions name one as `scope`. A scope is not an
  `inference_geo`: that is chosen by the request.
- **Key kind**: a kind of API key that changes what a request gets
  (pay-as-you-go vs a subscription plan's key). Site `key_kinds`:
  `{key, note, source}`; conditions name one as `key_kind`.

Each site lists:

- `endpoints`: a base URL and the dialects served under it. The base URL
  is exactly the one the publisher documents for that dialect, what its
  official SDK takes as `base_url` (`https://api.openai.com/v1`,
  `https://api.deepseek.com/beta`, `https://open.bigmodel.cn/api/paas/v4`,
  `https://api.anthropic.com`, `https://api.deepseek.com/anthropic`,
  `https://generativelanguage.googleapis.com`); a codec's request path is
  relative to it and never repeats a segment it carries: `openai.*` codecs
  send `chat/completions`, `responses`, `files` (no `v1/`), `anthropic.*`
  `v1/messages`, `google.*` `v1beta/models/...`; vendor-native dialects
  follow their own SDK's base, as their package docs state. `{region}` in a base URL takes one of the endpoint's
  `regions`; any other `{name}` is one of the endpoint's `variables`
  (`{name, note, source}`): a value of the caller's own account, such as
  Model Studio's `{workspace_id}` host (`Endpoint.URL(region, vars)`); an endpoint without regions serves requests that name none
  and every region no other endpoint of that dialect lists. Every endpoint
  has a `key`, unique within its site: what ids, plans, model lists, key
  kinds and callers name it by (Bedrock's `runtime` and `mantle`,
  DeepSeek's `beta`, a coding-plan base URL; `api` for a provider's main
  base), never its base URL, which two endpoints may share (OpenAI's
  `api` and `regional`, Kling's `api` and `v1`). An endpoint may
  also state `id_mapping` (`{pattern, model, billed_as, note}`: model
  field values, as globs, that it serves with a catalog model, first match
  first, as DeepSeek's Anthropic endpoint maps `claude-opus*`),
  `alternates` (other base URLs for the same dialects, with a `location`),
  `timeout` (a duration), `frozen_since` (an instant from which it gets no
  new features) and `lifecycle`. An `id_mapping` entry's `when` limits it
  to some requests (a key kind). Service facts of an endpoint: `sla`
  (`"99.9%"`, or `false`: none), `transports` (`http`, `sse`,
  `websocket`), `key_scope` (`workspace`, `account`),
  `production: false` (a trial endpoint), `bills: plan` (every request
  on it draws on the quota of the site's plans that list it, whatever the
  key: Ark's coding bases), and `dialect_behavior`
  (`{dialect, store_default, stream_done_marker, cancel,
  response_retention, undocumented_operations, field_defaults,
  verifies_credentials}`: where the
  endpoint serves a dialect unlike its definition: no `data: [DONE]`, no
  cancel, another default for an omitted field; or operations of the
  dialect its pages do not document, which are then unknown there, as
  BytePlus documents every batch job Action but
  `ResumeBatchInferenceJob`). On a dialect of kind `models`,
  `verifies_credentials` with its `source` says whether listing proves a
  credential works: `true` where the pages say the list requires a valid
  credential, `false` where they say it is public; absent, unknown. Only a
  statement about the list counts: an OpenAPI document's API-wide
  security, or an example that sends a key, is none (OpenRouter's list
  answers without a key). Today 9 of the 12 lists state it, all `true`;
  OpenAI's, DeepSeek's and OpenRouter's pages do not.
  `required_headers` (`{name, value, dialects,
  note, source}`) are headers the provider requires on some dialects'
  requests there beyond what the dialect's own definition writes
  (DeepSeek's `anthropic-beta: files-api-2025-04-14` on its Anthropic Files
  API). `model_list` says how the endpoint's models are listed where it
  serves no dialect of kind `models` itself: by `dialect` (of kind `models`)
  at another `endpoint` of the site (absent: the site's endpoint serving
  that dialect for the region; Bedrock's `mantle_openai` and
  `mantle_anthropic` list at `mantle`'s `/v1/models`), at `url` on another
  host or a control plane no dialect describes, with its own `auth`
  (Bedrock runtime's `ListFoundationModels` at
  `https://bedrock.{region}.amazonaws.com/foundation-models`, SigV4), or
  `available: false` where the pages say there is none; each with its
  `source`. A list at a `url` may state `verifies_credentials` too (the
  Bedrock control plane's, whose page requires AWS credentials); one by
  `dialect` takes the listing endpoint's (`Site.Listing(e, dialect, region)`
  is where an endpoint's models are listed for a dialect, the one list
  `upstream` resolves too, and its `VerifiesCredentials` reads either). An endpoint serving a `models` dialect lists its models there;
  without either, how is unknown. An endpoint's own `auth` replaces the site's
  for it (a control plane signed with an access key; `Site.AuthFor(e,
  dialect)`), and its `sources` cite it. `purpose` (`{kind, note, source}`)
  is what the endpoint's pages say it is for, beside the provider's general
  endpoints, `kind` a registry `endpoint_purposes` word: `plan` (a plan's
  base: Zhipu's, Ark's and Alibaba's coding and token plans), `beta`
  (DeepSeek's `/beta`), `trial` (Alibaba's trial domains), `regional`
  (MiniMax's US West and North China TTS hosts), `batch` (Alibaba's batch
  chat base), `edition` (Doubao Speech's idle-time recognition),
  `specialised` (Bedrock's mantle surface).
- `auth`: any one of these will do: `none` (requests take no
  credentials: alone in its list, with the `source` that says so; an
  auth the pages leave unstated is never `none`), `bearer`, `header` (name, and
  `scheme` where the value is a word, a space and the key: fal's
  `Authorization: Key <key>`; `separator` where another text than a space
  joins them: `Authorization: Bearer;<token>` is scheme `Bearer`,
  separator `;`), `header_pair` (two credentials in two headers: `name`
  and `second_name`, an app id in `X-Api-App-Id` and an access key in
  `X-Api-Access-Key`), `jwt_hs256` (Kling's access key / secret
  key token), `query`
  (name), `aws_sigv4` (service), `volc_signature` (service and region:
  Volcano Engine and BytePlus OpenAPI signing, the region as the
  credential scope names it); `deployment_ids_only: true` where with
  that auth the `model` field takes only deployment ids; `dialects` where
  the pages document a way for some dialects' requests only (Gemini's
  `?key=` on generateContent, streamGenerateContent and the models methods,
  not on its embedding, batch or Interactions references).
- `deployment_ids`: `[{pattern, mode, note, source}]`, the account's own
  deployment ids the `model` field also takes (Ark `^ep-`), with the
  `mode` requests naming them run in where they are for one mode only
  (`batch`: Ark's `^ep-bi-`); a condition says `request has
  deployment_id`, or `request has batch_deployment_id`.
- `deduction_order`: what use on the site is paid from first, in order
  (`["packs", "savings_plans", "balance"]`).
- `plans`: subscription plans (`{key, prices, models, endpoints, note,
  source}`), never written as per-request prices. `prices` has one entry
  per price the source prints: `{price, currency, period, billed_every,
  per_seat, list_price, promotional, first_period_only, effective_from,
  effective_until, note, source}`, `period` the span the printed price is
  for (`P1M`) and `billed_every` how long one payment lasts where that
  differs (a yearly plan printed per month: `P1Y`). A plan that grants credits states
  `quotas` (`{period, credits}`: 2000 per `PT5H`), `credit_rule` (credits
  = sum of units x the meter's `multipliers` factor / `divisor`, times the
  factor of the most specific `rates` entry whose conditions hold, as
  off-peak use at 0.5) and `overage` (`{factor, promotional}`: use beyond
  the quota at that factor of the list price).
- `key_kinds`: `{key, allowed_use, billing, note, source}`;
  `allowed_use: interactive_tools` (keys only for tools a person drives),
  `billing` (`{endpoints, bills: plan | balance, when}`: where a key's
  requests draw a plan's quota and where the balance). A request the
  site bills from plans (its key kind's most specific billing entry that
  holds, else the endpoint's `bills`) is priced by no book:
  `Model.Price` returns one `Quote` whose `Plans` names the site plans
  listing the endpoint (`Provider.BilledByPlan`).
- `scopes[].default_for` (`{released_from, released_before}`): the scope
  is the default for models released in that span (`{}`: for all).
- `region_features` (`{feature, regions, available, source}`): which
  regions have a platform feature (batch_inference, fine_tuning,
  playground, ...).
- `conflicts` on the provider, a site or a service, as in model files.
- `request_signature` (`{request_header, response_headers, verify_path}`):
  signed responses proving which model served a request (Moonshot).
- `access_conditions` (below), `regions`, `scopes`, `key_kinds`, `docs`,
  `source`.

### Provider-wide facts

- **`api_versions`**: versions a request can name; conditions refer to one
  as `api_version`.
- **`billing_tiers`**, `container_memory`: values conditions name.
- **`parameters`**: request fields every model on the provider takes beyond
  the dialect's vocabulary (a router's provider-routing object); a model's
  or offer's own parameters add to them.
- **`lifecycle_policy`**: `{note, source}`, what the provider's lifecycle
  stages mean there and the default offsets between them, as its policy
  page states them (Ark: notice, end of sale, end of service; Model
  Studio: stop for new users, end of marketing, end of service). Offsets
  stay text: never computed into dates a model's page does not give.
- **`time_windows`** and **`calendars`**: named times of the week for
  price conditions (below).
- **`fees`**: percentages charged on top of list prices: on credit
  purchases (`credit_purchase`, with a minimum) or on usage billed with
  the customer's own upstream key (`byok_usage`, with a free allowance per
  period). `payment_methods` limits a fee to purchases paid those ways;
  `except_payment_methods` states a general fee that another fee replaces
  for the ways it names (5.5% on credit purchases, crypto charged 5%).
- **`packs`**: prepaid purchases outside per-request prices (`{key, kind,
  site, meters, quantity, price, list_price, currency, validity,
  min_purchase, max_purchase, models, draw, refund, use_cap, stackable,
  key_kind, note, source}`; `list_price` the struck-through price beside
  the charged one, `min_purchase` and `max_purchase` the bounds of a
  whole-order quantity tier, one pack per tier, lint: max not below min),
  `kind`
  `pack` (a resource pack: `quantity` of its `meters`) or `savings_plan`
  (its `price` pays for use billed at list prices; no meters, quantity or
  draw); each site's `deduction_order` (`packs`, `savings_plans`,
  `balance`) says which kind is drawn first. A savings plan or pack that
  unlocks a model is named by the access condition `savings_plan_at_least`
  or `pack_at_least` (`packs`: keys of that kind). `draw`
  (`{when, ratio}`, the most specific that holds) is how use draws on a
  pack, the ratio as published, use to pack units drawn (`"1:1.6667"`;
  `Pack.DrawRatio`). `refund` (`{available, within, unused_only}`: full
  refund within 7 days if unused, or `available: false`), `use_cap`
  (`{quantity, period}`: at most 50 calls a day), `stackable: false` (one
  at a time), `key_kind` (a site key kind whose own keys draw on it).
- **`operators`** (`{key, name, url, note, source}`): parties that run
  deployments on the platform and have no provider file; an offer's
  `operator` is a provider key or one of these.
- **`prices`**: price books for what does not depend on the model (server
  tools, storage, containers).
- **`services`**: billed APIs that take no model id (below).

Lint checks that every dialect of a model, offer or service is served by an
endpoint of its sites, and that its regions and scopes are its sites'.

### Services

A billed API that takes no model id (DeepSeek's document parsing on
upload to its Files API; the Zhipu tokenizer, Moonshot token estimate and
Anthropic's token count, which count a chat request's tokens) is a provider `service`, never a
made-up model: `{key, kind, dialect, endpoints, sites, lifecycle, dates,
max_request_size, limits, prices, parameters, modalities, audio, speech, transcription,
embedding, constraints, access, access_conditions, models, note, source,
sources}`, `kind` one of `file_parsing`, `token_count`,
`speech_synthesis`, `transcription`, `embedding`, `voice_creation`,
`other`; its `parameters` are the request fields its prices or constraints
name. A speech, transcription or embedding service (a TTS API with no
model field) carries the capability blocks a model would, and its kind
must match its dialect's (`speech`, `transcriptions`, `embeddings`); in Go,
`Service.Target()` views it as a model (id: the service key) that `For`,
`At`, `Price` and the checks take. Creating, designing and deleting voices
is a `voice_creation` service: its prices (`voices_created`, with
`billed_at: creation | first_use` where the page says when a voice is
charged and `billed_with` the dialects whose requests carry a charge made
at first use, and attr `voice_kind` where kinds of voice cost apart) and
its limits (`audio.custom_voices`); no codec serves it, so it may name no
`dialect`. Its `prices` are
books like a model's. A service that takes only some models (a tokenizer)
lists them in `models`, also per site listing. A built-in tool's price
that does not depend on the model is in the provider's `prices`, keyed by
the tool's meter and options (`tool_options.web_search.engine`), and
`results_billed_as` names the meter the tool's results the model reads
are billed as on top (web-search results as `text_in`).

```json
{ "key": "file_parsing", "kind": "file_parsing", "dialect": "openai.files",
  "prices": [
    { "currency": "USD", "rules": [
      { "meter": "pages", "price": "0.225", "per": 1000,
        "note": "Billed once per page at upload, only when parsing succeeds." } ],
      "source": {"ref": "pricing"} } ],
  "source": {"ref": "search"} }
```

## A model file

Facts about the model itself (what it reads, how it thinks, its limits) sit
beside facts about how the publisher's own sites serve it (dialects,
regions, modes, cache, prices, lifecycle); `schema/offer.schema.json`
`$defs.modelFields` lists the first kind, and an offer states the second.

- **Identity**: `id`, `aliases`, `legacy_ids` (retired models' ids the API
  still answers with this model, at a fixed thinking level), `family`,
  `variant_of` (`{id, differs_in, note}`: the publisher says this is another
  model with some facts changed, such as a high-speed variant).
  `versioning`: `snapshot` (the id names one fixed version) or `moving`
  (the publisher updates the model behind the id in place, with no
  snapshot id); a moving id lists `versions` (`{label, released_at,
  current, note, source}`, labels are not ids). Absent: unknown. An alias
  whose facts differ from its snapshot's (Model Studio `-latest` with
  caching where the snapshot has none) gets its own file.
- **Per-site listings**: `sites`. Absent: every site of the publisher
  that serves the model's dialects serves it under `id`, with the file's
  facts. A list names where it is served, each listing `{site, regions,
  scopes, ids, lifecycle, dates, released_at, access_conditions,
  migration, note}` plus any capability block an `apis` block takes
  (`text`, `tools`, `structured_output`, `modes`, `cache`, `constraints`,
  `unknown`, ...), with only what differs there. A site may have several
  listings whose (region, scope) sets are disjoint; a listing without
  `regions` (or `scopes`) covers those no other listing of the site names.
  Where a listing applies, its lifecycle, dates, ids and migration replace
  the file's and its capability blocks merge in as an `apis` block does,
  after the dialect's: Model Studio's US scope of Virginia lacks web search
  and structured output (`tools`, `structured_output`), a character model
  has a larger context in one scope (`text`), Bedrock retires a model
  Region by Region (`lifecycle`, `dates`). `ids` are objects like offer ids
  (`{id, inference_geo, regions, endpoints, dialects, operations, billing,
  note}`, see An offer): BytePlus
  names Ark's `doubao-seed-...` models `dola-seed-...`, and Bedrock serves
  Amazon's own models under in-Region ids and `us.`/`eu.`/`global.`
  inference profiles. Where no page states that two ids on two sites are
  one model, they are two files. `[]`: none of the publisher's own sites
  serves it; it reaches users only through offers, and the file has no
  dialects, prices, modes, regions, scopes, apis or inference geos. In Go,
  `Model.At(catalog.Location{Site, Region, Scope})` returns the merged
  view (call it on a `For` view), `Model.Listing` the listing that
  applies.
- **What the model is**: `open_weights`, `license`, `parameter_count`
  (`total`, `active`, and `active_input` / `active_output` where the
  source states active parameters per phase), `knowledge_cutoff`,
  `training_data_cutoff`.
- **Legacy ids**: `legacy_ids` (`{id, retired_at, thinking_level,
  parameters, when}`): retired ids the API answers with this model; `when`
  limits one to some requests (a plan's key kind), and such an id may also
  be another model's own.
- **Lifecycle**: `lifecycle` (the publisher's label), `support_class`
  (`standard`, or `lts` as the publisher defines LTS; its
  `lifecycle_policy` says what that promises), `released_at`,
  `knowledge_cutoff`, and `dates`, each stage an instant:
  - `announced_at`: notice given;
  - `deprecated_at`: called deprecated, still served;
  - `end_of_sale_at`: no new customers, endpoints, deployments or
    purchases (packs, plans, fine-tunes); existing use continues;
  - `extended_access_at`: in extended access, still served at prices the
    provider says may rise (Bedrock's public extended access);
  - `retires_at`: no longer served;
  - `retires_not_before`: the earliest retirement the publisher commits to.

  Where the lifecycle differs by site or region, `sites` listings carry it
  (below): a site may have several listings with disjoint `regions`, and
  where one applies its lifecycle and dates replace the file's (Bedrock
  retires Claude 3 Haiku Region by Region).
  `Model.LifecycleIn(catalog.Location{...})` in Go resolves it.
- **Migration**: `migration` says where users go:
  `suggested` (ids the publisher suggests); `automatic`, a list of steps
  `{when, to | outcome, note}`: requests still naming the model are routed
  `to` an id, or get an `outcome` (`shut_down`, `not_forced`,
  `undecided`); of the steps whose conditions hold the most specific
  applies (Ark shuts down requests naming the model id and switches custom
  endpoints: `when request has deployment_id`; `Migration.Step(attrs)`);
  `at` (when the automatic step happens, where dated apart from
  `retires_at`); `resolves_to_latest` (the target resolves to its latest
  version at the switch); `carried_settings` (request fields carried
  over, such as `thinking`; others are dropped); `uncatalogued` (target
  ids the source names that no catalog file holds; lint requires every
  target to be catalogued or listed there); `note`, `sources`. In a model
  file targets are catalog ids; in an offer, ids the platform serves (its
  offers' and its own models' ids).
- **Access**: `access` (`public`, `restricted`) and `access_conditions`,
  every one of which applies: `{kind, amount, currency, at, locked, packs,
  note, source}` with `kind` one of `top_up_at_least`, `balance_at_least`,
  `savings_plan_at_least`, `pack_at_least` (amount and currency; `locked`:
  the amount stays locked while access lasts; `packs`: the provider packs
  of the condition's kind that count; `when`: the condition applies only where these hold, as
  `account has pay_by_credits`), `registered_before`, `paying_customer_since` (at, an
  instant), `real_name_verified`, `allow_listed`, `plan_required`,
  `approval_required`; or a group `{any_of: [conditions], note, source}`
  met by any one of them (a balance, a savings plan or a pack, each of
  at least CNY 200). A condition that differs per site goes in that
  site's listing; one for every model of a site goes on the site.
- **Weights**: `open_weights` (true, false: the source says no), and
  `open_weights_promised_by` (an instant the publisher promises them by).
- **APIs**: `dialects` (`anthropic.messages`, `openai.responses`,
  `openai.chat_completions`, `google.generate_content`, vendor dialects
  such as `dashscope.multimodal_generation`, ...), `regions` (of its
  sites), `scopes`, `inference_geos` (where inference runs, as a request
  chooses it), `modes` (batch, flex, priority, fast, ...), `clusters`.
  Each mode has `select`: how a request chooses it (fields to set, an
  endpoint, a header, or an account or project setting), `over_limit`
  (downgraded or rejected beyond its limits), `available: false` where the
  source says a model lacks a mode its siblings have, and where stated:
  `billed_by` (`{response_field}`: the tier billed is the one the response
  echoes), `fallback_to` (a mode or `standard`), `max_wait` (`{header,
  max}`), `requires` (account features, such as an activation), `window`
  (`{field, min, max}`, a batch's completion window), `result_retention`,
  `cancel_after`, `limits` (a job's `max_requests`, `max_file_size`,
  `max_line_size`, `single_model`, `required_fields`,
  `expected_completion`), `fallback_when` (`rate_limit`,
  `traffic_surge`, `capacity`), `changeable_after_submit: false` (a task's
  tier is fixed once submitted) and `max_wait.on_timeout` (`error` or
  `standard`). A `setting` is `account`, `project` or `deployment` (a
  setting of the custom endpoint the request names: an Ark endpoint's
  default service tier); a select alternative may carry its own
  `lifecycle` (Batch Chat: deprecated). Where a mode is unavailable for
  some requests, constraints on `modes.<name>` say so (`request has
  batch_deployment_id`, `request has custom_model`, a key kind); an
  outcome it leaves unbilled is the book's `unbilled`.
- **Capabilities**: `text` (context and output limits; `when` entries
  `{when, <limits>, as_published}` set limits where conditions hold, the
  most specific winning: DeepSeek's default output length by thinking mode
  and effort, `Text.Limits(attrs)` in Go; `as_published`
  for a limit printed only abbreviated, `"256K"`, instead of the count;
  `output_over_context`: `lowered` or `rejected`; `output_fields`
  (`{dialect, field, counts: answer | answer_and_reasoning, default,
  max, over_limit: truncated | rejected}`: what each request field that
  caps output counts, as Ark's `max_tokens` the answer only and
  `max_completion_tokens` answer and reasoning; a default printed above
  the printed max is written with a `conflicts` entry about it), while
  `reasoning_counts_toward_output` says whether the file's
  `max_output_tokens` includes reasoning), `thinking` (below),
  `modalities`, `image`, `pdf`, `tools` (function calling, built-in tools
  and their versions, the `service` billing one; a built-in tool's
  `invocation` (`model_decides`, `always`), `forced_choice: false`,
  `exclusive` (no other tools or functions beside it), `requires`
  (account features), `input_modalities`, `option_limits`
  (`{option: {max_items}}`), `max_input_size`, `max_input_pixels`,
  `usage_field` (`usage.tool_usage.web_search`)), `structured_output`,
  `structured_output` details below, `cache` (modes, `can_turn_off:
  false` (the automatic cache cannot be turned off), `min_tokens`,
  `by_mode` (`{mode, variant, min_tokens | no_minimum, select,
  requires}`: per mode and variant, as Ark's explicit `prefix` and
  `session` caches, the minimum over `min_tokens`
  (`Cache.MinTokensFor`), how a request selects it and the account
  features it needs), `recommended_min_tokens`, `lookback_blocks`,
  `routing`, and `lifetimes` with `ttl` or `min`/`max`, `expiry`:
  `sliding` (a hit restarts it), `fixed_at_write` or `absolute` (an
  expiry instant the request sets, `default_ttl` the lifetime one gets
  that sets none), the request `field` carrying it with its `field_unit`
  (`unix_seconds`, `seconds`), and `applies_to` (`stored_response`: it
  bounds the stored response too)); what explicit caching rules out is
  constraints (`when request has explicit_cache`, `request has
  previous_response`, `request has cache_creation`; effect `unchanged`
  for a field that must stay as the creating request had it),
  `conversation`, `delivery` (`streaming`, `websocket`, `result_url_ttl`,
  `max_downloads`, and `async_task`: `retention` `{of: task | draft |
  cancelled_task, duration, from: creation | completion, effective_from,
  effective_until}`, `callback` `{field, sent_on: status_change |
  terminal, body: task, retries, retry_states, ack_timeout}`, `states`,
  `cancel_states`, `delete_states`, `expiry` `{field, from, state}`: a
  task unfinished the time a request field sets after creation ends
  `expired`), `session` (a live session, streamed over one or more
  WebSocket or WebRTC connections: `max_duration` and
  `max_duration_with_video`, the limits without context window compression
  where `unlimited_with_compression`; `connection_duration`, with
  `connection_duration_approximate` where the page says about; `resumption`;
  `proactive_audio`: `always`, `optional` or `unavailable` (the model may
  leave input that is not relevant unanswered); `proactive_video`;
  `affective_dialogue`), `decision` (`{max_questions, question_types,
  choice_options, score_levels}`: what one request of a decision model
  asks; ranges), `request_fields`,
  `request_field_defaults` (`{field, value, when}`: defaults the API
  applies to dialect fields a request leaves out, the most specific that
  holds; `Model.FieldDefault`), `recommended_sampling` (sampling values
  the publisher only recommends),
  `fallback_credit` (`{issues, token_field, redeemable_on, valid_for,
  same_endpoint, endpoints}`: a refusal's credit token redeemable on
  other ids; a beta header it needs is a constraint on `fallback_credit`),
  `document` (`{max_files, max_size, formats}`, document files beyond
  `pdf`). Beta features are capability fields with a `needs_header`
  constraint on them: `thinking.interleaved`, `tools.token_efficient`,
  `tools.input_examples`, a `text_modes` entry for a larger context, a
  `thinking.display` entry for full thinking (with `restricted` where
  the account team grants it, and `wire_value: false` where the header
  alone turns it on: the request sends no display value).
- **Media**: `tasks` (`chat`, `image_generation`, `image_edit`,
  `layer_decomposition`, `video_generation`, `video_edit`,
  `text_to_speech`, `speech_to_text`, `speech_to_speech`,
  `speech_translation`, `embedding`, `music_generation`, `decision`; lint requires a model with a speech,
  transcription or embedding task to be served by dialects of that kind,
  or for speech by a chat dialect with audio out or in), `image`, `video`,
  `audio` (audio in and out: formats, voices, custom voices, token rate;
  below), `speech`, `transcription` and `embedding` (below),
  `parameters` (request fields beyond
  the dialect's vocabulary, with `in`: `body`, `query` or `header`;
  conditions name one as `parameters.<name>`), `served_via` (a model used
  inside another request, as a tool's model), `watermark` (`marks`: `{kind:
  visible_label | invisible | c2pa | metadata, name, text, position,
  standard, fields, lifecycle, default, opt_out: request_field | account
  | project | endpoint, field, header}`: a visible label's `text` as
  printed and its `position`, a metadata mark's `standard` (GB
  45438-2025), the `fields` it writes and its `billing`). `billing`
  (`{free: true, promotional, effective_from, effective_until, note,
  source}`, on a watermark mark or a built-in tool): how a feature with no
  price of its own is billed (free for a limited time, with no end
  stated: no `effective_until`). A parameter's
  `defaults` (`{when, value}`, the most specific that holds, else
  `default`) are its conditional defaults; `min_exclusive` and
  `max_exclusive` open its bounds; `integer: true` takes whole numbers
  only, `step` values min plus a multiple of it (frames 25+4n: min 29,
  step 4); `overrides` names fields it wins over when both are sent;
  `value_meanings` (`{value, means: model_decides | random, label, when}`)
  say what single values mean (-1 for duration: the model decides) or
  stand for (`1`: obj); `aliases` are short forms; `echoed` (the
  response returns it), `on_invalid` (`error`, `ignored`). A parameter's
  values are at most one of `values`, a range (`min`, `max`), free
  `input`, or `forms`: exclusive alternatives, a request sending a value
  of exactly one (`{values, when, note}` named tiers, or `{dimensions,
  when, note}` WIDTHxHEIGHT within a size rule `{min_pixels, max_pixels,
  aspect_min, aspect_max, min_edge_px, max_edge_px, multiple_of_px}`, the
  same shape as `image.output_size_rule`, which states the bounds of a
  dialect's own size field); a parameter may also state none of them
  (only a `default`). `source` or `sources` cite a parameter read from
  another page (a Files API page). `in` is
  `body`, `query`, `header` or `text_command` (`--name value` in the
  prompt text); `dialect` names another request's dialect that carries
  it (a Files API upload setting, `ark.files`). A range or default that
  depends on another parameter is one entry per case, each with its
  `when`. A condition on `parameters.<name>`
  tests the effective value: what the request sends, else the
  parameter's default (`Model.WithParameterDefaults`; `Price` and
  `Applying` use it).

  Bounds are `range` objects (`{min, max, default, min_exclusive,
  max_exclusive, as_published, formula}`, exact decimals: "more than 14
  px" is `{"min": "14", "min_exclusive": true}`; a bound printed only
  abbreviated goes in `as_published` (`{"min": "110K", "max": "670K"}`)
  instead of `min`/`max`, and `formula` keeps a formula printed beside
  it, as printed, never evaluated: `"max_frame_tokens * 42 * 42"`) and aspect ratios `{min, max}` (`"0.4"`,
  `"1:150"`). A value the source only recommends is a field of its own
  named `recommended_<limit>`, never a flag on the limit. Output tokens
  counted from pixels are `output_tokens_rule` on `image` and `video`
  (`{pixels_per_token, seconds, rounding, usage_field}`: tokens = (sum of
  width x height x frames) / pixels_per_token, frames for video fps x the
  `seconds` summed, input video counted at the output's size and fps;
  `PixelTokenRule.Tokens`); the same shape with `max` (tokens per image
  or frame) is `image.input_tokens_rule`, how input images are counted
  (min(width x height / 784, 1312)).
  A parameter's `max_characters`, `max_tokens` and `max_bytes` bound a
  free-text value. Parameters are keyed by dialect and name: an `apis`
  block's by its dialect, a file parameter by its `dialect` where that is
  one the file is called with; one name may take other values per
  dialect, and a condition in a dialect's block is checked against that
  dialect's (lint).
- **Constraints**: when a capability does not hold.

  ```json
  { "target": "request_fields.temperature", "effect": "unavailable",
    "when": [{ "attr": "thinking_level", "op": "is_not", "string": "none" }] }
  ```

  Effects: `unavailable`, `default_only`, `range` (`min`, `max`),
  `not_with` (another field), `not_value` (one value, such as `store: true`),
  `max_items` (a list takes at most `number` items: stop sequences, one
  output modality), `unchanged` (must stay as in the request that created
  the state this one continues),
  `ignored` (taken but without effect), `clamped` (values beyond `min` or
  `max` are used as that bound), `needs_header` (a beta header the request
  must send; `headers` for alternatives, `value` when only one value of the
  field needs it), `restricted` (only organizations the publisher admits),
  `not_resident` (outside a region's data-residency guarantee), `required`
  (with `value`: sent with that value), `needs_text`, `not_enforced`,
  `must_be_first` (content
  of the target, such as `modalities.input.video`, must come first in the
  message content). `unchanged` also holds a field to the request or task
  this one names (`model` `unchanged` `when request has draft_task`: the
  same model as the draft task). A constraint with `lifecycle: deprecated` is slated to
  change. A target is a path in the file, `modes.<name>`,
  `regions.<name>`, a request field (`request_fields.reasoning.summary`),
  the request's content (`request_content.text`, the prompt text;
  `request_content.<role>`, its media inputs in a registry `media_roles`
  role, the neutral `MediaRole` words; `request_content.reference.image`
  those of one modality) or `model` itself. Conditions can name the API version (`api_version`),
  the account's settings (`account` has `zero_data_retention`) and what the
  request carries (`request` lacks `server_tools`).
  Checks are made against the *effective* request: what it sends, plus the
  defaults the model applies to what it leaves out.
- **`apis`**: where one dialect differs from the rest of the file (fewer
  tools on Chat Completions, a mode only on the Responses API). A block
  there merges into the file's field by field; `unknown` lists facts that
  dialect's documentation does not state; `dialect_lifecycle` marks a
  dialect the publisher has deprecated for the model, `dialect_dates` its
  stages on that dialect where they differ (a batch API that takes it
  until retirement after the end of sale). A site listing has
  `apis` of its own (which APIs of that site mark implicit cache): on a
  dialect's view they merge after the listing's own blocks.
- **Prices** (below) and **`conflicts`**.

Also: `watermark.available: false` where the source says the output
carries no mark; `rejected_headers` (`{name, value}`: header values the
API rejects, a beta flag returning 400); `tools.result_images` (whether a
tool result may carry images) and `tools.result_media` (audio, video and
documents); `tools.async` (a client tool call can run asynchronously) and
`tools.blocking` (it can block the model until its result comes; `false`:
asynchronous calls only); `conversation.note`; constraint targets under `request_fields.`
may name camelCase request paths as written.

### Structured output

`structured_output` holds `formats` (`json_object`, `json_schema`), the
JSON Schema `keywords` the source lists as supported (`{keyword: true}`),
`keywords_unlisted` (`rejected`, `ignored` or `unknown`), the
`schema_dialect` a publisher defines (`{name, url}`), `strict_default`,
`enum_case_preserved`, `grammar_cache` (how long a compiled schema is
cached), and `schema_limits` (`pattern_lookaround`, `max_properties`,
`max_nesting_depth`, `max_enum_values`, `max_string_characters`,
`max_strict_tools`, `max_optional_parameters_per_request`,
`max_optional_parameters_per_schema`,
`max_union_type_parameters_per_request`,
`max_union_type_parameters_per_schema`, `compile_timeout`, `recursion`,
`optional_fields`, `additional_properties`, `root_object_only`). What the
API does with one keyword is a constraint on
`structured_output.keywords.<keyword>`: `unavailable` (the request fails),
`ignored` (stripped silently: the output may not match, so validate it),
`range` (`minItems` only 0 or 1; `max_exclusive` for an open upper
bound), `not_enforced` (accepted, best effort; with `min`/`max`, enforced
within them). Where a source states a rule for a class of keywords
without naming them ("array constraints beyond minItems of 0 or 1 are not
supported"), the constraint is on `structured_output.keyword_classes.<class>`,
a registry `keyword_classes` entry (`array_validation`: the JSON Schema
2020-12 Validation Keywords for Arrays); a constraint on one keyword wins
over its class's (`Registry.KeywordConstraints`). `needs_text` says a format needs a word in the messages
(`json_object` needs "JSON"). Limits that hold only for strict requests
are constraints `when request has strict_schema`. Also `key_order`
(`schema`, `required_first`), `string_formats` and
`string_formats_unlisted`, and more `schema_limits` (regex features,
`external_refs`, `enum_complex_values`, `all_of_with_ref`,
`max_enum_string_characters`, `additional_properties_default`,
`size_limited` where large schemas may fail without numbers).
`strict_default` (and `tools.strict_default`) is `true`, `false` or
`when_compatible`.

Inputs beyond text: `image` (forms, formats, sizes, `max_input_sizes`
by input form and `max_total_input_sizes` per request; `input_edge_px`,
`input_pixels` (ranges), `input_aspect_ratio`, `input_out_of_range`
(`rejected` or `scaled`); `detail_levels[]` with `tokens` and `pixels`
ranges or `pixels_as` (`{min, max}` as printed `WIDTHxHEIGHT`);
`input_tokens_rule`; `animated_input`: `video` where animated GIF/WebP
are read and billed as video; for generation also `layers` (`base_image`,
`base_format_field`, `partial_success`, `fields`, `ocr`, `ocr_output`),
`transparency` (`output` `rgba`, `rgb`, `as_input`, `model_decides`;
`input` `{count, alpha_required, formats}`), `auto_size` (`{pixels,
below, above}`), `max_input_and_output_images`; and `when`
(`{when, input_formats, input_pixels, outputs, ...}`: limits where
conditions hold, the most specific replacing the block's own,
`Image.Under`), `video` (`input_forms`, `input_formats`,
`max_input_size`, `max_input_sizes` by input form, `input_fps`,
`input_frames`, `input_tokens_per_frame`, `input_pixels_per_frame`,
`input_tokens_per_video` (ranges), `frame_resampling` (`{above, below}`:
`{frames, tokens_per_frame}`), `frame_timestamp`, `audio_track`
(`{understood, formats}`), `recommended_max_resolution`, `input_image`,
`reference_video` (fps, pixels, aspect ratio, edges, clip seconds,
total, `encodings`, `resolutions`), `reference_audio` (`{clip_seconds,
max_total_seconds, formats, max_size, input_forms}`), `languages` (of prompts),
`face_input` (`{real_faces, exceptions}`), `default_size_rule`, beside
the generation facts: `output_modes` (`follows_input`: `resolution`,
`size`, `aspect_ratio` or `duration` follow the input instead of a value
of the mode's own; `follows_input_tolerance` (`{duration: {below,
above}}`): how far the output may fall short of or exceed it, as an edit
up to 0.4 s shorter than its source), `output_encodings` (`{when, container,
video_codecs, audio_codecs, pixel_format, bit_depth, audio_channels}`),
`last_frame` (`{formats, size, field, watermarked}`), `interactive_inputs`
(`keyboard`, `text`: what a client sends to steer a video generated live),
`auto_duration` (the
model may choose the length itself: a request's `AutoSeconds`, sent as
`duration` -1 where the API takes it, OpenRouter's and Ark's, and refused by
the others)) and `audio`
(`max_input_duration`, `max_input_sizes`). Input forms are `base64`,
`url`, `file_id`, `object_storage` (`tos://`), `asset_id`
(`asset://`) and `upload` (a file part of a multipart request).

### Audio, speech, transcription and embeddings

One model may be served by a chat dialect and by speech, transcription or
embedding dialects; it lists every view its pages document (a Gemini TTS
model lists `google.generate_content` and its speech sibling), and its
blocks hold for each. A `speech` block needs a speech dialect or a chat
dialect with audio out, a `transcription` block a transcriptions dialect
or a chat dialect with audio in, an `embedding` block an embeddings
dialect (lint). Offers state all four blocks themselves: they are serving
facts, never taken from the model file.

`audio`:

- `input_formats` and `output_formats` are entries `{value, format |
  container, codec, pcm, sample_rate, channels, note}`: `value` is the
  format as the page names it (the wire value where a request field takes
  it), `format` the registry `audio_formats` word that describes it, or,
  where the page states a format only in part, `container`, `codec` and
  `pcm` (a part left out is unknown: OpenAI's `"opus"` is `{"value":
  "opus", "codec": "opus"}` where the page names no container), plus the
  `sample_rate` and `channels` the page fixes for that value.
  `AudioFormatEntry.Describe` gives the whole description as a
  `neutral.AudioFormat`.
- `input_sample_rates`, `output_sample_rates`, `output_bitrates`,
  `output_bitrate_range` (a range, bits per second like `output_bitrates`;
  bounds printed in another unit go as printed in its `as_published`,
  `{"min": "6 kbps", "max": "510 kbps"}`, never converted),
  `output_channels`, `input_forms`, `max_input_size`, `max_input_sizes`,
  `max_input_duration`, `max_input_bytes`, `output_duration` (the length
  of every output where the page fixes it), `bit_depths`,
  `tokens_per_second`, `tokens_rounding`.
- `when` (`{when, max_input_duration, max_input_size, max_input_sizes,
  input_sample_rates, output_sample_rates, output_bitrates,
  output_bitrate_range, output_channels}`): limits where conditions hold,
  the most specific replacing the block's (`Audio.Under`): 30 minutes with
  diarization, other sample rates for `parameters.format is opus`, the
  async operation's longer input (`operation is async_invoke`).
- `voices` (built-in, as a request names them), `preset_voice_count` (a
  range: how many preset voices there are where the page counts them
  without naming them; over 2,000 is `min` 2000 with `min_exclusive`),
  `default_voice` (one of `voices` or matched by an `id_patterns` entry, or
  any name where presets are only counted; lint), `voice_languages`
  (`{voice: [languages]}`, keys among `voices`), `voices_listed_by`
  (`{dialect, note, source}`: where the page says the list is).
- `custom_voices`: `{from_prompt, from_recording, max_per_organization,
  limits_by_method, id_patterns, scope, bound_to_model, ttl, note,
  source}`; `limits_by_method` (`[{method: from_recording | from_prompt,
  max_per_organization, note, source}]`) where the page limits each
  method apart; `id_patterns`
  are regular expressions created voices' ids match
  (`CustomVoices.IsCustomID`); `scope` (`account`, `project`, `site`) is
  written only where a page states where a created voice can be used.
- `no_preset_voices` (`{note, source}`): the page states the model has no
  preset voices and speaks only voices the caller creates; never beside a
  non-empty `voices` (lint). A speech check then refuses a voice that is not
  a created one (Unsupported, with the statement's page as its source).
- Input modalities that differ by operation within one dialect (a
  synchronous call reading text and images, its job reading video and
  audio too) are constraints on `modalities.input.<modality>` with a
  condition on `operation` (registry `operations`: `invoke`,
  `async_invoke`); speech, transcription and embedding checks set
  `operation` to `async_invoke` for a deferred request and `invoke`
  otherwise.

`speech`: `max_input_characters` with `max_input_counted_as` (`billed`,
`code_points`, `utf16_units`, `bytes`), `billed_characters` (below),
`markup` (`ssml`, `latex`), `instructions` (`{max_characters}`), `speed`
(a range), `multi_speaker` (`{max_speakers, preset_voices_only}`),
`timestamps` (`{granularities}`), `stream_framings` (`raw`: the audio
bytes as made; `events`: the dialect's event stream; `json_array`),
`aggregated_audio_in_stream` (the last event repeats the whole audio),
`languages`, `languages_as_published`, and `when` (`{when, <any of these
limits>}`, the most specific replacing the block's: `Speech.Under`).

`billed_characters` states how `text_in_characters` counts a request
completely, or marks what is unstated: `counts` (`code_points`,
`utf16_units`, `bytes`), `weights` (`[{script, weight}]` per ISO 15924
script, unlisted scripts weighing 1: "1 汉字 = 2 characters" is `{"script":
"Hani", "weight": 2}`), and how `instructions` (`counted`, `not_counted`),
`ssml` (`text_only`: tags are free, `markup_counted`) and `turns`
(`text_only`: speaker labels are free, `all_fields`) count, each
`unstated` where the page does not say: a request using an unstated part
has no quantity, never a guessed one.

`transcription`: `response_formats`, `timestamps` (`word`, `segment`,
`character`, `utterance`), `diarization` (`{max_speakers, known_speakers: {max,
clip_seconds}}`), `max_languages`, `languages`, `languages_as_published`,
`language_detection`, `prompt` (`{max_tokens, max_characters}`),
`keywords` (`{max_items, weights, extra_weights, over_limit}`:
`extra_weights` `[{value, max_items}]` are discrete weights outside the
`weights` range, 50 for a super hot word at most 50 times, lint;
`over_limit` `rejected` or `sampled`, max_items taken at random),
`logprobs`, `channels` (`{max,
billed: each | once}`: whether each channel is billed apart; a tariff
fact, never a licence to multiply a total), `usage_reports` (`billed`: the
usage a response reports is the billed quantity; `audio_length`: the
audio's length before channels, minimums and increments; `unstated`),
`result_file` (`{ttl}`) and `when` (`Transcription.Under`). Combinations
are constraints (`request_fields.timestamp_granularities` `unavailable`
unless `parameters.response_format is verbose_json`).

`embedding`: `dimensions` (`{values, default}`) or `dimensions_range` (a
range), never both; `recommended_dimensions` (inside either); `vector_types`
(`float`, `int8`, `uint8`, `binary`, `ubinary`, `sparse`); `packings`
(`json`, `base64`); `records_per_input` (`one`, `per_modality`,
`per_segment`); `max_inputs`, `max_input_tokens`, `max_total_tokens`,
`max_input_characters`, `max_input_bytes`, `max_parts` (by modality);
`fuses_parts` (several parts give one vector); `token_inputs`; `purposes`
(`[{word, value}]`: a registry `embedding_purposes` word or the model's
own, with its wire value; `Embedding.PurposeValue` falls back to the
dialect's `embedding_purpose_values`); `purpose_prefixes` (`[{word,
template}]`, the text the publisher says to put before an input, as
printed, for a purpose of `purposes` or the registry); `truncation`
(`{values, default}`: `none`, `start`, `end`, `auto`); `over_length`
(`truncated`, `rejected`); `normalized` (`always`,
`at_default_dimensions`, `on_request`); `instructions`; `as_published`
(by field, the limits printed only abbreviated or approximately: `8K`,
`~20 MB`, the field then absent, lint); `languages` and
`languages_as_published`; `multi_vector` (`{compressions, note,
source}`): token-level vectors the model offers beside one per input,
with the compressions the response may use (`blosc2`, `zstd`).

A video token use printed abbreviated or as a range on an embedding
model is `video.input_tokens_per_video` or `input_tokens_per_frame` (both
ranges): "[10K, 80K] tokens per video" is `{"as_published": {"min":
"10K", "max": "80K"}}`, "[128, 640] tokens per frame" `{"min": "128",
"max": "640"}`.

### Thinking

`thinking` holds the neutral settings; the registry says which request
fields carry them.

- `control` names a registry control. A control is `{description,
  fields}`, each field `{dialect, path, role, values}` with `role` one of
  `switch` (thinking on or off, or the mode: `thinking.type`,
  `enable_thinking`), `depth` (the level or effort: `reasoning_effort`,
  `reasoning.effort`, `output_config.effort`), `budget`
  (`thinking_budget`, `thinking.budget_tokens`), `retention` (keeps or
  clears earlier reasoning: `thinking.keep`, `thinking.clear_thinking`,
  `preserve_thinking`), `display` (what the response shows) and `split`
  (`reasoning_split`). `values` appear only where the control fixes them
  for every model; a model's own words are its `modes` and `levels`.
  Publishers whose fields differ get their own control
  (`deepseek_thinking`, `moonshot_thinking`, `minimax_thinking`,
  `zhipu_thinking`, `ark_thinking`, `dashscope_thinking`).
- `modes` (how the model thinks at all: `thinks` yes, no, dynamic, ...;
  absent where the source names a mode without saying whether it thinks),
  `levels` (how much, in the publisher's words; `value` the word sent,
  `treated_as` the level the model actually uses, `thinks: no` for a word
  that turns thinking off), `display` (`tokens_of: full` where a summary
  is shown but usage, billing and effort count the full reasoning;
  `wire_value: false` where no request value selects it and a
  `needs_header` constraint on `thinking.display.<name>` turns it on
  alone, as Bedrock's developer mode for raw thinking: lint requires the
  constraint, and the dialects write no display field for it),
  `budget_to_level`, `can_turn_off`
(`false` where the source says thinking cannot be turned off; lint
requires `true` wherever a mode or level has `thinks: no`), `unsupported`
(`{word, of: level | mode, response: error | unstated, dialects,
endpoints}`: values the source says the model does not support, and
whether the API then fails) and `unlisted` (`rejected` where the source
says any other value errors, `passed_through` where it sends other values
on as they are, `accepted` where it takes other values without saying
what they do; else unknown; `of: level | mode` limits it to one kind of word). A value the API accepts but
runs as another is a level with `treated_as` or an alias; a value it
rejects is `unsupported` with `response: error`: the two never mix.
  A level's `aliases` (`{word, dialects, endpoints, note}`) are other words
  a dialect or endpoint takes for it (`minimal` for `low` on Chat
  Completions); a word that turns
  thinking off is a level of its own, not an alias.
- `carrier`: `field` (reasoning in a field or block of its own) or
  `inline_tags` with `inline_tags: {open, close}` (`<think>`, `</think>`).
- `replay`: how earlier reasoning goes back on later turns: `field`
  (`reasoning_content`), `rules` (`send`: required, used, ignored, with
  `on_missing` (`error`, `recovered_or_error`, `degraded`) and conditions
  such as `request has function_tools`), `on_invalid` (what tampered
  reasoning gets: `error`, `ignored`), `precedence` (the field used when
  several carry it), `requirements` (what reasoning sent back by hand
  keeps: `item_ids`, `encrypted_content`,
  `items_since_last_user_message`),
  `server_retention` (`none`, `tool_loop`: kept within a tool loop and
  dropped at the next user turn, `all`), `billed_as` (the meter sent-back
  reasoning is billed as, `text_in`), `selected_by` (`{field, default}`:
  the request field that turns use of it on or off).

The catalog holds what a client needs to pick a model and avoid requests
that are bound to fail. Encoding requests and detailed request validation
belong to code.

## An offer

An offer is one deployment a platform serves:
`catalog/embedded/<platform>/offers/<publisher>/<slug of ids[0].id>.json`. A
platform that serves one model twice (Model Studio's own `kimi-k3` and the
Moonshot-run `kimi/kimi-k3`; an economy and a standard deployment) has two
offers. An offer names the catalog model (`model: {publisher, id}`) where
the platform's pages say which it is; one that names none goes in
`offers/_/`, has a `display_name` and stands on its own facts. It states
only what is the platform's own:

- `operator`: who runs the deployment, where it is not the platform
  itself ("served by Zhipu"): a provider key, or a key of the platform's
  `operators` for a party with no provider file. Absent: the platform.
- `ids`: the ids requests name for this deployment, each with the
  `inference_geo` it runs in (Bedrock's in-Region id, its `us.`, `eu.`, ...
  geographic profiles and its `global.` profile), the `regions` it can be
  called from, the `endpoints` and `dialects` that take it, the
  `operations` of the dialect that take it where only some do (registry
  `operations`: `invoke`, `async_invoke`; Bedrock takes a geo profile id
  in InvokeModel and the base id in StartAsyncInvoke), and `billing`
  (`per_use`, or `concurrency`: requests naming it are billed by
  purchased concurrency slots only, with no per-use charge).
- `same_weights_as`: another offer of the platform (its first id) the
  platform says runs the same weights (an economy edition); `recommended:
  true` where the platform names this the version to use.
- Everything about how the platform serves the model, in the model file's
  vocabulary: `dialects`, `sites`, `regions`, `inference_geos`, `modes`,
  `lifecycle`, `dates`, `text`, `modalities`, `thinking`, `tools`,
  `structured_output`, `cache`, `request_fields`, `image`, `video`,
  `audio`, `speech`, `transcription`, `embedding`, `constraints`, `apis`,
  `prices`, `conflicts`, `source`, and `unknown` for model facts the
  platform's pages leave open.

**Absent means unknown, defaults included.** Facts never carry over from
the publisher's file to a platform: a reseller may cap the context, accept
other effort values, default to another effort, drop tools or change
structured output. The merged view (`Offer.Model` in Go, `view` in lint) takes from
the model file only what the model *is*, `$defs.modelFields` in
`schema/offer.schema.json` (id, family, tasks, display name, description,
`variant_of`, knowledge and training cutoffs, open weights, license,
parameter count), and everything else from the offer, then removes the
offer's `unknown` paths. Everything lint checks for a model file it
checks for that view.

The same holds inside one publisher: where two endpoints of one site
serve one dialect with different semantics (Zhipu's `/api/paas/v4` and
its Coding Plan's `/api/coding/paas/v4`, Ark's `/api/v3` and
`/api/coding/v3`), they are two endpoint keys, and a site listing scoped
by `endpoints` carries what differs there (thinking levels, aliases,
defaults, unsupported words, constraints); conditions can also name the
`endpoint`, and site `plans` say which endpoints a plan uses.

The same holds for a platform where a capability is stated for one
endpoint only: the offer's `sites` listing scoped by `endpoints` carries
it, and `Model.At` merges it in for a `Location` with that `Endpoint`
(compaction on Bedrock's `runtime` endpoint, not on `mantle`):

```json
{ "conversation": { "compaction": false },
  "sites": [{ "site": "bedrock", "endpoints": ["runtime"],
              "conversation": { "compaction": true } }] }
```

Bedrock prices are copied from the pricing page, which shows one table per
source Region (global profiles in one table, geographic and in-Region
inference in the other): each rule names the inference geo and the exact
set of Regions that share its cells. Regions the page gives no value for
stay unpriced. Reserved tier capacity is priced on the meters
`reserved_input_tpm` and `reserved_output_tpm` (unit `tpm_hour`: per hour
per tokens-per-minute of reserved throughput; `per` 1000 prices 1K TPM),
with `commitment` (`P1M`, `P3M`) and `mode is reserved` in the conditions.

Routers whose catalogs change daily are not copied into files. The
`openrouter` package reads OpenRouter's models API and turns each entry
into an offer of the `openrouter` provider (prices, context, supported
parameters), mapped to a catalog model only where OpenRouter's own id is
`<publisher key>/<catalog id or alias>`; any other entry is an offer
without a catalog model. Each pricing key maps to a meter by the
definition OpenRouter documents for it (the package doc lists them and
where OpenRouter's values contradict the definitions).

The `fal` package does the same for fal: it reads fal's models API (each
image and video endpoint, its status, retirement and replacement, and
with `expand=openapi-3.0` its input fields as offer `parameters`) and
its pricing API (the unit price per billing unit, read with the
caller's key: fal says account discounts may apply, so these are the
account's prices, not list prices) into offers of the `fal` provider.
An offer names a catalog model only where the endpoint id is exactly
`<publisher key>/<catalog id or alias>`; fal's own `fal-ai/...`
endpoints name none, as no fal page says which publisher snapshot they
serve.

### Relays and local servers

OpenAI-compatible relays (one-api and new-api style gateways) and local
servers (Ollama, llama.cpp, vLLM) publish no fixed facts and are not
catalogued. Describe one as an `upstream.ManualTarget`: its base URL as the
user typed it, the dialects it speaks (openai.chat_completions, mostly) and
how each authenticates, each dialect's native auth (`upstream.NativeAuth`,
its publisher's) unless given; a server that takes requests unauthenticated
is given `catalog.AuthNone` alone (an empty list is refused: unknown is no
answer). A gateway that stores a relay's root gives it with
`upstream.BaseRoot`, and each dialect adds its documented base path; a
dialect served elsewhere takes its own base, read in its own mode (`Bases`). `upstream.Resolve`
reads each base with the dialect's own paths and corrects nothing silently:
a base that would double a segment, names another API version or can be
read more ways is an error with a typed reason and the candidates, unless
the target accepts corrections or takes the base as typed (see "Resolving
an upstream"). A catalogued provider's host is not a relay: it is refused
with the catalog target to use (`upstream.Lookup`). Call it
with the API of the dialect, the resolved options (`Dialect.Options`, the
base URL among them), its signer, and no catalog model. Nothing is checked
against catalog facts then; the request goes as the caller built it.

Some formats only relays serve; their codecs are registered like any
other (registry `dialects`), with no catalog endpoint, and their paths
are relative to the relay's `/v1` base (registry `base_path`, from
new-api's documentation), and their auth is the caller's to
give (`openai.videos` takes OpenAI's bearer token as its native auth;
`newapi.videos` has no publisher in the catalog):

- `openai.videos` (`dialect/openai/videos`): the OpenAI Videos API shape
  (create, edits, extensions, remix, retrieve, list, delete, content).
  OpenAI shut its own Videos API down on 2026-09-24, so no OpenAI model
  or offer uses it; relays still serve the shape. A relay may answer the
  content download with a 302 to a signed URL: the `*http.Client`
  follows it and does not send the `Authorization` header to another host.
- `newapi.videos` (`dialect/newapi/videos`): new-api's own video task API
  (`POST video/generations`, `GET video/generations/{task_id}`), with
  only the fields its pages show; the upstream model's own parameters go
  in `metadata`, kept in the request's `Extra`.

## Prices

List prices, as published. What a consumer actually pays (discounts,
markups, currency conversion) is not here.

`prices` is a list of price books. A book holds one currency and is for one
site (`site`) or, without one, for every site; there is at most one book per
site and currency, and where a provider has several sites every book names
one. A site whose accounts hold balances in several currencies (DeepSeek's
USD and CNY balances) has a book per currency, and the account decides
which applies. A request is priced by its site's books; a model's, offer's
or service's book for a meter replaces the provider file's book of the
same site and currency. `tax`: `excluded` or `included` (absent: the source
does not say). `discount`: a fraction the provider takes off every price of the book
(OpenRouter's `discount`), applied after adjustments. `unit_value`
(`{unit: credit, price}`): the book's prices are in the provider's
credits, one credit costing `price` in the book's currency (the
reference evaluation multiplies by it).

Two sites, two books (USD per million tokens on one site, CNY on the
other, and a struck-through list price beside a charged one):

```json
[ { "site": "intl", "currency": "USD", "tax": "excluded",
    "rules": [
      { "meter": "text_in", "price": "0.30", "list_price": "0.60", "per": 1000000 },
      { "meter": "text_out", "price": "1.20", "per": 1000000 } ],
    "source": {"ref": "pricing"} },
  { "site": "cn", "currency": "CNY",
    "rules": [
      { "meter": "text_in", "price": "2.1", "per": 1000000 },
      { "meter": "text_out", "price": "8.4", "per": 1000000 } ],
    "source": {"ref": "pricing"} } ]
```

A rule:

```json
{ "meter": "text_in", "price": "0.50", "per": 1000000,
  "when": [{ "attr": "input_tokens", "op": ">", "number": "200000" }] }
```

- For each meter (and each `above` tier of it), the rule whose conditions all
  hold and which has the most conditions applies. Where two rules with as
  many conditions can both hold, a rule on the union of their conditions
  must decide (lint checks it), so the most specific rule always wins.
  A meter no rule matches is **unpriced**, never free.
- `meter` may list several meters that take the same rule (one price for
  text, image and video input).
- A rule can be a factor of another meter's price (`factor`, `of`) for the
  same request, before adjustments and in the same `above` tier, as
  publishers state cache prices; it has no `per` of its own. `of_units`
  prices one unit as so many units of another meter (a web search call
  billed as 8000 input tokens).
- `list_price` is the publisher's list price printed beside the charged
  `price` (struck through, "original"); it is never charged. `promotional:
  true` marks a price the publisher calls promotional. A promotion without
  a stated end has no `effective_until`.
- A meter's unit says what `per` counts: a duration meter (`container_time`,
  `audio_in_duration`, `audio_out_duration`) is priced, and has its
  `minimum`, `increment` and `max_billable`, in ISO 8601 durations (`"per":
  "PT1M"`); `text_in_characters` (unit `character`, counted as the model's
  `speech.billed_characters` says) per a number of characters.
- `minimum` is the least billed per use, `increment` the unit it is
  rounded up to, `precision` (on a duration meter, never with
  `increment`) the precision it is billed to where the page states no
  rounding direction ("accurate to the second": `PT1S`): a quantity that
  is a multiple of it is billed as it is, any other is undecided
  (`rounding_unstated` in package pricing), `max_billable` the most billed per use (billable input
  seconds capped at 5 s). `minimum_unknown: true` with a `note`: the source
  says a minimum exists but publishes no value; `minimum_varies_by` lists
  the attributes it depends on.
- `unbilled` (`[{when}]`): requests the book bills nothing for, any entry
  whose conditions hold (`outcome is_not succeeded`: only generated
  images or videos are billed; a flex request that `timed_out`).
- `adjustments` multiply the rules of the same block (a data-residency
  uplift, a discount stated as a percentage); every adjustment whose
  conditions hold applies, and their factors multiply.
- `allowances` are free quotas: `quantity` of a `meter`, or of several
  `meters` drawing on one shared total; `period` `day`, `month` or `once`
  (granted once, lasting `validity` from when it `starts`, as the source
  words it), absent where the source states none; `quantity_unknown:
  true` where the source says it exists but prints no amount,
  `quantity_as_published` (`"150K"`) in place of `quantity` where it
  prints the amount only abbreviated, `unit_unstated: true` (and no
  meter) where it prints an amount without saying what it counts; `per` `model_id` (each model id, snapshot and alias apart, has
  its own) or `account`; `scope`, `shared_with`, `excludes` (use that does
  not draw on it), `when`, `then` (`billed`, the default, or
  `unavailable`: a free trial after which the model cannot be called).
  `caps` limit what a period can bill.
- `storage_billing`: how a storage meter's time is counted, as this
  publisher states it: `{meter, period: clock_hour, partial: round_up,
  basis: max_stored | new_tokens | unstated}`. Only where the meaning is
  the same for every publisher does it sit on the registry meter
  (`billing`).
- `effective_from` and `effective_until` (instants) bound a book or one
  rule (an introductory price, then the regular one); after the end the
  meters are unpriced until new prices are written. `time_zone` on a rule
  or a book is the zone of their date-only instants, when the source
  states one.
- Gaps the publisher leaves (a mode with no long-context price) are written
  as `unpriced` rules, so one price is never read as another's.
- `equivalents` keep per-unit figures a publisher prints that are not what
  is billed (per-image estimates beside token prices, legacy tables), with
  the `meter` their `per` counts in, and `effective_from` /
  `effective_until` where the publisher dates them; they are never charged.
- A price whose quantity the page leaves open is kept on a meter that says
  so: `tokens_unstated` (a price per token without saying which tokens),
  `input_count` and `output_count` (a printed "count" without saying what it
  counts). No usage measures them: a use is never priced by them.
- Capacity is the meter `concurrency` (unit concurrency, `per` an ISO
  8601 duration: 100 per slot per `P1M`), included slots an allowance; an
  id whose `billing` is `concurrency` carries no per-use charge
  (`Model.Price` quotes `ConcurrencyBilled` for a request whose attr
  `model_id` names it).
- A price condition may name any region of the book's site, also one the
  model's `regions` do not list (a printed cell is a fact; the regions say
  where the model is served); a region the site does not have is an error.
- Packs, savings plans and subscription plans are not rules: they are the
  provider's `packs` and the site's `plans`.

### Price tables

Where the source prints a table, the book holds it as a table (`tables`),
not as one rule per cell. A table has the conditions all its cells share
(`when`), the attributes its rows vary by (`keys`), one column per meter
(`meter`, `per`, and `above`, `minimum`, `increment` or column-only `when`
such as `mode is batch` where they apply; `label` keeps the printed
heading), and rows: one value per key and one cell per column. A key value
is a string (`attr is value`), an array of strings (`attr in values`: one
row for every region that shares the same cells, as the page groups them)
or a condition without `attr` (`{"op": "is_not", "string": "global"}`,
`{"op": ">", "number": "200000"}`, `{"op": "within", "window":
"peak"}`), a list of such conditions that all hold (a two-sided range:
`[{"op": ">=", "number": "921600"}, {"op": "<=", "number":
"2601123.84"}]`), or `null`: no condition on that key, the row for every other
value (off-peak beside a peak row; the more specific row wins, as with
rules). A table may cite its own `source`, a book further `sources`. A cell is the price as printed; an object where the cell has more than
a price (`{"price": "0.30", "list_price": "0.60"}`, `promotional`, `note`,
`minimum`, `minimum_unknown` with `minimum_varies_by`, `factor`/`of`,
`effective_from`/`effective_until`/`time_zone` over the table's: any
rule field but meter, per, above and conditions, as the rule defines it); or
`null` where the page prints none: that cell is unpriced.

Each cell stands for exactly one rule: `{meter, per, above, ...: the
column's; when: table when + column when + the row's key conditions;
effective_from, effective_until, time_zone: the table's; the cell's own
fields over these}`.
Lint and `catalog` expand tables into these rules before anything else, so
every rule semantics above holds for them. Irregular cells (factors,
`of_units`, `list_price`, notes) stay rules beside the tables.

```json
{ "currency": "USD", "source": {"ref": "pricing"},
  "tables": [{
    "keys": ["inference_geo", "region"],
    "columns": [{"meter": "text_in", "per": 1000000}, {"meter": "text_out", "per": 1000000}],
    "rows": [
      {"inference_geo": "global", "region": ["us-east-1", "eu-west-1"], "cells": ["4.00", "20.00"]},
      {"inference_geo": {"op": "is_not", "string": "global"}, "region": ["us-gov-west-1"], "cells": ["4.80", null]}
    ]}]}
```

### Conditions

`is`, `is_not`, `in`, `not_in` on names; `has` and `lacks` on sets;
`>`, `>=`, `<`, `<=`, `==` on numbers, against a `number` or another number
attribute of the request (`{"attr": "input_video_seconds", "op": "<=",
"attr_value": "output_video_seconds"}`; missing either, it does not hold);
`within` on time windows. Where pages disagree on whether a numeric
threshold is inclusive ("at or above 200k" vs "above 200k"), the condition
takes `>` or `<` with `boundary: unstated` (and `number_max` where the
threshold is printed only as an abbreviation, 512k): values at the boundary
are undecided, and a price quote there carries `Undecided` instead of tiers.
An access condition (`balance_at_least`, ...) takes the same
`boundary: unstated`. The
attributes are the registry's `attrs`, among them:

- the request: `input_tokens`, `output_tokens` (output bands),
  `output_pixels` (per output image or frame), `n`,
  `input_modalities` and `output_modalities` (sets
  of modality words), `tool_types`, `tool_options.<tool>.<option>`
  (`tool_options.web_search.engine is search_pro`), `parameters.<name>`,
  `operation` (the API path after the base, `/v2/video_regeneration`, or a
  named operation, a registry `operations` word for a dialect's synchronous
  or asynchronous call, or a generation mode the publisher prices by without a
  request field), `request` (`has deployment_id`, `has document_input`,
  ...), `dialect`, `thinking_mode`, `thinking_level`, `mode`,
  `output_resolution`, `search_source`, `container_memory`,
  `input_audio_seconds` (the input audio's length as the caller states
  it: checks never measure audio, so it is unknown otherwise),
  `voice_kind`, `model_id` (the id the request names);
- where it goes: `site`, `endpoint`, `region`, `scope`, `inference_geo`,
  `user_location`, `api_version`;
- who sends it: `account` (account features), `billing_tier`, `key_kind`,
  `commitment` (the term of a capacity commitment, `P1M`);
- how it ended: `outcome` (registry `outcomes`: `succeeded`,
  `rejected_by_review`, `failed`, `timed_out`,
  `interrupted`, `no_reasoning_output`), where the source bills by it;
- when: `time`.

A time window is inline (`"time": {time_zone, windows, except_calendars,
judged_at}`) or a provider window by name (`"window": "peak"`). Provider
`time_windows` are `{name: {time_zone, windows, except_calendars,
judged_at}}`: weekdays and hours in an IANA zone, the provider
`calendars` whose days are outside them, and `judged_at`, which moment of
a request decides (`request_start`, `request_completion`, `billing_time`,
`unstated`). A calendar is `{key, name, dates, reference, note, source}`:
`dates` only as the source lists them; a calendar the source names
without listing days has none, and no date is ever invented for it.

A peak-hour rule with a holiday calendar:

```json
{ "time_windows": {
    "peak": { "time_zone": "Asia/Shanghai",
              "windows": [{ "weekdays": [1, 2, 3, 4, 5], "hours": ["09:00-12:00", "14:00-18:00"] }],
              "except_calendars": ["cn_public_holidays"], "judged_at": "request_completion" } },
  "calendars": [{ "key": "cn_public_holidays", "name": "Chinese public holidays",
                  "source": {"ref": "pricing"} }] }
```

```json
{ "meter": "text_out", "price": "16", "per": 1000000,
  "when": [{ "attr": "time", "op": "within", "window": "peak" }] }
```

`catalog.Model.Price` (and `Service.Price`) in Go is the reference
evaluation of these rules, one `Quote` per currency, at the request's
`Attrs.Time` (zero: now); a window judged at completion is tested at
`Attrs.Completed` and does not hold while that is unknown. A calendar
without dates cannot be decided: the request is taken to be on none of its
days and the quote's `Assumes` says so ("not a cn_public_holidays day").
Test vectors are in `catalog/price_test.go` and `catalog/semantics_test.go`.

More condition vocabulary: `request has explicit_cache` (the request
marks cache breakpoints itself, so implicit and explicit cache reads can
be priced apart on `cache_read`); `request has json_schema_output` (the
request asks for output matching a JSON Schema: a `json_schema` response
or output format; Bedrock's Converse then requires a strict flag); `output_resolution` (a resolution class
as the publisher bills it, one of the model's `image.outputs[].resolution`
or `video.output_modes[].resolution` words). Allowances renew per `hour`,
`day` or `month`, or come `once`: "1 GB of storage free, billed hourly"
is `{meter, quantity: 1, period: hour}`.

## The catalog bundle

Programs that are not written in Go do not read the files under
`catalog/embedded`. They read the bundle: the whole catalog as one JSON
document, which this repository builds and does not commit.

```
go run ./cmd/catalog-export -o dist     # writes dist/catalog.json
```

The bundle (`schema/bundle.schema.json`; types in `types/catalog.d.ts`)
looks like this:

```
{"format": 1,
 "digest": "sha256:<hex>",
 "registry": {...},                     catalog/registry.json
 "providers": {
   "<key>": {"provider": {...},         <key>/provider.json
             "sources": {...},          the sources member of <key>/sources.json
             "models": [...],           <key>/models/*.json
             "offers": [...]}}}         <key>/offers/*/*.json
```

- **The documents are the files.** Each document has the members of its
  file, in the file's order, with every value as the file spells it. That
  includes every `source` and `sources` ref, which resolve against the
  provider's `sources` and the registry's `sources`. Only whitespace and
  the `$schema` member (a path into this repository) are dropped. Nothing
  is added, merged or derived. A model is its file, not a view: an offer
  still names its model by `model.publisher` and `model.id`. The registry
  supplies the meaning of every name the documents use: dialects and their
  kinds, meters and units, condition attributes, tools and tool types,
  thinking controls, endpoint purposes, operations, audio formats and
  embedding purposes. Its `sources` are the pages its own entries cite.
- **Order and bytes.** Providers are in key order. Models and offers are in
  file path order. The document is compact JSON whose first two members
  are `format` and `digest`. The same files always give the same bytes,
  whatever their formatting. `npm run check` validates the exported
  bundle against the schema and type-checks it against the TypeScript
  types.
- **Digest.** The digest is `sha256:` followed by the hex SHA-256 of the
  bundle without its digest member, that is, of the same bytes with
  `"digest":"sha256:<hex>",` removed. Any change to any catalog file or to
  the registry changes it. Use it as the version and the ETag.

Using it:

- **Vendored at build time** (a TypeScript app): run the export at a
  pinned commit of this repository and copy `catalog.json` and
  `types/catalog.d.ts` into the app. Then
  `import type { CatalogBundle, Model, Offer } from "./catalog"` and read
  the JSON as a `CatalogBundle`. Store the digest to know which catalog the
  app was built with.
- **Synced from a gateway.** A Go gateway serves `embedded.Bundle()` (the
  bytes and their digest, made once) as they are, with the digest as a
  strong ETag:

  ```go
  b, digest, err := embedded.Bundle()
  // in the handler:
  etag := `"` + digest + `"`
  w.Header().Set("ETag", etag)
  if r.Header.Get("If-None-Match") == etag {
      w.WriteHeader(http.StatusNotModified)
      return
  }
  w.Header().Set("Content-Type", "application/json")
  w.Write(b)
  ```

  A client keeps the bundle and its digest and sends
  `If-None-Match: "<digest>"`. A 304 means its copy is current; a 200
  brings the new bundle. Before switching to it, check that its `format`
  is one the client reads. A Go program that receives a bundle loads it
  with `catalog.LoadBundle(b)`, which returns a catalog like
  `embedded.Catalog()` that takes an overlay through `WithOverlay`.
  `LoadBundle` refuses a bundle of another format, one whose digest does
  not match its bytes, and one whose registry differs from the registry
  compiled into the module. In that last case the module's code would read
  the bundle's names wrongly, so update the module first.

Stability:

- **Stable within a format.** The top level (`format`, `digest`,
  `registry`, `providers`) and each provider's entry (`provider`,
  `sources`, `models`, `offers`) are stable. So are the rules above:
  documents are the files' facts, the order is fixed, `format` and
  `digest` come first, and the digest is defined as above.
- **Not covered by `format`.** The documents follow the catalog's schemas
  (`registry`, `provider`, `model`, `offer`, `sources`), which are still
  early (see Status). A schema change shows up in the regenerated types
  and in the digest, not in `format`.
- **When `format` changes.** `format` is an integer. It increases only
  when the layout around the documents changes: a top-level or
  provider-entry member is added, removed or renamed, the order rules
  change, or the digest's definition changes. The module then writes and
  reads the new format only. A consumer that meets a format it does not
  know keeps its current bundle.

The types are generated, not written by hand. `npm run types` writes
`types/catalog.d.ts` from the JSON Schemas with `tools/types.mjs`, a small
generator. Each schema and each `$defs` entry becomes one named type:
`CatalogBundle`, `Registry`, `Provider`, `Model`, `Offer`, `PriceBook`, and
so on. A reference into another type's properties becomes an indexed
access, so no shape is written twice. Descriptions become doc comments.
Constraints that TypeScript cannot express, such as patterns and
conditionals, stay in the schemas. The file is committed so that consumers
can vendor it with the bundle. `npm run types-check` (part of
`npm run check`) fails when the file differs from what the schemas
generate, and compiles it with TypeScript.

## Go packages

The module `github.com/Bowl42/modelwire` carries the catalog and a protocol
layer built on it:

- `catalog`: the parser; it holds no model data. `Load(fs.FS)` and
  `LoadDir(dir)` read a catalog tree (`catalog/embedded` laid out on disk or
  in any file system); `Vocabulary()` is the registry, compiled in, with
  `Registry.ToolType(dialect, type)` and `Registry.TypeOf(dialect, tool)`
  for built-in tool types. From a catalog, look a model up by id or alias
  (or a retired id, `Catalog.Legacy`), view it as one dialect serves it
  (`Model.For`), and price a meter (`Model.Price`, `Service.Price`).
  `Catalog.Provider` gives a provider, its sites and their endpoints
  (`Site.Endpoint(dialect, region)`, `Endpoint.MapID`), its services and
  time windows; `Registry.Controls` gives each thinking control's request
  fields per dialect; `Catalog.Offers(model)` lists the platforms serving
  a model, `Provider.Offer(id)` finds an offer by platform id, and
  `Offer.Model` is the merged view, which `For` and `Price` take like a
  model file (its `Provider` is the platform, its `Offer` the offer).
  `Service.Target` views a service as a model the same way.
  `Registry.Dialects` gives each dialect's kind (`Registry.Kind`), base
  (`SiblingsOf`) and own `FieldDefaults`; `AudioFormatEntry.Describe` turns
  a model's audio format entry into a `neutral.AudioFormat`.
  Every property the schemas give a model, offer, provider file or overlay
  is a Go field under its JSON name, down to notes and sources (a test walks
  the schemas beside the types), so nothing is reachable only through `Raw`.
  `Catalog.WithOverlay` layers a caller's overlay over a catalog (see
  Overlays below). `Bundle(fs.FS)` writes a catalog tree as one bundle and
  `LoadBundle(b)` reads one back (see "The catalog bundle"). `Load` and
  `LoadBundle` refuse a catalog where a view `Price` serves (a model or
  offer, at no site or a site, as each dialect serves it) has several cache
  lifetimes and its writes resolve, as `Price` resolves meters, to a plain
  `cache_write` (which covers every lifetime), or where a request `Price`
  bills one lifetime's write for gets no rule of another's (decided with
  `Price`'s own matching, on requests made to meet each write rule); a
  source that prices every lifetime alike is written as one rule naming
  them all, one silent on a lifetime as a rule stating it unpriced.
  `Load`, `LoadDir` and `LoadBundle` take `WithValidation()` to check a
  catalog this module did not ship as the repository checks its own (see
  "Validating a catalog in Go" below). `Slug`, `ModelPath` and `OfferPath`
  are the file layout.
- `catalog/embedded`: the catalog this repository publishes, compiled in:
  `embedded.Catalog()` loads it once, `embedded.Bundle()` gives it as a
  bundle with its digest (see "The catalog bundle"). Only programs that
  import it carry the data; `catalog` and the dialects do not import it.
- `openrouter`: reads OpenRouter's models API into offers.
- `fal`: reads fal's models and pricing APIs into offers.
- `neutral`: the data model: one dialect-independent form of a request, a
  response, a stream of events, a job, an error, and what headers carry
  (`Meta`: request id, retry delay, rate limits; `Session`; `Credential`).
- `dialect`: each dialect's API, `dialect.API` (see "Using a dialect"
  below). Every dialect package exports its API values; converting between
  dialects is a decode and an encode, and same-dialect forwarding needs
  neither.
- `patch`: changes to a dialect's bodies and streams applied without
  decoding them, compiled once by `patch.New`.
- `auth`: request signing: `auth.Bearer`, `auth.Header`,
  `auth.GoogleAPIKey`, `auth.Query`, `auth.SigV4` (checked against AWS's
  published test suite), `auth.Volcengine` (Volcano Engine and BytePlus
  OpenAPI signing, checked against its guide's worked examples) and
  `auth.JWTHS256` (Kling's per-request tokens), each an `auth.Signer`
  (`Sign(*http.Request) error`). A signature over the body reads it through
  `GetBody`. `upstream.NewSigner` builds the one a catalog auth names.
- `pricing`: what a call costs, exactly, from a price source and its usage
  (see "Pricing" below).
- `upstream`: resolves a description of an upstream (a catalog site,
  region and endpoint, or a relay's base URL as a user typed it) into what
  a caller needs to send it requests, and validates it up front (see
  "Resolving an upstream" below).
- `attempt`: sends one request to one upstream and reads its answer, with
  first-byte, first-content and idle limits, and records what happened as
  facts: the outcome, a classification of any failure, times, usage (see
  "Sending one attempt" below).

The dialect packages, by publisher or platform (each exports the API values
named after its endpoints; `Name` is the catalog dialect name):

- Anthropic: `dialect/anthropic` (`Messages`), `.../counttokens`, `.../files`, `.../models`.
- OpenAI and compatible APIs: `dialect/openai/chat` (`Completions`),
  `.../responses`, `.../completions`, `.../images` (`Generations`,
  `Edits`), `.../videos`, `.../files`, `.../batches` (with `Line`,
  `InputLine`, `EncodeInput`, `DecodeOutput` for batch files), `.../models`,
  `.../speech` (`Speech`: the audio answer whole or streamed raw),
  `.../transcriptions` (`Transcriptions` and `Translations`: multipart and
  OpenRouter's JSON form, server-sent transcripts) and `.../embeddings`
  (`Embeddings`, also OpenRouter's multimodal inputs).
- Google: `dialect/google/generatecontent`, `.../interactions`, `.../models`,
  `.../predictlongrunning` (Veo jobs on the Gemini Enterprise Agent
  Platform, started with `:predictLongRunning` and polled with
  `:fetchPredictOperation` by operation name), `.../speech` (generateContent
  read as speech, a sibling view), `.../transcribe` (Interactions read as
  transcription, a sibling view), `.../embedcontent` (`embedContent` and
  `batchEmbedContents`), `.../predictembeddings` (`:predict` on the Agent
  Platform) and `.../asyncbatchembed` (`asyncBatchEmbedContent` jobs).
- Amazon Bedrock: `dialect/bedrock` (`Converse`, `AnthropicMessages`,
  `OpenAIChat`) and the InvokeModel bodies of other publishers:
  `.../novamessages`, `.../metallama`, `.../mistraltext`, `.../mistralchat`,
  `.../ai21jamba`, `.../writerpalmyra`, `.../twelvelabspegasus` (video
  understanding answered as text), `.../stabilityimages` and `.../lumaray`
  (video by StartAsyncInvoke), and the embedding bodies `.../titanembed`
  (`TextEmbeddings`, `MultimodalEmbeddings`), `.../novaembed` (with its
  segmented StartAsyncInvoke job) and `.../cohereembed` (Embed v3 and v4).
- Volcano Engine Ark and BytePlus ModelArk: `dialect/ark/images`,
  `.../tasks` (video tasks), `.../files`, `.../batches` (`Jobs`, `Actions`),
  `.../batchchat` (Chat Completions at Ark's batch path) and
  `.../multimodalembeddings`.
- Alibaba Model Studio (DashScope): `dialect/dashscope/textgeneration`,
  `.../multimodalgeneration` (also the synchronous image models, whose
  images come back as image parts), `.../videosynthesis`, and the
  asynchronous image APIs `.../imagegeneration`, `.../imagesynthesis`,
  `.../image2image` and `.../image2video`; speech `.../speechsynthesizer`
  (CosyVoice and Qwen-Audio-TTS) and `.../qwentts`; transcription
  `.../qwenasr`, `.../audioasr` (snapshots revised as recognition goes),
  `.../asrcompatible` (a sibling view of Chat Completions) and the jobs
  `.../filetranscription` and `.../filetrans` (with their result files);
  embeddings `.../textembedding` (with its asynchronous job) and
  `.../multimodalembedding`.
- MiniMax: `dialect/minimax/chat`, `.../image`, `.../imagecontext`,
  `.../video`, `.../videov2`, `.../videotemplate`, `.../files` (where a
  finished video or speech job's audio is fetched), `.../t2a`,
  `.../t2aasync` and `.../speechtotext`.
- Zhipu: `dialect/zhipu/chatasync`, `.../images`, `.../videos` (whose
  `WithCatalog(c)` reads what an `image_url` list is from a catalog's facts;
  the registered API has none and decodes the list's roles as unspecified),
  `.../tokenizer` and `.../speech`.
- DeepSeek: `dialect/deepseek/tts` and `.../asr` (provider services that
  take no model id).
- Kling: `dialect/kling/videos`, `.../images`, `.../v1images`
  (kling.images_generations, kling.omni_image, kling.multi_image2image).
- Moonshot: `dialect/moonshot/tokenizers`; xAI: `dialect/xai/images`,
  `.../videos`; new-api relays: `dialect/newapi/videos`.
- OpenRouter: `dialect/openrouter/images`, `.../videos`, `.../models`, and
  `dialect/openrouter` for gateways forwarding its answers (`Unstamp`,
  `IDs`).
- Google's OpenAI compatibility layer: `dialect/google/openaicompat`
  (`IncludeThoughts`, a request patch).
- fal's queue: `dialect/fal/images`, `.../videos`, `.../speech` and
  `.../transcriptions`, a job id
  being the request's path under `https://queue.fal.run` as fal's
  `response_url` gives it, polled at `.../status` and its outputs read with
  `NewResult`.

What the dialects do, whatever the publisher:

- With a catalog model (`dialect.WithModel`), a request is rendered for the
  model: its thinking control, tool type names, how a mode is selected, the
  beta headers the catalog says a feature needs, for the API version,
  region, account and site given by `WithAPIVersion`, `WithRegion`,
  `WithAccount`, `WithSite`. That is translation; the request itself is
  sent as it is (see "Checking a request against a model" below). Thinking
  settings go through one mapping driven by the registry's thinking
  controls, so every dialect writes the fields of the model's control,
  else of the dialect's own (registry `own_controls`), and reads them back.
  Decoding takes no model: a built-in tool's type is read from the
  registry's `tool_types`. `WithModel` may be given another dialect's view
  of the same target (a Bedrock offer viewed for
  bedrock.anthropic_messages): it is viewed for the API's own dialect first.
- `dialect.WithCapabilities(catalog.Capabilities{...})` layers
  caller-supplied capabilities over a catalog view (after the model's
  overlay capabilities, `Model.Overlay`), keyed by the catalog's
  constraint-target paths (`modalities.input.image`, `tools.server.web_search`,
  `tools.function`, `request_fields.temperature`,
  `structured_output.formats.json_schema`, `thinking.levels.high`,
  `modes.flex`, `model`, ...): false, the target lacks it; true, it has it
  although the catalog says otherwise. Paths naming one fact are one
  capability (`pdf.available` is `modalities.input.pdf`,
  `catalog.CanonicalCapability`): a set naming it both true and false is an
  error, and the caller's win over the overlay's whatever their spelling.
  `Check` reports what they say against
  a request as issues of `ScopeCaller` (`Source.Ref` `RefCaller`, "caller";
  an overlay's `RefOverlay`, "overlay"), apart from the catalog's facts; the
  view itself is not changed.
- Model listings (`dialect.Models`: `neutral.ModelsRequest` to
  `neutral.ModelList`) hold what the API says of a model (limits,
  modalities, lifecycle dates, defaults, prices per catalog meter, a video
  model's durations and sizes), not catalog facts; the rest stays in Extra,
  so a listing decodes and encodes back the same, and a gateway can write
  its own listing in OpenRouter's shape from neutral values.
- `API.ReadImages` reads a whole image response as it arrives, each inline
  image's bytes decoded from `b64_json` while they are read, so a response
  of tens of megabytes is never held whole (OpenAI-compatible images and
  `openrouter.images`). An image with bad base64 fails at that image, the
  ones before it already given. `ImageBody.Keys` tells whether a member
  name in the body has an escape or an object names a member twice (the
  base64 aside), for a caller that must not read the body again. A body
  that is not JSON by its grammar (a control character or a bad escape in a
  string included), or whose base64 is not, fails wrapping
  `dialect.ErrMalformedBody`; a failing reader's error is not wrapped so.
- `openrouter.images` maps `response_format` to `Deliver`, and an image
  given by `url` to `Media.URL` (the response's `expires_at` stays in
  Extra).
- `dialect.WithReasoningField` writes every reasoning part of a Chat
  Completions response or stream in one field (`reasoning_content`,
  `reasoning` or `reasoning_details`), whatever field it came in.
- `dialect.WithStreamUsage` asks a streamed Chat Completions request for
  usage (`stream_options.include_usage`); unset, it is asked when the catalog
  model's `request_fields` name `stream_options.include_usage` as taken, and
  never where they say either is refused.
- Heartbeats are a neutral event (`neutral.EventHeartbeat`): decoders read
  Anthropic's `ping`, server-sent-event comment lines and, in Responses
  streams, an empty delta naming an item the stream never announced (what
  relays send to keep a connection alive; an empty delta of an announced
  item is part of it, and a delta with text is content whatever it names);
  encoders write `ping` or a comment line, and nothing on an AWS event
  stream, which has no heartbeat. `Stream.Next` yields them like any event
  and `neutral.Accumulator` builds nothing of them; a passthrough marks them
  `Facts.Heartbeat`.
- `neutral.Usage.Raw` is the usage object as the upstream sent it, the bytes
  its counts were read from (Anthropic `usage`, Chat Completions `usage` with
  its details, Responses `response.usage`, Gemini `usageMetadata`, Bedrock
  Converse `usage`, an InvokeModel stream's invocation metrics where they
  give the counts), for a ledger to keep the upstream's own figures: set by
  decoders, not serialised, never written by encoders, nil where the counts
  are not one object. It shares the decoded bytes (the body, the event).
  Where a stream reports usage over several events it is the object of the
  event usage was last read from: Anthropic's `message_delta` usage (the
  final output count, which may leave out the input counts `message_start`
  gave and the decoded `Usage` holds), Gemini's last `usageMetadata`.
  `Stream.RawUsage` is the last one a decoded stream carried, and the
  `Accumulator`'s response keeps it in `Usage.Raw`.
  `API.DecodeUsage` reads such an object again on its own (see "Usage
  recorded apart from its answer" below).
- `API.ReadAudio` reads a whole speech answer as it arrives, its audio
  decoded from base64 or hex while read (`AudioBody`: an `io.Reader`,
  `Format` before the first byte, `Response` after the last);
  `API.ReadEmbeddings` reads an embedding answer one vector record at a
  time (`neutral.Vector`, borrowed until the next record); `API.ReadResultFile`
  reads the file a finished job links to (DashScope's transcription result,
  a batch's results) into the API's whole answer.
- A sibling dialect (registry `siblings_of`: `google.speech` of
  `google.generate_content`, `google.transcribe` of `google.interactions`,
  `dashscope.asr_compatible` of `openai.chat_completions`) is another view
  of its base's requests. `Inbound` reads with the API the caller mounted;
  `Inbound.Interpretations(siblings...)` reads the body under each sibling
  too and says whether the whole body fits it (`Representable`, with the
  members that keep it from fitting as issues). No view claims a body by
  one field, and several fitting is never an error: the caller chooses.
- A transcription stream written to a dialect that only appends text
  (OpenAI, MiniMax) never takes back text it wrote: by default
  (`HoldUntilStable`) text the upstream may still revise is held until the
  upstream declares it stable or the stream ends, segments are released in
  order once final, and what is held is capped (`WithMaxHeldBytes`,
  `WithMaxOpenSegments`); `WithTranscriptRevisions(Speculative)` writes as
  text grows and stops at the first revision, which is the loss
  `transcript_revised` the caller must allow when making the writer.
- Embedding requests larger than a model takes are split and their answers
  merged by `neutral.SplitEmbeddings` and `EmbeddingPlan.Merge` (indices
  mapped back, partial failures listed, each call's usage kept apart for
  pricing).
- `google.generate_content` streams are read in both framings Google
  documents: server-sent events (`alt=sse`) and one JSON array (no `alt`);
  `Inbound.Framing` says `json_array` for a stream request without
  `alt=sse`, and a descriptor resolved with `dialect.WithFraming` of it
  writes the array.

Decoding and encoding again in the same dialect loses nothing: a whole answer,
a stream written again, and a stream accumulated (`neutral.Accumulator`) and
written as a whole answer, every reported count (a reported 0 too) written
back; a stream accumulated into a whole answer loses only what the dialect
states in its stream alone (Bedrock's invocation metrics, a speech stream's
inline timings), which the encoder reports (`TestSameDialectRoundTrip` in
`dialect/crosstest` sweeps every dialect's samples). Data only one
API understands (signatures, encrypted reasoning, built-in tool results, file
ids) carries its origin; `Check` reports it, with the action that removes it,
when the request goes to another publisher's API, and a response writer
refuses to drop it unless the caller allows its code (`WithResponseLoss`).
A namespace tool (OpenAI Responses' `namespace`: function and custom tools
under one name, `neutral.Tool.Tools`) and the namespace a call or result
names (`ToolCall.Namespace`, `ToolResult.Namespace`) are the Responses API's
own. For every other dialect, a token count's chat request among them,
`Check` reports them the same way (`dialect.LossNamespace`,
`dialect.LossToolCallNamespace`): a namespace's first action flattens it in
its place, its tools becoming tools of their own and the group's name and
description lost (none where one of its tools has another tool's name: then
it is removed), composing with the dialect's own actions on other tools; and
a response or stream writer refuses to drop a call's namespace, at the
part's start or end, unless allowed (`TestNamespaceOtherDialects`,
`TestNamespaceFlattenEdges`).
A gateway that forwards a dialect as it is need not decode at all: `ReadRaw`
forwards it with a patch.

Benchmarks in `dialect/crosstest` (`go test -bench . -benchmem
./dialect/crosstest/`) cover raw copying, passthrough with and without a
patch, patched bodies, cross-dialect requests, responses and streams,
`Inbound` and its scan of a 20 MB request, `Meta`, `NewRequest`, `Check`,
`Check`+`Apply`+`NewRequest` and `AddUsage`; `TestBudgets` fails when
allocations, memory or time pass their budgets (a passthrough allocates at
most 5 times and once per 100 events, holds at most 16 KB, takes at most
0.35 of a decode's time, a patch adds at most 30%; a check of a request with
a 4 MB image allocates under 64 KB, and checking, applying and rendering
take at most 5% more than rendering; times are compared as ratios of paths
measured in turn, each the fastest of several runs).

### API stability

The public API, meant to be stable, is every exported identifier of these
packages: `catalog`, `catalog/embedded`, `schema`, `neutral`, `dialect`, the
dialect packages under `dialect/` (their API values and `Name` constants,
`dialect/all`), `patch`, `auth`, `pricing`, `upstream`, `openrouter` and
`fal`; the bundle's layout within a `format` (see "The catalog bundle");
and the generated TypeScript types in `types/`. They change only
deliberately, every use in the repository moving with them; no deprecated
form is kept beside its replacement.

Not part of it: every package under an `internal/` directory (Go refuses
imports of them from outside the module), `dialect/crosstest` and its
subpackages (tests and benchmarks), `cmd/catalog-export` (a program, used
by the repository's checks) and `tools/`. Their names and behaviour change
freely.

The module has no version tags yet, and none is promised here: depend on a
commit (Go's pseudo-versions do), and read the commit log for changes to
the public API. The catalog schemas themselves are still early (see
Status).

### Overlays

A gateway's own names and choices for catalog models live in an overlay,
beside the catalog and never in it (`schema/overlay.schema.json`;
`catalog.LoadOverlay(r)`, then `Catalog.WithOverlay(o)`, which returns a
new catalog and leaves the base unchanged and safe for concurrent use):

- `models`, by catalog model id: `aliases`, a `display_name`,
  `capabilities` (`catalog.Capabilities`: capability paths, true or false)
  and `options`, menus of the values the caller offers for a request option
  (`path`: `thinking.levels`, `thinking.modes`, `modes`,
  `parameters.<name>`, `request_fields.<field>`; `values`: each a string,
  number or bool with a `label`).
- `id_mappings`: globs mapped to catalog models, tried after every exact
  name; `endpoints`: id mappings added ahead of a catalog endpoint's own.
- `WithOverlay` checks the overlay against the catalog: a key that is no
  catalog model id, an alias that is a catalog id, alias or retired id or
  is given twice, an unknown capability or option path (a parameter the
  catalog does not state), a mapping to no model, a bad glob and an unknown
  provider, site or endpoint are errors.
- Overlay values stay marked: `Catalog.Resolve(name)` gives the model with
  `Origin` (`OriginCatalog`, `OriginOverlay`) and the overlay mapping that
  matched; `Model.Name()` the display name and its origin (`DisplayName`
  stays the catalog's); `IDMapping.Origin` marks an endpoint's overlay
  mappings; `Model.Overlay` is set on the model and its views (`For`, `At`,
  an offer's `Model`) and `Model.Options(path)` reads its menus. No fact is
  changed: the dialects layer the capabilities when they check or render a
  request, and `Check` reports them as `ScopeCaller` issues with
  `Source.Ref` "overlay".
- Lookup: a catalog id or alias is one map lookup as without an overlay; an
  overlay alias one more; mappings are tried only for names neither knows.

### Checking a request against a model

The library diagnoses, the caller decides, the library applies. Encoding is
faithful: `NewRequest` never removes, clamps or fills anything.

```go
snap := dialect.NewSnapshot(req)                  // once per request
checked, err := api.Check(snap, dialect.WithModel(m),
	dialect.WithCapabilities(learned))            // per routing candidate
// ... the caller's policy picks actions from checked.Encoding and
// checked.Compatibility ...
fixed, err := checked.Apply(actions...)           // a new request; snap's is untouched
httpReq, notes, err := api.NewRequest(ctx, fixed, dialect.WithModel(m),
	dialect.WithBaseURL(base))
```

- `Check` reads the request as it is and encodes nothing: a gateway runs it
  for every candidate over one snapshot, which it neither copies nor
  changes. Its issues come in two sets. `Encoding` holds the dialect's own
  rules (`ScopeDialect`): what its wire format has no place for
  (`Unrepresentable`: another API's fields or signatures, a part type it has
  no block for), what it requires and the request lacks (`Required`: the
  Messages API's `max_tokens`, tool call ids), what it cannot read
  (`Invalid`). `Compatibility` holds what the catalog's facts say:
  `Unsupported`, `OverLimit`, `Required`, `Invalid` (fields that exclude
  each other), `Restricted` (only some accounts; `Status` says whether the
  account given satisfies it, `StatusUnknown` where the catalog cannot
  tell; an account's access conditions, top-ups or approval, are reported
  so), `Undecided` (whether it holds is not known: a condition met at a
  boundary the sources leave open, a constraint of effect `unstated`, or a
  value the catalog keeps only because the schema needs one and an
  undecided conflict disputes: an offer id, a mode, the dialects, regions or
  sites relied on), `Differs` (the target takes the request but gives it
  another meaning: a field the request leaves out has another default there
  than in the context the request was written for,
  `dialect.WithSourceDefaults`; Notes `defaults_equivalent` and
  `defaults_unknown` say where the defaults agree or cannot be compared),
  each of `ScopeModel`, `ScopeEndpoint`
  (conditions on the API version, site, region) or `ScopeAccount`, and
  `ScopeCaller` for what `WithCapabilities` (`Source.Ref` "caller") or the
  model's overlay (`Source.Ref` "overlay") said. A fact the catalog does
  not state makes no issue: unknown is not unsupported.
- An `Issue` has a stable `Code` (policy keys on it, never on `Message`), a
  `Kind`, a `Scope`, the request `Path` it is about, the `Source` behind it
  (catalog model id, the fact's capability path such as
  `request_fields.temperature` or `modalities.input.image`, and the catalog
  source key) and its `Actions`: the alternative ways to resolve it, none
  where the library knows none. An `Action` has an `ID`, a `Key` (`remove`,
  `clamp`, `set_limit`, `as_text`, `pair_ids`, ...), an `Impact`
  (`removes_input`, `removes_history`, `removes_setting`,
  `changes_generation_control`, `removes_tool`, `changes_tool_identity`,
  `inserts_limit`, `changes_representation`, `removes_metadata`,
  `changes_output_format`: an audio format, sample rate, vector type or
  dimension of what comes back, `changes_output_count`: how many results
  come back, as splitting a fused embedding input into one per part), a
  `Reason`, and its `Edits` (`Path`, `Op` remove, set or insert (a new list
  element before the one the path names), `Before`, `After`),
  made together or not at all: giving tool calls ids rewrites every result
  that answers them in the same action. The Messages API (Claude on Bedrock
  too) holds call ids to `^[a-zA-Z0-9_-]+$` (`tool_call_id_invalid`, action
  `conform_ids`: ids another API made, with dots or colons, rewritten with
  `_` for each other character, the same everywhere, a clash numbered) and
  tool names to `^[a-zA-Z0-9_-]{1,128}$` (`tool_name_invalid`, no action: a
  new name would have to be mapped back in the answer). Representation changes are issues
  too, never a silent encoder choice: texts a field takes as one
  (`text_joined`, action `join`), a refusal sent as text (`as_text`), media
  a tool result cannot carry moved into a user message after the turn's
  results, each with its caption (`tool_result_media`, action
  `move_to_user`; Gemini models whose catalog facts say they read media in
  function responses take it natively, with no issue).
- `Checked.Apply(actions...)` makes exactly the actions given, on a copy,
  and never changes the snapshot. An action is bound to the check that
  offered it: one of another check (even of the same ID, on the same
  request) or of none is an error, and its edits are the check's whatever a
  copy says. IDs name actions for display and lookup (`Checked.Action(id)`).
  Every path is the snapshot's, so actions may be given in any order
  (removing `tools[2]` and renaming the original `tools[3]` both work;
  elements two actions insert at one place go in the report's order);
  edits that contradict each other (two values for one path, an edit inside
  what another removes) are errors, and the same action twice is made once.
  It adds nothing of its own: check the result again to see what remains.
  `dialect.FirstActions(issues)` lists the first action of each issue,
  leaving out those another one listed contradicts.
- `Notes` are not issues: they say how a request is translated where that
  is not plain (a level the model runs as another, a mode sent as fields, a
  feature turned on by a header). No issues means the request can be sent
  as it is, as far as the library knows.
- `NewRequest` applies the dialect's rules, the same checks `Check` reports
  as `Encoding`, and refuses a request with any with a `*dialect.IssueError`
  listing them; it never enforces the catalog's facts (a gateway may send
  what the catalog says the model does not take, knowingly). Its notes are
  the translation's.
- Writing back is the same: `EncodeResponse` and a `StreamWriter` refuse
  content their dialect cannot carry (a signature, a refusal, a usage count,
  another API's data) with a `*dialect.IssueError`, and write nothing of the
  event that carries it, unless the caller allowed its code when it made
  the writer (`dialect.WithResponseLoss("usage_field", "signature", ...)`);
  what was left out is listed (`EncodeResponse`'s issues, `Losses`). A count
  another dialect's upstream stated that no reader could read
  (`Usage.Unread`) is such a loss (`usage_unread`): the writer leaves the
  member out, never a 0 or another figure in its place, and writes no total
  made from counts it does not have; a count no report stated is never
  written as 0, and no count is ever written negative. A member the
  dialect's usage requires (its official schema lists it) that the usage
  does not state is a loss too (`usage_unstated`): left out (or null where
  the schema lets it be), never a 0. An upstream's own answer written back
  in its dialect never loses one: it states its members or carries them as
  they came. Encoders decide by `neutral.Usage.States`: a scalar count is
  stated where it is Reported, whatever it holds (`Reported` is the one
  record of what was stated: a usage a program makes sets it). What a
  dialect notes of a usage it read beyond its counts (a member the upstream
  left out, such as Chat Completions' details objects: no breakdown
  reported, which is not a breakdown of 0) is in `Usage.Marks`, its own
  bits (`chat.UsageNoPromptTokensDetails`, ...), read by its own encoder
  only. The
  gateway decides before it starts writing. A stream writer checks the parts
  so far as each part starts, takes its first text, or ends with more, so a
  loss across parts (a second text joined to the first) is refused before
  any of the part is written. What parts lose depends on their exact loss
  signatures (every value an encoder reads to decide, never their text) and
  is found once per signature, so a stream pays a lookup per check.

A gateway policy that drops optional settings the target does not take,
refuses a request that would lose input or tools, and fills a limit the
dialect requires from the catalog:

```go
checked, err := api.Check(snap, dialect.WithModel(m), dialect.WithCapabilities(learned))
if err != nil {
	return err
}
var chosen []dialect.Action
for _, is := range checked.Issues() {
	switch {
	case len(is.Actions) == 0:
		return fmt.Errorf("%s at %s: %s", is.Code, is.Path, is.Message)
	case is.Actions[0].Impact == dialect.ImpactRemovesSetting,
		is.Actions[0].Impact == dialect.ImpactRemovesMetadata,
		is.Kind == dialect.Required && is.Actions[0].Impact == dialect.ImpactInsertsLimit:
		chosen = append(chosen, is.Actions[0]) // max_tokens from the catalog's limit
	default:
		return fmt.Errorf("%s at %s would change what is asked", is.Code, is.Path)
	}
}
fixed, err := checked.Apply(chosen...)
```

## Checking

```
npm install
npm run check      # JSON Schema validation, tools/lint.py, tools/lint_test.py,
                   # stale types (types-check), then the bundle (bundle-check)
go test ./...
```

`npm run check` needs Go for its last step, which exports the bundle and
validates it against `schema/bundle.schema.json` and the committed
TypeScript types.

`livetest` is an opt-in suite against the real APIs: for every provider
site x endpoint x dialect of the catalog it sends the cheapest catalog
model there (by the catalog's prices): for chat, a plain and a streamed
request, a tool round trip and a thinking request where the catalog says
the model takes them; with `AW_LIVE_MEDIA=1`, the smallest image or video
the catalog states (video jobs polled to their end), speech of one short
sentence, the transcription of that same audio, and a two-input
embedding. It checks decoding, stop reasons, usage, complete streams and
that the catalog prices the usage, reports every mismatch with the raw
response, and prints a table of what passed, was skipped or failed. What
the catalog legitimately leaves unstated (a counting rule no page gives) is
a note, not a failure; a failure is a mismatch: the wire contradicting the
catalog, a count that cannot be read, an output that fails its checks.
`AW_LIVE_CAPTURE_DIR` saves the raw answers of the halves no codec reads
yet (OpenAI speech and Zhipu speech server-sent events) for their
codecs to be written from. Base URLs come
from the catalog; credentials only from the environment, and a target
without them is skipped naming the variable. `-update` writes redacted
samples to the gitignored `internal/livetest/samples/`.

```
AW_LIVE=1 AW_OPENAI_API_KEY=... go test ./internal/livetest -run . -v -timeout 2h
```

Variables (`<prefix>` is `AW_<PROVIDER>`, plus `_<SITE>` where a provider
has several sites; every endpoint also takes
`<prefix>_<ENDPOINT>_API_KEY` over the site's key and
`<prefix>_<ENDPOINT>_MODEL` over the site's `<prefix>_MODEL`, a model to
send instead of the cheapest where it is a candidate; the package doc says
what each is for): `AW_LIVE`, `AW_LIVE_MEDIA`, `AW_LIVE_IMAGE_URL`, `AW_LIVE_CAPTURE_DIR`,
`AW_ALIBABA_CN_API_KEY`, `AW_ALIBABA_CN_MODEL`, `AW_ALIBABA_CN_REGION`,
`AW_ALIBABA_CN_SCOPE`, `AW_ALIBABA_CN_WORKSPACE_ID`,
`AW_ALIBABA_INTL_API_KEY`, `AW_ALIBABA_INTL_MODEL`,
`AW_ALIBABA_INTL_REGION`, `AW_ALIBABA_INTL_SCOPE`,
`AW_ALIBABA_INTL_WORKSPACE_ID`, `AW_AMAZON_API_KEY`, `AW_AMAZON_MODEL`,
`AW_AMAZON_REGION`, `AW_AWS_ACCESS_KEY_ID`, `AW_AWS_SECRET_ACCESS_KEY`,
`AW_AWS_SESSION_TOKEN`, `AW_AWS_S3_OUTPUT_URI`, `AW_ANTHROPIC_API_KEY`,
`AW_ANTHROPIC_MODEL`, `AW_BYTEDANCE_ARK_API_KEY`,
`AW_BYTEDANCE_ARK_CODING_API_KEY`, `AW_BYTEDANCE_ARK_CODING_V3_API_KEY`,
`AW_BYTEDANCE_ARK_MODEL`, `AW_BYTEDANCE_ARK_REGION`,
`AW_BYTEDANCE_MODELARK_API_KEY`, `AW_BYTEDANCE_MODELARK_CODING_API_KEY`,
`AW_BYTEDANCE_MODELARK_CODING_V3_API_KEY`, `AW_BYTEDANCE_MODELARK_MODEL`,
`AW_BYTEDANCE_MODELARK_REGION`, `AW_BYTEDANCE_VOLCSPEECH_API_KEY`,
`AW_BYTEDANCE_VOLCSPEECH_MODEL`, `AW_DEEPSEEK_API_KEY`,
`AW_DEEPSEEK_MODEL`, `AW_FAL_API_KEY`, `AW_FAL_MODEL`,
`AW_GOOGLE_AGENT_PLATFORM_API_KEY`,
`AW_GOOGLE_AGENT_PLATFORM_MODEL`, `AW_GOOGLE_AGENT_PLATFORM_PROJECT`,
`AW_GOOGLE_AGENT_PLATFORM_REGION`, `AW_GOOGLE_API_API_KEY`, `AW_GOOGLE_API_MODEL`,
`AW_KUAISHOU_CN_API_KEY`, `AW_KUAISHOU_CN_MODEL`, `AW_KUAISHOU_INTL_API_KEY`,
`AW_KUAISHOU_INTL_MODEL`, `AW_MINIMAX_CN_API_KEY`, `AW_MINIMAX_CN_MODEL`, `AW_MINIMAX_INTL_API_KEY`,
`AW_MINIMAX_INTL_MODEL`, `AW_MOONSHOT_CN_API_KEY`, `AW_MOONSHOT_CN_MODEL`,
`AW_MOONSHOT_INTL_API_KEY`, `AW_MOONSHOT_INTL_MODEL`, `AW_OPENAI_API_KEY`,
`AW_OPENAI_MODEL`, `AW_OPENAI_REGION`, `AW_OPENROUTER_API_KEY`,
`AW_OPENROUTER_MODEL`, `AW_TWELVELABS_API_KEY`, `AW_TWELVELABS_MODEL`, `AW_XAI_API_KEY`, `AW_XAI_MODEL`, `AW_XAI_REGION`,
`AW_ZHIPU_CN_API_KEY`, `AW_ZHIPU_CN_ANTHROPIC_API_KEY`,
`AW_ZHIPU_CN_CODING_API_KEY`, `AW_ZHIPU_CN_MODEL`,
`AW_ZHIPU_CN_RESPONSES_API_KEY`, `AW_ZHIPU_INTL_API_KEY`,
`AW_ZHIPU_INTL_ANTHROPIC_API_KEY`, `AW_ZHIPU_INTL_CODING_API_KEY`,
`AW_ZHIPU_INTL_MODEL`, `AW_ZHIPU_INTL_RESPONSES_API_KEY`.

Every JSON file is in one canonical form, which lint checks and
`python3 tools/format.py` writes: 2-space indent, keys in the file's
order, a value on one line when it fits in 120 columns, arrays of scalars
and price table rows always on one line. Write the facts, then run the
formatter.

### Validating a catalog in Go

A program that builds a catalog at runtime, such as the embedded catalog
with a server's patch merged over it, or a bundle fetched from a gateway,
checks it with the option `catalog.WithValidation()`:

```go
c, err := catalog.Load(merged, catalog.WithValidation())   // a tree (fs.FS)
c, err := catalog.LoadBundle(b, catalog.WithValidation())  // a bundle
var ve *catalog.ValidationError
if errors.As(err, &ve) {
    for _, p := range ve.Problems { log.Print(p) }  // "<file>: <what is wrong>"
}
```

It checks what `tools/validate.mjs` and `tools/lint.py` check, with the
same messages, before `Load`'s own checks:

- every document against its JSON Schema (`schema/*.schema.json`,
  compiled in as package `schema`): unknown members, types, enums,
  patterns (as ECMAScript reads them), lengths, required members,
  conditionals, `date-time`. A document that does not fit its schema stops
  there: every schema problem is reported and the rules do not run.
- every rule lint states: names the registry declares (meters, condition
  attributes and their values, dialects, tools and tool types, account and
  request features, audio formats, embedding purposes), references
  between files (`variant_of`, `migration`, `fallback_credit`,
  `same_weights_as`, packs, plans, id mappings, services), sites, regions,
  scopes and endpoints, constraint targets, conflicting price rules,
  source tables, and the layout: a tree's file names, or a bundle's
  document order (path order).
- then `Load`'s own checks (two models answering one name, two offers of
  a platform answering one id, cache writes), the first of which is
  reported with the rule problems.

A bug in a check reports the document it was checking as an internal
error instead of crashing the program; `FuzzValidate` changes the
embedded catalog's names one at a time to look for such bugs.

Every case in `tools/testdata/lint`, which `tools/lint_test.py` runs
through the JavaScript and Python tools, also runs through the Go
validator (`TestValidateLintCases`); each rule of `lint.py` and each
schema keyword has a failing case. Not ported: the canonical file
formatting lint checks, which is the repository's convention for its
own files, not a fact (a bundle has no formatting at all). On the
embedded catalog validation adds about 35 ms to `Load` (18 cores; the
documents are parsed and checked in parallel).

A tree bundles to the same bytes and digest as the catalog it came from
when its files lie where `catalog.ModelPath(provider, id)` and
`catalog.OfferPath(platform, publisher, firstID)` put them
(`catalog.NoPublisher`, `_`, for an offer naming no model; file names are
`catalog.Slug(id)`: ASCII letters lower-cased, every other character
outside `a-z0-9._-` replaced by `-`) and each document keeps its members'
order and its values' spellings: the bundle lists models and offers in
path order and keeps every document's bytes but whitespace and `$schema`.

## Contributing

- Read the fact from the publisher's own page; add the page to the provider's
  `sources.json` (or update its `verified_at`) and cite it by `ref`.
- Write only what the page says. If it does not say, leave the field out.
- If pages disagree, add a `conflicts` entry.
- If something does not fit the schema, open an issue to extend the schema.

See [CONTRIBUTING.md](CONTRIBUTING.md) for how to check a change, and
[SECURITY.md](SECURITY.md) for reporting vulnerabilities.

## Using a dialect

The library translates bytes and headers; it never moves them. The caller
owns the `*http.Client` (timeouts, retries, proxies, logging), its routing
table and its `http.ResponseWriter` (when to write the header, when to
flush), and decides which headers other than a protocol's pass. Importing
`github.com/Bowl42/modelwire/dialect/all` registers every dialect of the
module; `dialect.Lookup[*dialect.Chat]("openai.chat_completions")` then
finds one by its catalog name, and `dialect.Names()` lists them. Options are
typed by where they apply (`RequestOption`, `CheckOption`, `ResponseOption`,
`ReadOption`, `InboundOption`), so a misplaced option does not compile; one
that applies in several places is of every kind it serves (`WithAccount` is
an `EncodeOption`, both a request and a check option; `WithModel` also a
response option). The examples below are runnable: `Example_outbound`,
`Example_inbound`, `Example_passthrough`, `Example_crossDialect`,
`ExampleAPI_Check` and `ExampleAPI_ReadImages` in `dialect`, `ExamplePatch_Body`
and `ExamplePatch_Request` in `patch`, `ExampleSigner` and `ExampleSigV4`
in `auth`, `ExamplePrepare` and `ExampleWithProfile` in `pricing`.

### Resolving an upstream

Package `upstream` turns a description of an upstream into what a caller
needs to send it requests, from the catalog and the dialects' own path
knowledge, so that a gateway keeps no table of base URLs, version segments,
auth or signing per dialect. It is pure: it sends nothing, holds no secret,
retries and routes nothing, and its result can be cached.

```go
u, err := upstream.Resolve(cat, upstream.CatalogTarget{
	Provider: "alibaba", Site: "intl", Region: "ap-southeast-1",
	Endpoint:  "workspace_openai_ap-southeast-1",       // where several serve a dialect, name one
	Variables: map[string]string{"workspace_id": ws},   // the endpoints' {variables}
	Dialects:  []string{"openai.chat_completions"},     // empty: every one served
	Headers:   http.Header{"X-Team": {"blue"}},          // the caller's own, kept apart
})
// err: an *upstream.Error per problem, joined (errors.Is: ErrMissingVariable, ErrAmbiguousTarget, ...)
d, _ := u.Dialect("openai.chat_completions")
d.BaseURL       // the endpoint's base URL, region and variables filled in
d.Auth          // the ways it authenticates: candidates, any one will do, in the publisher's order
d.Headers       // what the vendor requires (anthropic-version, an endpoint's anthropic-beta)
d.CallerHeaders // the caller's
d.Models        // where the models are listed: a models dialect and its base, a URL, none, or unknown
way := d.AuthOfKind("bearer")[0] // pick by kind, never by index
signer, err := d.Signer(way, upstream.Credential{Key: key}) // the auth package's signer
req, notes, err := chat.Completions.NewRequest(ctx, nreq, append(d.Options(), dialect.WithModel(m))...)
signer.Sign(req)

matches, err := upstream.Lookup(cat, "https://open.bigmodel.cn/api/coding/paas")
// [{Endpoint: coding, Kind: MatchUnversioned, Target: {zhipu cn, Endpoints: {openai.chat_completions: coding}}}, ...]:
// the catalog endpoints a URL belongs to, the best first; matches[0].Target resolves every dialect of the site,
// the matched endpoint's at it and the others where they are served

r, err := upstream.Resolve(cat, upstream.ManualTarget{
	BaseURL:  "https://relay.example.com",
	Mode:     upstream.BaseRoot,    // the relay's root: each dialect adds its documented base path
	Dialects: []string{"openai.chat_completions", "anthropic.messages", "google.generate_content"},
	Preset:   upstream.NativeAuth,  // each dialect's publisher's ways
	Auth:     map[string][]catalog.Auth{"anthropic.messages": {{Kind: "header", Name: "x-api-key"}}},
	RelayConventions: true,         // opt in: each face's models dialect at its base, marked as a convention
})
// openai.chat_completions at https://relay.example.com/v1 (Changes: added /v1), anthropic.messages and
// google.generate_content at https://relay.example.com (their paths carry their versions)
```

- **Targets.** A catalog target names a provider and, where the
  provider has several sites and more than one serves what the target
  names (its region, endpoints and dialects), the site (else
  `ErrAmbiguousTarget`, `ReasonSiteChoice`). Endpoints are chosen per
  dialect: `Endpoints` names one for a dialect (its keys are registry
  dialect names: a misspelt one is `ErrUnknownDialect`, never ignored),
  `Endpoint` the one for every dialect without an entry (an endpoint that
  serves one region needs no `Region`), and a dialect with neither goes to the site's
  endpoint serving it for the region, by the resolver's policy (not a
  catalog fact; the catalog states each endpoint's `purpose` only). An
  endpoint for beta features, a trial, a regional latency path, batch
  inference, another edition or Bedrock's mantle surface serves the account
  the same way otherwise, so it is used only where the target names it, by
  `Endpoints`, `Endpoint` or a Lookup hint. A plan's base (`purpose: plan`)
  bills apart, on a subscription's quota and often with the plan's own key:
  leaving it out silently would send a plan's key to the pay-as-you-go base
  (and picking it the reverse), so it stays a choice, and a target naming
  neither it nor the standard endpoint is ambiguous between them (Zhipu's
  `standard` and `coding`, Ark's `api` and `coding_v3`). Where several such
  endpoints serve the dialect (Alibaba's workspace and shared domains and
  its plans' bases), or only endpoints with another purpose
  do (DeepSeek's FIM completions at `beta`), it is `ErrAmbiguousTarget`
  (`ReasonEndpointChoice`) naming the dialect and listing its endpoint
  keys, with the entry to set (`Endpoints["openai.chat_completions"]`),
  never a silent pick. A target without `Dialects` on a site whose chat
  has a plan's base so fails for chat alone (one error per ambiguous
  dialect, none for a dialect with one endpoint); a dialect served only at
  a plan's base is left out of such a listing, and named, is
  `ErrDialectNotServed` naming that base until the target names it. A
  dialect the site does not serve is `ErrDialectNotServed`, naming the
  dialects of the same kind it does serve, so an images API at
  `images/generations` is not mistaken for OpenRouter's at `images`. A
  catalogued dialect the module has no codec for, or none registered, is
  `ErrUnknownDialect`.
- **Lookup.** `upstream.Lookup` finds the catalog endpoints an official URL
  belongs to, ranked: the base itself (`MatchExact`), the base without its
  version suffix as gateways store it (`MatchUnversioned`:
  `open.bigmodel.cn/api/coding/paas`, `api.openai.com`), a URL under the
  base (`MatchOperation`, longest base first), the start of a base
  (`MatchPrefix`: a host stored alone, longest matched first), the host
  alone (`MatchHost`). The scheme and host compare in any case, the path
  exactly; the region and variables are read from the URL, and those it
  does not give are `Missing` (a bare Agent Platform host misses
  `project`). A host an endpoint writes literally is that endpoint's: a
  template whose placeholder would capture one of its labels (Alibaba's
  `{workspace_id}` host against its `trial` and `token-plan` hosts) does not
  match it. Captures that contradict the endpoint (two regions, or one it
  does not serve) never make a host unofficial: the match stays, at
  `MatchHost` with its region unknown, and `Conflicts` says why. A match's `Target` names the provider and site, and the
  matched endpoint for its own dialects only (`Endpoints`): resolved for
  several dialects, each goes where it is served (OpenRouter's `/api`
  resolves its Anthropic face there and its OpenAI-shaped and media faces at
  `/api/v1`; DeepSeek's root resolves its Anthropic face at `/anthropic`). A
  manual target on a catalogued host is `ErrOfficialEndpoint` with the
  ranked matches, each showing how and how much of the URL matched (and,
  where the target's region differs from the host's, it says so).
- **Base URLs.** A catalog base is the endpoint's (`Endpoint.URL`, a
  `*catalog.PlaceholderError` naming every placeholder without a value),
  checked for doubling (`ErrDoubledSegment`). A manual base (`BaseURL`,
  read as `Mode` says, or a dialect's own in `Bases`, with its own URL and
  mode: one dialect may be read exactly or as a root while the others
  follow `Mode`) must be an absolute http or https URL without
  user information, query, fragment or placeholders; its escapes are kept as
  typed (`tenant%2Fblue` stays one segment, `%3F` never starts a query), and
  errors show it with credentials and query values redacted. It is read for
  each dialect with the paths its codec renders (`dialect.API.Paths`) and
  the dialect's documented base paths (its publisher's endpoints serving
  it, else the registry's `base_path`), as its mode says:
  - `BaseExact` keeps any valid mount path as typed, trailing slashes aside
    (`/team//blue/v1`, `/team/team/v1`, a Chat relay at `/v1/chat`) and
    checks no version.
  - Otherwise corrections are inferred: an empty segment inside the path,
    a segment the base repeats (`/v1/v1`), the URL of one of the dialect's
    operations at its end (`.../chat/completions`,
    `.../v1beta/models/gemini-x:generateContent`), and a run the base ends
    with and the paths start with (`/v1` before `v1/messages`,
    `dialect.DoubledSegment`). `BaseChecked`, the default, and `BaseRoot`
    make none of them (`ErrAmbiguousBase`, `ReasonCorrection`, the
    corrected and the typed base as candidates); `BaseCorrected` makes them
    and lists them in `Dialect.Changes`.
  - `BaseRoot` takes the base as the server's root and appends each
    dialect's documented base path, merged with what the root ends with
    (`/v1` for the OpenAI shape, `/api/v3` for Ark's, `/api/paas/v4` for
    Zhipu's, nothing for Gemini's or Anthropic's), listed in `Changes`: one
    root serves dialects of several versions. A dialect with no documented
    base path, several, or one holding account values is `ErrAmbiguousBase`
    (`ReasonNoDocumentedBase`, `ReasonSeveralBases`). `BaseRoot` is for a
    server's root, or a sub-path under which it mounts every dialect at its
    documented base path; a relay mounting a dialect at a path of its own
    (an OpenAI face at `/h3/v1`) gives that dialect's base in `Bases` with
    `BaseExact`. Give such a dialect
    its complete base in `Bases` (an Agent Platform base with the
    account's project and location).
  - Then the mount. The base is accepted where it ends with the
    full base path of some catalog endpoint serving the dialect, on any
    site, or its registry `base_path` (for the OpenAI shape `/x/v1`, a
    Zhipu-style `/api/paas/v4`, Ark's `/api/v3`, `/v1beta/openai`,
    `/compatible-mode/v1`, DeepSeek's `/beta`); where its last segment is
    the version segment that ends the dialect's own documented base path
    (OpenRouter's `/api/v1` ends with `v1`, so a relay that drops `/api`
    serves its image and video shapes at `/v1` or `/h3/v1`; Zhipu's
    `/api/paas/v4` with `v4`); or, for a dialect its publisher documents at
    a server's root (Gemini's and Anthropic's paths carry the version),
    where it carries no version segment, before a catalog mount or anywhere
    (`/v1/anthropic` is refused: it would send `/v1/anthropic/v1/messages`).
    Any other version-like ending is no mount (`/foo/v4` and `/api/v4` for
    the OpenAI shape, whose documented base ends with `v1`). A base not
    mounted so is `ReasonVersionMissing` (no version segment: `/openai`,
    or a bare relay host for the OpenAI shape: a catalog endpoint at a
    server's root, as DeepSeek's, is a fact about that host, and a manual
    target is never on a catalogued host) or
    `ReasonVersionConflict` (another version: Ark's at `/v1`,
    `/v1beta/openai` for Gemini). The error suggests no URL: a documented
    mount grafted onto the caller's prefix is a guess the resolver cannot
    vouch for (a self-hosted service at `/h3` serves no `/h3/api/v1`), so it
    lists the dialect's documented mounts (`Error.Mounts`, a server's root
    as `/`) and points at `BaseExact`. A version is never swapped.
  - The URL of another same-kind dialect's operation at the end is
    `ErrDialectNotServed`.
- **Auth.** A catalog target's ways are the site's for the endpoint
  (`Site.AuthFor`; an endpoint's own auth replaces the site's where the
  pages limit a way to it: `x-api-key` on the Anthropic-shaped endpoints of
  DeepSeek, Alibaba, MiniMax and OpenRouter only; a way limited to some
  dialects is left out of the others: Gemini's `?key=`): Bedrock's SigV4 and its
  API key as a bearer token, Ark's API key and its deployment-ids-only bearer
  token (`DeploymentIDsOnly`: a temporary key from access-key signing, with
  which the model field takes only endpoint ids). A manual target's are its
  own per dialect, else its preset's: `NativeAuth` lists the publisher's
  ways in the order its pages give them (Anthropic Messages:
  `Authorization: Bearer`, then `x-api-key`). That order is a fact of the
  publisher and no recommendation for a relay: pick by kind
  (`Dialect.AuthOfKind`), never by index, and give a relay that takes only
  `x-api-key` its own entry. A server that takes no credentials (a catalog
  site whose pages say so, a manual target given so) has `none` alone; its
  signer, built with no credential, sends nothing. `Auth` is never empty.
  `Dialect.Signer` (and `upstream.NewSigner` for any catalog auth) builds
  the `auth` package's signer with the secret given then: bearer, header
  with its scheme and separator, `header_pair`, `jwt_hs256`, query,
  `aws_sigv4` for its service in the target's region, `volc_signature` for
  its service and region. A way the target does not accept is
  `ErrAuthNotAccepted`, a credential that does not fit the kind
  `ErrCredentialMismatch`. The signer is the `auth` value itself: signing
  costs what it costs.
- **Headers.** `Headers` are the dialect's protocol headers
  (`dialect.API.RequestHeaders`, which `NewRequest` writes itself) and the
  endpoint's `required_headers`; `CallerHeaders` the target's own;
  `Options` adds the catalog's and the caller's to a request.
- **Models.** `Models` says how to list the target's models: by a models
  dialect (the one the target is, or its endpoint serves, or the endpoint's
  `model_list` names, with the base and auth of the endpoint serving it),
  at a URL with its own auth (Bedrock's control plane), none, or unknown;
  `VerifiesCredentials` says whether the provider's pages say a catalog
  listing requires a valid credential (so a successful list proves it
  works) or is public, nil where they do not say.
  A manual target lists them by the models dialect it opens. With
  `RelayConventions` (opt-in, never the default) it lists each dialect's
  models with its publisher's models dialect at the dialect's base
  (`anthropic.models` for an Anthropic-only relay, `google.models` for a
  Gemini-only one, `openai.models` for the OpenAI shape), and those of a
  dialect whose publisher defines none by `openai.models` beside the
  target's first OpenAI-shaped dialect: `ModelsByConvention`, with the
  convention named, not a fact of the server.
- Errors are `*upstream.Error`, one per problem, joined: `ErrInvalidTarget`,
  `ErrAmbiguousTarget`, `ErrOfficialEndpoint`, `ErrUnknownDialect`,
  `ErrDialectNotServed`, `ErrRegionNotServed`, `ErrMissingVariable`,
  `ErrNoAuth`, `ErrInvalidAuth`, `ErrAuthNotAccepted`,
  `ErrCredentialMismatch`, `ErrInvalidBase`, `ErrDoubledSegment`,
  `ErrAmbiguousBase`, with a typed `Reason` for the ambiguities, where they
  were found and the candidates that would do.

### Calling an upstream

```go
d, err := u.Dialect("openai.chat_completions") // u: upstream.Resolve's
req, notes, err := chat.Completions.NewRequest(ctx, nreq, append(d.Options(), dialect.WithModel(m))...)
// err is a *dialect.IssueError when the dialect cannot carry the request as it
// is (Check reports the same issues, with the actions that resolve them);
// notes say how it was translated
signer.Sign(req) // d.Signer(d.AuthOfKind("bearer")[0], upstream.Credential{Key: key}), built once
resp, err := httpClient.Do(req)
meta := chat.Completions.Meta(resp.Header) // request id, Retry-After, documented rate limits
out, err := chat.Completions.ReadResponse(resp) // an error status is a *neutral.Error, Meta filled

s := chat.Completions.ReadStream(resp, dialect.ForRequest(req)) // a request whose Stream is set
defer s.Close()
for s.Next() {
	use(s.Event()) // s.Raw() is the wire event it came from
}
err = s.Err() // nil at the dialect's terminal event; wraps dialect.ErrTruncated when cut
ledger(out.Usage.Raw, s.RawUsage()) // the upstream's own usage objects, as they came
```

The base URL is the one the publisher documents for the dialect, the one
its official SDK takes as `base_url`, path included: a catalog endpoint's
`base_url` (`https://api.openai.com/v1`, `https://api.deepseek.com/beta`,
`https://api.anthropic.com`, `https://generativelanguage.googleapis.com`).
A dialect's paths are relative to it and never repeat a segment it carries
(`chat/completions` for the OpenAI dialects, `v1/messages` for Anthropic's,
`v1beta/models/...` for Gemini's); `dialect.JoinURL` joins the two with
exactly one slash. `upstream.Resolve` gives the base URL (and the other
options) for a catalog endpoint or a relay, and refuses one that would
double a segment of the dialect's paths (`dialect.DoubledSegment`); tests
resolve every catalog endpoint, and pin the full URLs of those whose base
is not the API's root. Whether a request streams is its own `Stream`
field; there is no option for it. The request's body is the encoder's
segments, not copied: `Body` and `GetBody` are readers of them, and
`ContentLength` is set. A file the request carries (a `Media`'s bytes) is
not copied either: it goes into a multipart body as it is, and into a JSON
body as base64 encoded while the body is read, so the request aliases it
until the exchange is over, replays through `GetBody` included. A decoded
caller's request aliases the caller's body the same way (a multipart
file's `Data` is a slice of it). Jobs are polled with `NewPoll` and `ReadResponse`, their outputs read
with `NewResult` where a poll answers only the state (fal's queue),
cancelled with `NewCancel` and `ReadCancelled`, listed with `NewList` and
`ReadJobs`, and downloaded with `NewContent` where the API serves them.
`DecodeJobStart` reads of the answer starting a job only its id and status
(`openrouter.videos`, `ark.tasks`), so that a member the start does not
need keeps nothing from the id; an OpenRouter video poll whose `usage` is
not one gives the job without usage, the block kept in Extra.
Nothing retries and nothing hides an error: an error status is a
`*neutral.Error` with the status, the response's `Meta` and `Raw`, the
body as it came whatever its media type (JSON, plain text, an HTML error
page), not copied. A body over `WithMaxBody`, or whose read fails, keeps
its head (as many bytes as the bound, or as were read) with
`RawTruncated` set and `Cause` saying why. A stream's error event has the
event's data as its error's `Raw` (a copy, the reader's buffers being
reused), decoded (`ReadStream`) and forwarded (`Facts.Error`) alike, and
an error a 2xx answer reports (a status member naming a failure) the
answer's body.

An error's `Reason` classifies it finer than its `Kind`: `moderation`,
`context_length`, `unsupported_tool`, `invalid_messages`, `media_fetch`,
`unsupported_input` (a modality or media type the model or endpoint does
not take), `insufficient_balance`, `quota_exhausted`, `model_unavailable`
(a model the caller is not served there: a relay with no channel for it).
It is set from a structured code, type or member the dialect's docs (or a
relay's source) list for the case. Message
text is read only where the publisher documents a case by its message alone,
with no code, type or member of its own; these are every such exception:

- Anthropic Messages (and Claude on Bedrock's InvokeModel): an
  `invalid_request_error` whose message starts with `prompt is too long` is
  `context_length`, one saying `'<model>' does not support tool types:
  <type>` is `unsupported_tool` with `Tool` the type.
- Amazon Bedrock (every Runtime API): a `ValidationException` whose message
  starts with `This request has been blocked by our content filters.`, and
  an async invocation that failed with `The generated video has been blocked
  by our content filters.`, are `moderation` (the Amazon Nova user guide's
  messages for its content filters).
- MiniMax's newer endpoints: the MiniMax error code they end the message
  with, in parentheses, is read as the code.
- Volcano Engine speech: code 45000000 with `quota exceeded` in its message
  is a rate limit (its kind, not a reason), as the page describes the code.

A case a publisher documents neither way is left unclassified: Gemini's and
Bedrock's input over the context window and unsupported input or parameter
(a plain 400 `INVALID_ARGUMENT` or `ValidationException`, their messages
undocumented) have no `Reason`. A failed job's, image's or video's error
reads the same. `RateLimitSource` says whose limit a rate-limit error is,
`account` (the caller's own account, key or endpoint) or `upstream` (a
shared pool, or the provider a router forwarded to), only where the
dialect's codes say which: a Gemini 429 is `account` where its details carry
a `google.rpc.QuotaFailure` or an `ErrorInfo` reason `RATE_LIMIT_EXCEEDED`
or `RESOURCE_QUOTA_EXCEEDED` in the googleapis.com domain (the latter also
`quota_exhausted`), and has no
source without them; a Bedrock `ThrottlingException` is `account`, and
`ServiceUnavailableException` and `ModelNotReadyException` are `overloaded`,
not rate limits. What else the error said (OpenRouter's `metadata` with
`provider_name`, ...) stays in its `Extra`.

The OpenAI-shaped error body (`{"error": {"message", "type", "param",
"code"}}`) is read with the codes of everyone documented to write it,
whichever dialect reads it: OpenAI's (the
billing type `insufficient_quota` is `payment`, its `error.code` naming the
cause; `cyber_policy` is `moderation`; Codex's 429 `usage_limit_reached` is
`quota_exhausted`, its `resets_at` the retry delay), Azure OpenAI's
(`content_filter`), OpenRouter's metadata, Ark's codes (on its chat and
responses APIs too, served under the OpenAI dialects), and those of the
relays new-api and one-api, read from their sources:
`insufficient_user_quota` and `pre_consume_token_quota_failed` are
`insufficient_balance`, `sensitive_words_detected` and `prompt_blocked`
`moderation`, `model_not_found` `model_unavailable`. Where such a relay
marks an error as its upstream's failure (code `bad_response_status_code`,
type `upstream_error`), the error is `Relayed`: its status and words are
the upstream's, a rate limit is `upstream` (where the body names no
source of its own), and the key or account it speaks of is the relay's,
not the caller's.

Content filtering inside a successful answer is a stop, not an error: the
answer is billed and carries its usage, and is forwarded as it came. A
Gemini prompt blocked by its filters (`promptFeedback.blockReason`, no
candidates) and a candidate stopped by one (`finishReason` `SAFETY`,
`RECITATION`, `LANGUAGE`, `BLOCKLIST`, `PROHIBITED_CONTENT`, `SPII`, the
image ones but `NO_IMAGE`, `ESCALATION`, `PUP_LIMITED_DISABLED`) end the
response with `StopReason` `content_filter` and the wire value as
`StopDetail`, in a decoded body or stream alike; on the raw paths the chunk
ends the stream (`Facts.Complete`) with no `Facts.Error`. Bedrock Converse's
`guardrail_intervened` and `content_filtered`, and Interactions' blocked
status, read the same way. Where a publisher answers a blocked request with
an error status instead, it is an error with `Reason` `moderation`.

`Meta` holds what the headers say about the call: `RequestID` (the
dialect's request id header), `RetryAfter` (Retry-After in seconds or as a
date, and any retry header the publisher documents) and `RateLimits` (only
the headers the publisher documents, each with its name, limit, remaining
and reset); it allocates nothing when no rate-limit header is present.

### Serving a caller

```go
in, err := anthropic.Messages.Inbound(r, dialect.WithMaxBody(64<<20))
if err != nil { // a *dialect.InboundError: 404, 405, 400, 413
	status, body := anthropic.Messages.EncodeError(w.Header(), dialect.ErrorOf(err))
	w.WriteHeader(status)
	w.Write(body)
	return
}
// in.Op(), in.Model(), in.Stream(), in.Path(), in.Body(): no decoding; r is never changed
creds := in.Credentials()      // every credential the request carries, where it came
cred, ok := in.Credential()    // the default pick (WithAuth sets the order)
in.StripCredentials(outHeader) // none of them in what is sent on
cands := in.SessionCandidates() // every session id: where, conversation or cache affinity, unbounded
sess, ok := in.Session()        // the default profile's pick
req, err := in.Decode()         // only to cross dialects or inspect the content

// the stream is resolved once, before any header: the headers and the writer follow the same descriptor
d, err := anthropic.Messages.DescribeStream(req, nil, dialect.WithFraming(in.Framing()))
anthropic.Messages.ResponseHeader(w.Header(), d)
anthropic.Messages.WriteMeta(w.Header(), neutral.Meta{RequestID: id})
w.WriteHeader(http.StatusOK)
sw := anthropic.Messages.NewStreamWriter(w, d)
for s.Next() { // s: the upstream's stream, in any dialect
	sw.Write(s.Event())
	if !s.Ready() { // the next event is not at hand: Next may wait for the network
		http.NewResponseController(w).Flush()
	}
}
sw.Close()
http.NewResponseController(w).Flush()
```

`Inbound` matches the request's path by its suffix against the paths the
dialect serves (`API.Routes` lists them), so the dialect may be mounted
anywhere. It reads the body once, sized by Content-Length (or takes bytes
the caller already holds, `dialect.WithBody`, for a body it admitted or
spilled), and scans its top level once for the model and stream flag (a body
naming either twice is refused, as upstream decoders would read it
otherwise). Where the dialect carries them elsewhere, `Inbound` reads them
there: a multipart form's fields (OpenAI's `/audio/transcriptions`,
`/audio/translations`, `/images/edits` and the other multipart endpoints,
scanned in place, the file parts not copied) and the path (Gemini's
`models/{model}:generateContent` and `:streamGenerateContent`, whose
`Model` and `Stream` come from the path; `Framing` says `json_array` for a
stream asked for without `alt=sse`). A body the caller keeps outside memory (spilled to a file) is
given as an `io.ReaderAt` and its size, `dialect.WithBodyAt(src, size)`:
it is never read whole to route or forward it. Its top level is scanned
through one pooled 64 KB window, every value skipped as it streams by, for
the model, the stream flag and the session members; `in.BodyAt()` gives
the source back for `patch.Patch.RequestAt`, and only `Decode`,
`Interpretations` and `ListQuery`, which need the whole request, read it
whole when called. The dialects whose routing facts are top-level JSON
members take it (Anthropic Messages, Chat Completions and the APIs built
on it, Responses, and the JSON media and embedding APIs that name the model
in the body); another fails with an error wrapping `errors.ErrUnsupported`
(a multipart upload, a model in the path). It never changes the caller's request: `in.Request()` is the
request as it came, so a signature over its headers can still be verified.

Credentials are discovered, selected and removed apart. `Credentials` lists
every credential the request carries (an `Authorization` value by its
scheme: bearer, also without its scheme word, `Key`, the access key and
scope of a SigV4 or Volcano Engine signature; the `x-api-key` and
`x-goog-api-key` headers; the `key` and `access_token` query parameters;
the headers and parameters `WithAuth` names), each with where it came.
`Credential` picks one: the first of the ways `WithAuth` lists, in its order
(`dialect.Auths(catalog, dialect)` lists the catalog's ways), or by a
default order that is a convenience, not a protocol fact (signatures first,
then `Authorization` `Key`, bearer, `x-api-key`, `x-goog-api-key`, the query
parameters). `StripCredentials` deletes from a header set the gateway sends
on every header a credential may come in (`Authorization`, `x-api-key`,
`x-goog-api-key`, those `WithAuth` names, and the session tokens beside a
signature, `X-Amz-Security-Token` and `X-Security-Token`, whatever `WithAuth`
selects), whatever it holds and whether or not it parses;
`Path` leaves every parameter a credential may come in out of the query.
Schemes are read after a space or a tab. Values are never checked.

`SessionCandidates` lists every session id the request carries, unfiltered
and unbounded, each with its place (a body path or a header name) and its
kind: a conversation id (Claude Code's `metadata.user_id` and
`X-Claude-Code-Session-Id`, Codex's `Session_id` and `Conversation_id`,
`X-Session-Id` and OpenRouter's `session_id`, xAI's `X-Grok-Conv-Id`) or a
cache-affinity key (`prompt_cache_key`, whose granularity is the client's).
These are client conventions observed on the wire, cited where a publisher
documents one. `Session` is a default profile: the first candidate, in that
order, that is not blank and at most 256 bytes; a gateway with its own
precedence or bound picks from the candidates. Nothing is synthesized: no id
is hashed from a key or an address. `Betas` lists the protocol's beta
header. `EncodeResponse`, `EncodeCancelled` and `EncodeJobs` render whole
answers; `NewStreamWriter` writes a stream (server-sent events with the
dialect's event names and terminator, AWS event-stream frames for Bedrock's
streams); both refuse what the dialect has no place for unless the caller
allowed it (`WithResponseLoss`), and list what they left out. Encoders read
no clock and make up no ids: the same response always encodes to the same
bytes, and where a dialect's answer says when it was made (Chat
Completions' `created`) and the response carries no time of its own, the
gateway passes its clock's (`dialect.WithCreated(time.Now())`), else the
field is left out. Pass
the incoming request's context to the upstream call: a caller who goes away
then cancels it. `ErrorOf` reads any error as a `*neutral.Error` to answer
with; an upstream's error comes back as the upstream wrote it, not
sanitised: what a caller may see of it is the gateway's policy. A refusal
(`*IssueError`: a request the target cannot carry, a stream
`DescribeStream` refuses) is by default an invalid request, 400 in the
dialect's error shape, naming each issue's code and path, with the
`*IssueError` as its `Cause`; a refusal after a stream's headers are
written ends the stream through the writer instead.

A stream's headers and bytes always agree: `DescribeStream` resolves a
`StreamDescriptor` (the framing the caller asked for and the one written,
the Content-Type, and for audio the format and where it came from) before
any header is written, and the same descriptor goes to `ResponseHeader` and
`NewStreamWriter`. Chat and image streams depend on the request alone
(`DescribeStream(req, nil)`). Where the bytes depend on what the upstream
sends (raw audio), `Stream.Start` reads ahead to the upstream's start event
(heartbeats before it are kept for `Next`; an error or the end of input
before it is returned) without consuming anything, and `DescribeStream`
takes it: the observed format says what the bytes are, a caller's format it
contradicts is refused (`output_format_mismatch`), and raw output whose
media type no registered type names is refused (`output_format_unknown`)
unless the caller names one (`WithContentType`). `ReadStream` and `ReadRaw`
take the request the stream answers (`dialect.ForRequest`), whose framing
and asked format decoders read where the stream states neither.

### Forwarding in the same dialect

A gateway serving a dialect from an upstream of the same dialect forwards
the request and the answer as they are, changing only what a patch says:

```go
p := patch.New(
	patch.Model("model-x"),                        // the model as the gateway names it
	patch.ID(openrouter.IDs{Prefix: "chatcmpl-"}), // ids that do not name the relay
	openrouter.Unstamp(),                          // no provider stamp
	patch.MirrorReasoning(),                       // reasoning in every member clients read
)
body, err := patch.New(patch.Model("upstream-id")).Request(chat.Completions, in.Request().Header.Get("Content-Type"), in.Body())
ureq, _ := http.NewRequestWithContext(ctx, "POST", dialect.JoinURL(base, in.Path()), nil)
body.SetBody(ureq) // spliced: the caller's bytes where nothing changed
// a body given by dialect.WithBodyAt: src, size, _ := in.BodyAt();
// body, err := p.RequestAt(chat.Completions, contentType, src, size)
auth.Bearer(key).Sign(ureq)
resp, err := httpClient.Do(ureq)

raw := chat.Completions.ReadRaw(resp, dialect.WithPatch(p))
defer raw.Close()
rw := chat.Completions.NewRawWriter(w)
for raw.Next() {
	f := raw.Facts() // observed on the event's bytes as they came, before the patch
	if f.Error != nil {
		// the upstream's error, as it wrote it (Kind; Reason, RateLimitSource where documented):
		// the gateway decides what the caller sees
		break
	}
	// f.Model: the model the upstream named; f.Heartbeat, Content, Visible, Answer, Usage, Terminal, TextSpans()
	if f.FinalUsage {
		raw.AddUsage(patch.Member{Name: "charge", Value: charge(raw.Usage())})
	}
	rw.Write(raw.Event())
	if !raw.Ready() { // nothing more at hand: the next Next may wait for the network
		http.NewResponseController(w).Flush()
	}
}
http.NewResponseController(w).Flush()
err = raw.Err() // nil, ErrTruncated, or the *neutral.Error of an error event
```

Each wire event is scanned once without unmarshalling, its facts taken from
its bytes as they came, and then patched in one copy; its `Frame` is the
exact bytes to write. A patch changes what is written, never what was
observed: a renamed model leaves `Facts.Model` the upstream's, a deleted
usage member leaves `Usage` as reported. `Facts.Error` is the error an
event reports, read by the dialect's own error reading (a content rejection
has `Reason` moderation where the dialect documents it); the stream reads on
past it while the upstream sends more, and `Err` reports it at the end.
`RawStream.Original()` is the current event as the reader framed it from
the upstream's bytes, before the patch and `AddUsage` changed it, while
`Event()` is the event to write: a server-sent event's name, data and frame
(blank lines between events are no event's), an AWS event-stream message's
decoded payload and the message, a JSON array's element (no frame). A
gateway that bounds an opening by its events' size, drops duplicates or
estimates tokens where no usage is stated decides on the original, so no
patch changes what it decides, and pays no second scan for it
(`TestOriginal`).
`Facts.ReasoningStart` marks the start of a reasoning block with or
without text (Anthropic's thinking and redacted thinking, a Responses
reasoning item, an Interactions thought step); `RawResponse.Reasoning` tells
the same of a whole body, by a narrow scan when asked. `API.ReportsModel` says
whether the dialect names the model at all, so that a nil `Facts.Model`
means "not in this event" only where it is true.
`Facts.Visible` marks an event carrying what a client sees as output: answer
or reasoning text holding a character other than white space, control and
format characters (`"\u200b"`, a BOM or `" \n"` alone is not seen), the
start of a reasoning block that carries reasoning itself (redacted or
encrypted reasoning with data, or text seen), a tool call (its name, or
argument text seen), a whole part (media, a server tool's call or result), a
speech stream's audio; a role-only or `message_start` opening, an empty text
or reasoning block (a thinking block, a Responses reasoning item, an
Interactions thought step with no text or encrypted content: it is seen from
its first delta whose text is), a signature, a citation or a heartbeat is not
visible, so a stream that opens a reasoning block and then only pings has
shown nothing yet and can still fail over. It is decided on the escaped bytes
in the same scan, the first byte enough for nearly all text, never decoding
it; an event taken for the shape of one before it is decided again on its
own text, so white space after a visible delta is not visible.
`Facts.ToolCall` marks the start of a tool call the caller is to run (its
name; not a server tool's), and `Facts.NameOnly` an event visible by that
name alone, its arguments not begun: a client that times the first content
takes the first arguments, while one that asks whether anything was shown
takes the name (`TestToolCallNameOnly`).
With `dialect.WithEOFTail()`, a server-sent events stream whose body ends
cleanly inside its last line (`data: [DONE]` or a usage chunk with no line
end after it) has that line read as the end of its event, scanned as any
other; without it such an event is not one. A failed read, or a body the
caller stops reading, never gives such an event.

With `dialect.WithKeyFacts()`, `Facts.Escaped` says the event's data as it
came has an escape (a backslash, which JSON has only in strings), and where
it has none `Facts.UsageKey` that a member at any depth is named `usage`
(`Facts.KeysKnown`: both were read; not for a comment, a malformed event, raw
media or a skeleton): a caller that leaves an event with neither as it is
asks for them instead of searching each event itself, and an event of a
shape remembered is read in its holes only.
`Facts.Stop` says why the answer stopped, on the event that says so, read as
the decoder reads it (`StopMaxTokens`, `StopContentFilter`, ...), and
`Facts.StopDetail` is the dialect's own word as written (a finish reason, a
Responses status or incomplete reason, a Gemini blockReason). It is the
answer's (the first choice or candidate), and where a dialect tells a stop
for tool results by the answer's calls (Gemini's `STOP` after a
`functionCall`) it is `StopToolCall`. The last stop a stream's events give is
its decoding's on every sample of every dialect (`TestStopFacts`): a stream
that ends at its limit is so told apart from one cut before its end.
`Facts.Answer` marks the first content of the answer (not reasoning);
`Facts.Text` spans the escaped text of text, reasoning and tool-argument
deltas for estimating tokens, the first four inline and any more in
`MoreText` (`TextSpans` gives them all). `FinalUsage` marks the event
carrying the stream's definitive usage; `AddUsage` splices members into that
event's usage object in place; `Usage` is the stream's usage so far (each
report combined with those before it as the dialect states, as the decoded
stream's last usage event holds it: a report restating the whole replaces
the one before, Anthropic's `message_delta` is merged into
`message_start`'s, a count unread before and read again no longer
unread), and
`UsageStatus` says whether it is reported, partial, unreadable or
unavailable. A stream that ends cleanly (its terminal event, or the end of
input once its answer finished) takes the last usage it carried as final
where its dialect sends it on an event that cannot say so itself: Chat
Completions' last usage may come on a chunk whose choice is still open,
then `[DONE]` (`TestLastUsageOnOpenChoice`). A stream that reports an
error after such a usage did not end cleanly, and its usage is partial
(`TestLastUsageBeforeError`).

Gemini's final usage is the `usageMetadata` of the chunk that finishes
the stream: a candidate's `finishReason`, or a prompt blocked
(`promptFeedback.blockReason`), which counts as complete. Where that chunk
carries none, it is the first chunk of usage alone (no candidates, or an
empty list) after it. A chunk of usage alone before the finish is the
usage so far, never final. One after the final usage restates it and is
final only at a clean end. It is no `FinalUsage` event, so a gateway that
adds its charge on the final event settles with `Usage()` once the stream
has ended (`TestStreamFinalUsage`).

Gemini states `usageMetadata` on every chunk. The usage on chunks with
candidates before the finish is not read: reading it would cost every
chunk a decode and its shape's replay. `Ready`
is true when the next event is already buffered whole (or the stream has
ended): drain while it is, flush when it is not; `Buffered` counts the bytes
read and not consumed. An event of the shape of one before it (a text delta
like the last but for its text, numbers and an obfuscation padding) is not
scanned or walked again: it takes that one's facts and patched bytes. The
reader starts with a 1 KB buffer and doubles it to fit the largest event
(`dialect.WithMaxEvent`, 16 MB by default; past it the stream ends with an
error wrapping `dialect.ErrEventTooLarge`; large events below). Its buffers are lent, by
`dialect.WithBufferPool(pool)` (`Get(n)`, `Put(b)`; a pool by size class
serves) or else by the library's own pool (by size class, 1 KB to 64 KB),
and held only while they hold bytes not consumed or the current event: a
read with nothing buffered, the one that waits for the upstream, gives the
buffer back first and reads into a 128-byte probe of the reader's, and a
buffer is lent again for what it returns; a buffer outgrown by a larger
event goes back once its bytes are copied, and everything goes back at the
end of input, at an error, at the dialect's terminal event or at `Close`
(with L the largest event, the live peak stays under 4L + 16 KB, and at
most 16 KB stays live after the stream). No buffer is read again once given
back, and no reader reads again to see whether more follows what a read
gave it while it holds a complete event: bytes an upstream sent are
forwarded however it paces them. A raw byte stream (raw audio) is one
event per read, returned as soon as the read returns, and what it reads
into follows the stream's pace: while it is idle (the read before returned
less than it had room for, or waited over a millisecond) the reader's
128-byte probe, nothing lent; while it flows (the read before filled its
room without waiting) a buffer lent for the read, of 4 KB and then the
event bound (32 KB by default), so that a burst ramps up in two reads and a
megabyte that flows comes in about thirty-five events. A read that returns
short or waits sends the next back to the probe. The one case where a
buffer is held through a wait is a flowing stream that pauses right after a
full read, for that one read. The buffers patched events are
built in come from the same pool and go back before every such read. The
shapes a stream remembers come from the library's pool too: a stream gives
them back before it waits for its upstream again after its last read
waited (a read longer than a millisecond: events that come one at a time
gain nothing from shapes), remembers shapes again once events come in a
burst, and gives them back at the end. A stream that waits right after a
burst (it cannot tell a wait from a pause before the read) has its shapes
taken back by the library's reaper, which looks at the streams parked
holding shapes every 20 ms and takes back those of a stream parked in the
same read since its last look: within 40 ms of the wait, with no cost to a
stream that reads on (it marks itself parked before the read and takes its
shapes back after, a few atomic operations; after a reaped wait it
remembers shapes again in its next burst). That read happens in `Next`'s own
frame (`wire.Parker`: the readers of server-sent events, Gemini's frames
and AWS event streams leave it to `Next`), a few small frames deep, so that
a parked stream's goroutine stack shrinks to its smallest class. With the
model renamed, a stream parked on its upstream holds about 2.3 KB of heap
(its state and the reader's) and its goroutine about 4 KB of stack, whatever
came before the wait, a burst included, and no shapes, by the pool's
accounting (`TestParkedStreamMemory`, `BenchmarkParkedStreams`, a thousand
parked streams; `TestReapedStreamReadsOn`). A scanner the caller drives
(`EventScanner`) does the same when told: `Idle`, called between events
before the caller waits for its upstream, gives back its build buffers and
gives its shapes back or to the reaper, as `Next` does before its read, and
the next `Scan` takes the stream back, scanning its event as it would have
without the wait (`TestIdleEveryEventChangesNothing`); an idle scanner holds
no more than a parked `RawStream` (`TestParkedScannerMemory`). A scan
needs little stack beyond its caller's, whatever the dialect and the
event: about 5 KB at most, a patch walking every member included
(`TestScanStack`, `TestScanStackPeaks`), so that a stream's goroutine
started on a small stack keeps it; the walk of a value keeps its state
in the walker, a few hundred bytes of stack for each level of nesting.
`EventScanner.Release` gives back what it holds at the end. Server-sent events a lax client could read
otherwise than the standard (several data lines, a lone CR, an unknown
field) are rewritten into one line per field; an event the input cut inside
a line is not forwarded. `NewRawStream` reads the same from any reader (a
body the gateway stored or spilled), and an `EventScanner`
(`NewEventScanner`) scans and patches events the gateway frames itself:
`Scan` returns the event to write, the scanner's own, which `AddUsage`
changes in place.
A member named twice in one object (`"usage":{...},"usage":{...}`) is read
as a decoder reads it: the last holds, a null too, for an event's and an
answer's usage, end, stop, error and model (`TestDuplicateKeysLastHolds`).
The exception is a short word read by name (an event's type, an item's
type) where it is the object's first member, `{"type":"message_delta",...}`:
it is read from there, not looked for again (reading every event whole for
a second `type` costs a quarter to a half more on long streams).
An event whose data is not the JSON its dialect writes (a line of text, an
HTML fragment, JSON cut short, two values run together: the dialect's JSON
reading fails on it, or it does not open and close as a JSON object or array
does, two bytes read on every event, or, for an event that carries usage, an
error, the end or what the dialect keeps for the events after it, it is not
one JSON value by JSON's grammar, read whole,
since a scan reads only the members it needs and would take a cut terminal
event's head, `{"type":"message_stop",`, or the first of `{...usage...}{}`,
for the event; a comment and a raw byte stream's chunk are exempt by their
framing) is
forwarded patched, with `Facts.Malformed` set and no other fact (not
visible, no usage: its usage is never counted, `TestTwoValuesEvents`), the
stream as it was before it: the patch applies to
what of it is JSON (an event of no shape the dialect names still has its
top-level object's edits, `patch.Event`), so that what the patch deletes
(an upstream's cost, its provider stamp) is not forwarded; where the patch
changes nothing in it (a line of text) it goes as it came; where the patch
cannot be applied (JSON cut short) it is dropped, counted by
`RawStream.Skipped`. `dialect.WithForwardMalformed()` forwards such events
as they came, unpatched, an explicit choice: it can forward what the patch
exists to remove. Any other event that cannot be
scanned or patched (a usage object of another type) ends the stream with
its error, naming the dialect. With `dialect.WithSkipBadEvents(report)`
every such event goes to `report` (optional) with its index, the error (one
wrapping `dialect.ErrMalformedEvent` for data that is not the dialect's
JSON) and its bytes as they came (valid during the call), and the stream
reads on; `SkippedEvent.Forward` is what becomes of it, which the report
sets: forwarded with `Facts.Malformed` (patched where the patch applies,
else as it came: the report's choice; it starts as the stream would do
without the report) or dropped, `RawStream.Skipped` counting the drops with
the first eight reasons. An event dropped or forwarded so leaves the
stream as it was before it: its usage is not merged, its finish, end or error not taken, what the
dialect's scanner keeps across events (Responses' announced items, Gemini's
grounding queries) as it was, and no later event is taken for its shape;
`EventScanner.Scan` leaves the scanner so after an error too. What is not
one event's stays terminal: a read error, input cut inside an event
(`ErrTruncated`), a binary framing out of sync (an AWS event-stream frame
whose length or checksum is wrong), and an event over `WithMaxEvent`, whose
bytes are never all held. `ReadStream` bounds the events it decodes the same
way, in every framing (server-sent events, AWS event-stream messages, JSON
lines, a JSON array's elements; a raw audio stream is read in pieces of at
most the bound), and ends the stream with `ErrEventTooLarge` past it.
`Facts.RawUsage` is the usage object an event carries as it came, before
any patch or `AddUsage` (a subslice of the event's data, valid until the next
event; nil where the event's counts are not one object): on the event with
`FinalUsage`, the final one (Anthropic's `message_delta` usage, Chat
Completions' usage chunk, Responses' `response.usage`, Gemini's last
`usageMetadata`, Converse's `metadata.usage`). It comes from the one scan
that reads the usage, with no copy.
`ReadRawResponse` reads a whole body, its usage and model first, then the
patch; `ScanResponse` does the same over a body the caller holds
(`RawResponse.RawUsage` is the body's usage object as it came, a subslice of
the body valid as long as it is). A transcription answer's own statement
of the audio's length, OpenAI's top-level `duration`, is
`RawResponse.Seconds()`: the number as written, apart from the usage, and
given whether or not the usage states `seconds` (a token usage, or none at
all, does not). It is never computed. One that is no length is nil and
named in the usage's `Unread`. `RawResponse.Stop()` is why the answer
stopped, read from the body as it came as the decoder reads it (the first
choice's or candidate's, a stop for tool results where the answer has a
call), and `StopDetail()` the dialect's own word as written: a body cut at
its limit is told apart by it (`TestBodyStop`). A 2xx body that is not an answer of the
dialect (an HTML page from a proxy, text, an error object, another dialect's
answer) is an error wrapping `dialect.ErrNotDialectBody` that names the
dialect and what the body lacks, so that a body with no usage is told from
one that is not the dialect's: the scan that reads the usage checks the
top-level members every answer of the dialect carries, as its API reference
documents them (Anthropic's `"type": "message"`, a Chat Completions body's
`choices`, a Responses body's `"object": "response"`, a Gemini body's
`candidates` or `promptFeedback`), at no cost on a valid body. Dialects
whose answers are raw audio take any body (and a transcription answer in text
format any text but markup). `p.Body(api, dst, body)` patches one. `p.RequestAt(api, contentType, src,
size)` patches a request body read through an `io.ReaderAt`, as `Request`
patches one in memory (same edits, same refusals, byte for byte the same
result): its top level is scanned once through a 64 KB window, and the
result splices spans of `src`, read from it each time the body is read
(`GetBody` replays included, concurrently), around the bytes the patch
writes. A 50 MB Anthropic or Responses request forwarded with a model
patch allocates a few KB to 100 KB in all (`TestBodyAtFiftyMegabytes`); a
multipart body read so is not patched (`errors.ErrUnsupported`). Every whole body is read within
`WithMaxBody` (`ErrBodyTooLarge` past it, never read in part; an error body
over it is a `*neutral.Error` of its status whose `Cause` is
`ErrBodyTooLarge`, for `errors.Is`, and whose `Raw` is the body's head,
`RawTruncated`).

A patch is compiled once and safe for concurrent use. One that differs per
request only in its model is compiled once per route and bound to each
request's model by `p.WithModel(id)`, in one small allocation (the other
edits shared, not compiled again): `route.WithModel(served)` patches exactly
as `patch.New(patch.Model(served), ...)` would; being immutable, a bound
patch can be kept per model and reused, or bound in a room of the
caller's per request (`p.BindModel(&bound, id)`, `patch.Bound`), which
allocates nothing. Patching a JSON request is one
allocation of at most 512 bytes, two where `Capture` captures (the walk is
on the stack; `BenchmarkPatchConversation`, `BenchmarkPatchRequestReads`);
`Spliced.Changes` is not kept by it but made by patching the body again,
recording, each time it is called. The options: `patch.Model`,
`patch.ID` (a `patch.Mapper` of response, item and tool call ids),
`patch.Set`, `patch.SetIfAbsent` (added only where the object lacks the
member; one present, null too, keeps its value), `patch.Rename` and
`patch.Delete` (a member of every object of a kind: response, usage, choice, message, request, and event, each stream
event's own top-level object, whatever it wraps: an Anthropic
`message_start`, a Responses `response.created`), `patch.Standard` (drop
the members neither the dialect reads nor its API defines),
`patch.MirrorReasoning` (a Chat Completions message's or delta's reasoning
written in each of `reasoning_content`, `reasoning` and
`reasoning_details`), `patch.EchoReasoning` (in a Chat Completions request's
history, an assistant message's reasoning sent back in `reasoning_details` or
`reasoning` added as `reasoning_content` too, for an upstream that reads only
that member; it only adds), and `openrouter.Unstamp` (OpenRouter's `provider`, on
the response and at the top level of each event, `native_finish_reason`
and `usage.is_byok`) with `openrouter.IDs` (its
`gen-`, `_bdrk_` and `_tmp_` ids, mapped the same way every time). What to
drop, what to add, when to start writing and when to flush are the
gateway's policy.

A request body (kind `patch.Request`) takes edits below its top level too.
`option.In(path...)` applies an option at a place: member names, `"*"`
each element of an array. `Set` and `SetIfAbsent` make the objects of the
path that are absent; a value on the path that is not an object or array
is left as it is. `patch.Replace` sets a member only where present, and
`patch.DeleteValue` deletes the elements of a member's array equal to a
value (strings compared unescaped). `option.First()` puts a member it adds
first in its object rather than last. `Spliced.Changes()` lists what the
patch changed (op, path, the values before and after where at most 256
bytes); it is empty where nothing changed. `patch.Require(name)` refuses a
body whose top level has no such member (a model the patch is to write),
and `patch.Capture(name)` gives back a top-level member's value as it came,
read in the same pass (`Spliced.Captured(name)`): a caller need not scan the
body itself. An object naming twice a member that `Set`, `SetIfAbsent` or
`Replace` edits, or a body naming a captured member twice, is refused: a
reader may take the one not edited. `openaicompat.IncludeThoughts`
(`dialect/google/openaicompat`) asks the Gemini API's OpenAI compatibility
layer for thought summaries (`extra_body.google.thinking_config.include_thoughts`),
and `chat.IncludeUsage` asks a forwarded Chat Completions stream for its
usage (`stream_options.include_usage`, merged into a `stream_options` the
client sent, its own `include_usage` kept; it does not look at `stream`,
so apply it to streamed requests only):

```go
p := patch.New(
	openaicompat.IncludeThoughts(),
	chat.IncludeUsage(), // a streamed request's patch only
	patch.SetIfAbsent(patch.Request, "metadata", []byte(`{}`)).First(),
	patch.Replace(patch.Request, "ttl", []byte(`"5m"`)).In("messages", "*", "content", "*", "cache_control"),
	patch.DeleteValue(patch.Request, "anthropic_beta", []byte(`"context-1m-2025-08-07"`)),
)
sp, err := p.Request(chat.Completions, "application/json", body)
for _, c := range sp.Changes() {
	log.Printf("%s %s: %s -> %s", c.Op, c.Path, c.Before, c.After)
}
```

Claude on Bedrock streams the Messages API's own events, each one inside
an InvokeModelWithResponseStream chunk. `bedrock.AnthropicMessages.ReadRaw`
reads them as `anthropic.Messages.ReadRaw` reads a direct stream. Each
chunk is an event named `chunk`, and its `Data` is the Messages event the
chunk carries, decoded from base64. It is patched with the Messages API's
shapes and scanned for the same facts. To forward it as a server-sent
event to a caller of the Messages API, `bedrock.MessagesEvent` names it by
its type and drops the Bedrock frame. It allocates nothing for the
documented event types; a type added later allocates its name. It shares
the event's data, so `AddUsage` comes before it.

An exception message is an error event (`Facts().Error`), classified by
Bedrock's documented exception types, and `Err` reports it at the end. An
event stream's generic error message (`:message-type` `error`) is not
listed for this operation and carries no JSON. It is read as a malformed
event, and the stream ends as cut short.
`message_stop` carries Bedrock's `amazon-bedrock-invocationMetrics`; a
patch deletes them where the caller is not to see them:

```go
p := patch.New(patch.Model(served), patch.Delete(patch.Event, "amazon-bedrock-invocationMetrics"))
raw := bedrock.AnthropicMessages.ReadRaw(resp, dialect.WithPatch(p))
defer raw.Close()
rw := anthropic.Messages.NewRawWriter(w)
for raw.Next() {
	f := raw.Facts()
	if f.Error != nil {
		break // the exception, as Bedrock reported it
	}
	if f.FinalUsage {
		raw.AddUsage(patch.Member{Name: "charge", Value: charge}) // before MessagesEvent
	}
	ev, ok := bedrock.MessagesEvent(raw.Event())
	if !ok {
		continue
	}
	rw.Write(&ev) // event: content_block_delta\ndata: {...}\n\n
}
```

Some stream events are megabytes long: an image's base64 in a delta, a
long thinking signature, or Responses' final event, which holds the whole
response together with the usage and the end. With
`dialect.WithLargeEvents(store, event, str)`, a stream of server-sent
events reads an event that grows past `event` bytes (1 MB by default) as a
skeleton. The skeleton is the event's bytes as they came, except that each
JSON string in its `data` lines longer than `str` bytes (64 KB by default)
is written to `store` and a short placeholder is left in its place. The
string goes to the store as written, escapes and all. A caller with a store
per request makes the option in a room of its own
(`dialect.LargeEventsOption.Option`), which allocates nothing.

The stream then holds only the skeleton and a buffer of the threshold's
size, however long the strings are; `WithMaxEvent` bounds the skeleton
(the threshold is at most it), which goes back with the stream's
buffers.
The event's facts (usage, the end, the model, an error) are read from the
skeleton, and a patch and `AddUsage` apply to it. A text span over a
spilled string spans its placeholder, and so does an error event's
message over the string threshold, and a long string of a dropped event
handed to `WithSkipBadEvents`' report. `RawStream.Large()` returns the
event's `LargeEvent`, and its `WriteTo` writes the event with every string
read back into its place; `Expand(w, b)` does the same for any bytes that
hold the event's placeholders, such as its data or a copy you changed. `RawWriter.WriteEvent(raw)` writes either kind
of event. Read that way, events come out byte for byte as without the
option (`TestLargeEventsStreams`, `FuzzLargeEventsExpand`). The one
exception is a blank line right after a comment line: as without the
option, it belongs to the comment's event only when it was read with it.
Events under the threshold are read as before, at no cost.

The same option reads a whole answer (`ReadRawResponse`) whose JSON body
is over `event` bytes as a skeleton too, as it arrives: the body is never
held whole, its strings over `str` bytes go to the store, and
`WithMaxBody` bounds the skeleton rather than the body. Its facts and
`WithPatch` are the skeleton's; `RawResponse.Large()` returns its
`LargeBody`, whose `WriteTo` writes the body with its strings put back.
Its `Body()` is then the skeleton, which is not to be written as it is. A
body at most `event` bytes is read as before, with the same allocations,
and a body ending short of its `Content-Length` is `io.ErrUnexpectedEOF`
either way (`TestLargeBody`).

`store` is a `dialect.SpillStore`: `Spill()` opens a piece and names it,
and `Open(ref)` reads it back. A temporary file per stream, unlinked once
created, serves. Its failures wrap `dialect.ErrStore` (an attempt records
them as the caller's, `Record.Local`); how much it keeps in all is its own
to bound.

The option covers the server-sent event streams of Messages, Chat
Completions, Completions, Responses, transcriptions, Gemini
(`generateContent` and speech, SSE framing), Interactions, MiniMax and
DashScope. Other streams read every event whole, as before: Volcano
Engine's speech, AWS event streams, and JSON arrays and lines.
`AssembleRaw` refuses a stream read with the option.

```go
raw := responses.Responses.ReadRaw(resp, dialect.WithPatch(p), dialect.WithLargeEvents(store, 0, 0))
defer raw.Close()
rw := responses.Responses.NewRawWriter(w)
for raw.Next() {
	if raw.Facts().FinalUsage {
		raw.AddUsage(patch.Member{Name: "charge", Value: charge}) // on the skeleton
	}
	if err := rw.WriteEvent(raw); err != nil { // the strings read back into place
		return err
	}
}
```

A caller that asked for a whole answer from an upstream that streams (or
a gateway that always streams upstream) assembles the stream into the
body the dialect answers a call that does not stream with, without
decoding it:

```go
raw := anthropic.Messages.ReadRaw(resp, dialect.WithPatch(p))
defer raw.Close()
r, err := anthropic.Messages.AssembleRaw(raw) // reads the stream to its end
if err != nil {
	// the *neutral.Error of an error event or status; ErrTruncated for a stream cut before its end
}
r.AddUsage(patch.Member{Name: "charge", Value: charge(r.Usage())})
w.Write(r.Body())
```

The body is built from the events' bytes as they came, each copied once
into one growing buffer and written in one pass at the end (a 1000-delta
stream assembles in a few dozen allocations, `TestAssembleAllocations`): text, reasoning and
tool arguments are joined as the escaped JSON text they came as, never
unescaped and escaped again; members the library does not know are kept
where they came; ids, the model and the usage objects are the events'
own. A member is one member whatever escapes its key is spelled with
(`"content"` and `"\u0063ontent"`), written with the spelling that came
first. Anthropic's body is `message_start`'s message, as written, with each
`content_block_start` block in its place by index and its deltas added
(`text_delta`, `thinking_delta` joined; `signature_delta` set;
`citations_delta` appended to the block's `citations`; the
`input_json_delta` pieces, joined and unescaped once, its tool input as
JSON), and `message_delta`'s stop members, other members and cumulative
usage counts set on the message (a null count leaves the start's): a
stream of the documented message assembles into it byte for byte. Chat
Completions' is one `chat.completion`: the chunks' members in the order
they came, each the last value given (not a later null or empty string),
`obfuscation` left out; choices by index, each delta becoming its message
(`content`, `refusal`, `reasoning_content`, `reasoning` joined; tool calls
by index, and the legacy single `function_call`, with their arguments joined; `reasoning_details` by index, id or
type; audio's base64 data and transcript joined) and logprobs' arrays
joined. Responses' is the response object `response.completed` (or
`response.incomplete`) carries, as written. Gemini's (`generateContent`,
either framing) is one `GenerateContentResponse`: the chunks' members, each
the last value given, `usageMetadata` the last chunk's whole; candidates by
index, their members set, `groundingMetadata`'s `groundingChunks` and
`groundingSupports` appended over the chunks (the reference: a streamed
chunk carries only the grounding chunks not sent before, and supports index
them across the stream); a candidate's parts in order, a text piece joined
to the text part before it of the same kind (thought or not) unless both
carry a `thoughtSignature`, as the stream decoder joins them; other parts
whole. Converse's is the Converse response: `messageStart`'s role as the
message's, each block by `contentBlockIndex` (`toolUse` with its input
pieces joined as its JSON input, `{}` where none came; `reasoningContent`'s
text and signature as its `reasoningText`, its `redactedContent` joined;
text joined, and a text with `citation` deltas as the `citationsContent`
block a whole answer has, its text one generated text and the deltas its
citations; `image` and `toolResult` blocks with their pieces), then
`messageStop`'s and `metadata`'s members (stop reason, additional fields,
usage, metrics, trace, ...) at the top, every event's padding `p` left out.
The references document the events and the whole answer, not how one maps
to the other: the mapping is the members' own names. Deltas of a type the dialect
does not document, `ping`, and members of the stream's own (Bedrock's
invocation metrics) add nothing. The stream's patch applies to the body,
not to its events, which are not written: the `RawResponse` is what
`ReadRawResponse` makes of a whole answer (`Usage`, `Model`, `Reasoning`
as the body says them, then the patch; `AddUsage`). A stream that ends
before its terminal event has no body (an error wrapping `ErrTruncated`);
an error event is the error. `NewBodyAssembler` does the same over events
the caller frames itself (`Add` each as it came, then `Response`);
`Assembles` says whether the dialect can (Anthropic Messages and Claude on
Bedrock's InvokeModel, Bedrock Converse, Chat Completions, Gemini
`generateContent`, Responses; elsewhere an error wrapping
`errors.ErrUnsupported`).

### Sending one attempt

`attempt.Send` sends one request to one target and reads its answer with
the raw readers above, so what the caller forwards is the upstream's bytes,
patched. It returns no error: everything that happened is the `Record`.

```go
t := attempt.Target{Client: httpClient, Dialect: d, Signer: signer, Header: clientHeaders}
req := attempt.Request{Path: "chat/completions", Body: body, Stream: true,
	Patch: patch.New(patch.Model("upstream-id"))}
a := attempt.Send(ctx, t, req, attempt.Limits{FirstContent: 2 * time.Minute, Idle: time.Minute, IdleOn: attempt.Content},
	dialect.WithPatch(responsePatch))
rw := chat.Completions.NewRawWriter(w)
for a.Next() {
	rw.Write(a.Stream().Event()) // a.Stream() is the dialect.RawStream: Facts, Original, AddUsage, Ready
}
rec := a.Close()
```

A request is one the dialect made (`Request.HTTP`, from `NewRequest`), one
the caller builds within the limits (`Request.Build`, called with the
attempt's context after the limits start, its request sent as it is: no
header or signature added, so no `Signer`; its error is the caller's,
`Local` in `PhaseBuild`), or a body as bytes forwarded in its own dialect
(`Path`, `Body` or `BodyAt`, `ContentType`), with `Patch` applied to it; `Record.Changes()`
says what the patch changed (made when asked). The caller's headers (`Target.Header`) win over the
dialect's of the same name (`upstream.Dialect.Headers`, `CallerHeaders`),
which fill in the rest; a connection's own headers (hop-by-hop and those
`Connection` names, `Host`, `Content-Length`, `Content-Encoding`,
`Accept-Encoding`) and the caller's credentials (`Authorization`,
`Cookie`, `X-Api-Key`, `Api-Key`, `X-Goog-Api-Key`, AWS signature headers)
are not forwarded: the target's `Signer` signs. A dialect that
cannot forward its answers so, or an answer patch in error, fails before
anything is sent (`dialect.API.CheckForward`). The client is the caller's, copied to refuse
redirects: a redirect (301, 302, 303, 307, 308) is the answer
(`request_error`, class `redirect_refused`;
`Location` is not kept, as it may carry a key), unless `Target.Redirects`
is `ClientRedirects`, which follows them as the client does. Every 2xx is an
answer to read, or those `Target.OK` takes; another status is an
`http_error`. The answer is read as a stream where `Request.Stream` asks,
or, with `Request.ReadAs: ReadByContentType`, where its `Content-Type` is
the framing of the dialect's streams (`dialect.API.IsStream`:
`text/event-stream`, or AWS's event stream for Bedrock's), whatever the
request asked; `ReadWholeByContentType` reads a stream asked for as a
stream whatever came, and decides so only for a whole answer asked for;
`Request.StreamOpts` and `WholeOpts`, where set, are the read options of
the way the answer is read, in place of `Send`'s (large events for a whole
answer only, say), and `Request.OnHeaders` is called with the final
response's head before any of its body is read; `Record.Streamed` says which, and `Record.Response` holds the
response's status, headers (as they came, not copied) and length, for a
caller that forwards them. A stream's usage so far is its reader's after
each `Next` (`a.Stream().Usage()`, and the event's own facts in
`Facts()`); `Record.Usage` is the last of it. `Record.Meta.RequestID` is
the dialect's request id header, else the first of
`Target.RequestIDHeaders` present: by default those of routers and relays
that speak other publishers' dialects (OpenRouter's `X-Generation-Id`,
new-api's and one-api's `X-Oneapi-Request-Id`).

`Limits` are each optional and run apart; those from the start run from
`Send`'s call, building, patching and signing the request included:
`FirstByte` to the headers; `FirstEvent` to a stream's first event, a
heartbeat included; `FirstContent` to the first content event, which may
run out before the headers; `Whole` to a whole answer read in full, never
renewed (a stream's headers stop it); with `KeepFirst`, neither
`FirstEvent` nor `Whole` stops at the headers: each runs until a stream's
first event or a body read in full, so a caller sets the one its request
asked for and it bounds the start of whatever answer comes; `Idle` between events, renewed by any
event or, with `IdleOn: Content`, by content only, so heartbeats alone run
out. `Think` is the idle limit before the answer starts and `Idle` the one
after: the answer starts at the first event with `Facts.Answer`, or, with
`ManualAnswer`, where the caller says (`Attempt.Answered`), once and for
good. `Clock` gives the attempt its time (the record's times and the
timers), for a test's fixed clock. Content is `Facts.Visible`; with
`ContentArgs` a tool call counts only once its arguments begin.
`Record.Visible` counts the name either way. `FirstContent` and `Idle` stand
still while the caller holds an event (from `Next` returning it to the next
`Next`), so a slow client is not counted against the upstream, unless
`HeldCounts`: then they run on, and a limit that runs out while the caller
holds an event ends the attempt at the next `Next`, events already read
not given, unless `FinishBuffered`: where it is the caller's context that
ended (not a limit), the events already read whole are still given, their
usage and terminal event counted, and the stream ends where the next would
need the body read, which is not read again: `completed` where the buffer
held its end, else `aborted`; undrained either way.
`Think` and `Idle` run from a stream's headers, or, with
`IdleFromFirstEvent`, from its first event. An error
status's headers stop `FirstContent`; `Idle` then bounds its body, as it
does a whole answer's reads, unless `StreamIdleOnly` keeps it to streams
(an error body is then bounded by `KeepFirst`'s limits, or by the caller's
context alone). With `DrainBytes` and `DrainWait`, a stream that completed
has what is left of its body read after its terminal event, up to those
bytes and that time, and discarded, so that the connection can be reused
and what wraps the transport sees the body whole; the record is final
before it, and nothing the drain meets changes it. A stream's body is
closed before the attempt's context ends. A caller whose delivery failed
gives the stream up with `Attempt.Abort(err)`: `aborted`, its `Cause` the
caller's error, never drained, even where the terminal event was read
(`Record.Terminal` says so). A caller's own deadline (its first content
late) cancels the attempt from any goroutine with `Attempt.Cancel(cause)`:
only the attempt's context ends, and the attempt ends at its next step,
`aborted` with that cause, unless a limit ran out first. A deadline that
runs from before `Send` returns takes the cancel from `Request.OnStart`,
called before the request is built: that cancel stays its own attempt's,
harmless once the attempt is over or released, so a timer calling it needs
no stopping first. `Record.BodyRead` is how many bytes of the
body were read, a failed read's included, a drain's not. The
caller's context ending is `aborted`, even where a limit ran out with it.
A caller sending many can give each attempt back when done with it
(`Attempt.Release`): a later `Send` has its timer, its stream reader (where
the dialect's can be reused: `wire.RawReaderReuser`) and its body buffer
again, and allocates less; nothing of a released attempt (its `Record`, its
stream and answer, their bytes) may be used after. The dialect's readers
take a stream, an answer or an error's body to read into the same way
(`ReadRawTo`, `ReadRawResponseTo`, `ReadErrorTo`); a stream closed is read into again once
`Reusable` (the reaper of idle streams' buffers lets go of it shortly after
its `Close`). An attempt whose limit ran out, whose body came from `BodyAt`,
or with a `Clock` of the caller's is not used again.

| Outcome | When |
|---|---|
| `completed` | a 2xx answer read to its end with no error; `Stop` says why it stopped (`max_tokens` and `content_filter` included) |
| `cut` | a 2xx stream ended before its end: the upstream closed it (class `cut`) or a read failed (class `network`); or a whole body's read failed |
| `stream_error` | a 2xx stream carried an error event; nothing is read after it |
| `http_error` | a status that is not an answer to read (not 2xx, or not one `Target.OK` takes); `Error` is its body, read up to `MaxErrorBody` (16 KiB) |
| `response_error` | a 2xx whole answer whose body is the dialect's error object; `Status` stays the 2xx |
| `bad_response` | a 2xx answer that is not the dialect's: not its framing or JSON, no event at all, an unreadable event, a body over the read bound |
| `connect_error` | no headers: DNS, connecting, TLS, a reset |
| `first_byte_timeout`, `first_event_timeout`, `first_content_timeout`, `whole_timeout`, `idle_timeout` | a limit ran out (`Think` is an `idle_timeout`) |
| `aborted` | the caller's context ended, or the caller closed a stream before its end |
| `request_error` | nothing could be sent (the patch, signing, the dialect), or a redirect was refused |

`Record.Phase` says where the attempt was when it ended (`build`, `sign`,
`send`, `read`), and `Record.Local` that it failed in a part the caller
gave rather than on the wire or at the upstream: its `Signer`, its
`BodyAt` (a read failing, or shorter than `Size`), the store of
`WithLargeEvents` (whose errors wrap `dialect.ErrStore`); the verdict is
then class `local`, fault `caller`. `Record.Cause` is the error as it came,
wrapped only with `%w`, so `errors.Is` and `errors.As` find the caller's
own errors through it.

A failure's `Verdict` is evidence, not policy: `Class`, the `Basis` it rests
on (`code`: the error's own type or code; `status`: the HTTP status alone;
`transport`; `attempt`; none for an `other` that nothing places), whose `Fault` it is (`content`, `request`,
`credential`, `account`, `target`, `upstream`, `network`, `caller`,
`unknown`), and `Retry`, what the evidence says of sending the same request
again: `can`, `later` (only with a `RetryAfter` the upstream gave),
`cannot`, `unknown`. `attempt.Classify` gives it for any `*neutral.Error`:
by its `Reason`, else by its `Kind`, else (a `Kind` of `other`) by its
status alone; a `Relayed` error's `credential` or `account` fault is
`upstream`. An answer that completes
with a content filter's stop is `completed`, not `content_rejected`. A 2xx
body is an error object where the dialect's error reading finds a type, a
code or a message of its own in it (`dialect.BodyError` carries the body
`ReadRawResponse` refused).

### Pricing

```go
src := pricing.Prepare(model) // a catalog model or offer view, its tables expanded once
a, err := pricing.AssessUsage(src, usage, model, attrs,
	pricing.WithUsageStatus(neutral.UsageReported)) // how complete the usage was
if !a.AllPriced() {
	// a.Missing: quantities not priced, each with a Reason; never priced at zero
}
total := a.Total // an exact *big.Rat, in a.Currency
// provenance: a.Formula (semantics and profile), a.PriceVersion (price data), a.UsageStatus
```

`pricing.Quantities` turns a `neutral.Usage` into quantities of the
catalog's price meters, and `pricing.Assess` prices them against a `Source`:
a catalog model or offer view, a provider service, price books the caller
writes in the catalog's schema (`pricing.Books`, `pricing.ProviderBooks`),
or several tried in order (`pricing.Layered`: contract prices over list
prices). Tiers, minimums, increments and free allowances follow the
schema's semantics; `WithAllowances` supplies what an allowance has left,
`WithCurrency` picks a currency where a meter is quoted in several. Usage
counts reach the pricing exactly: `neutral.Usage.Units` holds each
non-token count as a `neutral.Decimal`, the number text the API wrote, and
no float stands between the wire and the price: the request attributes
tariff conditions test (`catalog.Attrs.Numbers`: token counts, seconds,
parameter values) are exact `*big.Rat`s, compared with the catalog's
thresholds exactly.

What a quantity of a meter the source does not price is billed as is a
`pricing.Profile`, stated as data: `Containment` (bill it under a registry
meter whose definition includes it: image tokens as `text_in` where all
input is priced alike), `Alternates` (leave it unbilled where another
measure of the same media is billed: `image_out` tokens beside
`images_out`), `Borrow` (an explicit table: `cache_write` takes the
`cache_write_5m` price, else `text_in`; one level, in order; recorded as
`via: borrowed`) and `SplitAsMeter` (price a quantity whose split the usage
leaves open, cache writes of an unstated lifetime, as its own meter rather
than leave it `Missing`). `pricing.DefaultProfile()` (containment and
alternates, no borrowing, open splits missing) is the library's default
reading, not a fact of any tariff; `pricing.WithProfile` states another.
`pricing/testdata/borrowing.json` states a gateway's borrowing table as a
profile and checks its published formula cases number for number.

A rule's minimum, increment, `applies_per: channel` and `max_billable` (at
the scope `max_billable_per` states) transform a measured quantity, per
use. Each quantity says what it is (`Basis`: measured, billable, unknown)
and where it came from (`From`: the report, the request, the response's
length); `Assess` applies the tariff only to measured quantities, bills
billable ones as reported (`Item.TariffSkipped`), and leaves an unknown
basis under a transforming rule `Missing` (`basis_unknown`), as it does a
per-channel rule over a total not split by channel. Each call of a merged
answer is its own use: `pricing.CallQuantities` (or `Combine` of each
call's quantities) keeps the calls apart as `Quantity.Parts`, and a
`neutral.Sum` of usages is refused (`ErrSummedUsage`). Before a call,
`pricing.EstimateRequest` counts what a request bills by the catalog's
counting rule (`speech.billed_characters`) or the profile's
(`CharacterRule`); after it, `pricing.Settle` takes each meter from the
usage where the usage reports it (`Usage.Reported`: a reported zero is a
report), else from the response's stated length where the profile says so
(`DurationFromResponse`), else from the estimate.

An `Assessment` records what it was computed from: `Formula`, an identity
derived from the library's canonical cases (`pricing/formula.json`) and
the profile, so that a change of semantics changes it; `PriceVersion`, a
fingerprint of the price data where the source tells one (`Prepare`,
`Books`, `ProviderBooks`, `Layered` over these) or the caller's own
(`WithPriceVersion`); and `UsageStatus` (`reported`, `partial`,
`estimated`, `unavailable`; `WithUsageStatus`). A usage with counts that could
not be read (`Usage.Unread`) is refused by `Quantities` and `AssessUsage`
(`pricing.ErrUnreadUsage`, naming them): their quantities would price the
call wrong. `Settle` settles it: every meter whose quantity depends on an
unread count (its own meter; a remainder taken from it, as `text_in` is from
the input total less the cache counts and `text_out` from the output less
reasoning; a total's whole family; every meter the usage names for a count
that stands for none apart, such as a details object that is no object) has
no quantity from the usage. The estimate gives it where it can; otherwise it
is a `MissingQuantity` with `ReasonUnreadCount` naming the counts
(`MissingQuantity.Unread`), never priced from the counts read. The other
meters are settled as read. Input stated apart from the cache counts
(Anthropic's) is no total: an unread input count leaves only `text_in`
unknown, and an unread cache count leaves its uncached input priced.
`Settle(nil, ...)` (no estimate) is
the partial pricing: what was read priced, what was not named as unknown
(`TestSettleUnreadCounts`). Clearing `Unread` and pricing the rest is not:
the remainders would take what could not be read. One limit stays:
`UsageAttrs` gives the attributes the counts read give, so a tariff
condition on `input_tokens` or `output_tokens` is judged on a total that
could not be read (left unset) or is short of the call's (input stated
apart beside an unread cache count), and may select a lower tier: with
counts unread, a meter priced under such a condition is not known to be
priced at the call's tier.
`Prepare`, `Books` and
`ProviderBooks` price from a deep snapshot of the data they are given,
taken when they are called: changing the caller's model, provider or books
afterwards changes neither what they price nor their `PriceVersion`;
prepare the changed data again to price it. `AllPriced` says every
quantity supplied was priced, not that the usage was complete: an
assessment of partial usage can be all priced and still not be the call's
cost.

The library never rounds and never prices an unknown at zero. What the
provider publishes is tariff and is priced here: list prices, its own
discounts and batch prices, its minimums, increments and free allowances.
What a gateway adds is policy and is the caller's, applied to the
`Assessment`: its own discounts, markups, rounding, currency conversion and
ledgers.

### Messages outside a request

A program that reads conversations kept elsewhere (an agent's transcript,
one message or item to a line) decodes them without a request around them:

```go
m, err := responses.Responses.DecodeMessages(items) // or anthropic.Messages, MessageParams
// m.System, m.Messages: what DecodeRequest makes of a request listing them;
// m.SystemFrom, m.From[i][j]: the index of the raw each part came from
m, err = responses.Responses.DecodeMessages(more, dialect.WithItemOffset(len(items), len(m.Messages))) // as the log grows
turn := neutral.MergeResponses(pieces...) // a response written one block to a line
params, notes, err := anthropic.Messages.EncodeMessages(msgs) // MessageParams, checked as a request's
```

`DecodeMessages` gives the same messages, parts, ids and groups as a
request holding the raw given, in that order: an Anthropic user message
with tool results splits into a tool message and user messages, adjacent
Responses items of the assistant join one message, and leading system or
developer items of text are `System`. Each raw is one JSON value (a line's
newline is dropped), and the result aliases the raw given. A Responses
item without an id groups its parts by its position in the list; a list
read in pieces gives each piece's start, the items and the messages before
it (`WithItemOffset`), which keeps groups of separate calls apart and
leading system items `System` only while no message came. Messages of
separate calls are not joined. The raw are
bounded together as a request body is. Other dialects fail with
`errors.ErrUnsupported`. `EncodeMessages` renders Anthropic messages as
the MessageParams a request's list holds (a tool message joins the user
message next to it), refusing with an `*IssueError` what `NewRequest`'s
checks of a request's messages refuse; the request's own fields are not
asked for, and the model's facts (a system message mid-conversation) are
`Check`'s. `neutral.MergeResponses` joins
the pieces of one response (a transcript writing an assistant turn one
content block to a line, each a response decoded by `DecodeResponse`): the
parts in order, each other field the last value that is not empty. It does
not drop a piece written twice; that is the caller's, by its own identity
of lines.

A stream logged one event to a line (an agent's log of the upstream's raw
stream events) decodes with an `EventDecoder`, which keeps the stream's
state across the events handed over:

```go
d, err := anthropic.Messages.NewEventDecoder() // or responses.Responses; WithMaxEvent bounds each
for _, line := range lines {
	evs, err := d.Feed("", line.Event) // the event's JSON; its SSE name, where it had one
	// evs: what ReadStream yields for the same event; err ends the stream after them
}
err = d.End() // nil after the terminal event; else the truncation ReadStream reports there
```

It yields what `ReadStream` yields for the same events in SSE, whole or cut
short between any two events: the same events, then the same error (an
error event comes back with its error, as in `Stream.Err`, and nothing the
event made after it). One decoder decodes one stream.

### Usage recorded apart from its answer

A program that records usage elsewhere (a ledger keeping `Usage.Raw`, a
log of the upstream's usage objects) never sees the answer again; it reads
the object on its own and prices it:

```go
d, _ := dialect.Lookup[dialect.Dialect]("anthropic.messages") // or anthropic.Messages
r, err := d.DecodeUsage(raw) // a dialect.UsageReport; err a *dialect.UsageError
u, status := r.Usage, neutral.UsageReported
attrs := r.Attrs(catalog.Attrs{Strings: map[string]string{"inference_geo": geo}})
if len(u.Unread) == 0 {
	a, err := pricing.AssessUsage(pricing.Prepare(model), u, model, attrs, pricing.WithUsageStatus(status))
} else { // counts written as no count: AssessUsage refuses them (pricing.ErrUnreadUsage)
	qs, missing, err := pricing.Settle(nil, u, model) // what depends on them is missing, the rest priced
	a, err := pricing.Assess(pricing.Prepare(model), qs, pricing.UsageAttrs(u, attrs),
		pricing.WithUsageStatus(neutral.UsagePartial))
	// missing: each meter left unknown (ReasonUnreadCount, naming the counts): a is not the call's cost
}
```

`DecodeUsage` is a method of every API and of `dialect.Dialect` (a usage
needs no kind of endpoint): it reads the object with the very function the
dialect's response and stream decoders read it with (the codec's
`wire.UsageDecoder`), so the object read on its own gives the usage the
answer gave: the same counts, the same `Reported` bits, the members it does
not model in `Extra`, and `Raw` the object itself (white space around it
aside, not copied). `TestDecodeUsageMatchesAnswers` in `dialect/crosstest`
reads every usage object of every dialect's samples, whole and streamed,
both ways and compares them. `UsageReport.ServiceMode` is the mode the
object itself states, as the decoders set the answer's `ServiceMode` from
it (Anthropic `service_tier` batch or priority and `speed` fast, Gemini
`serviceTier` flex or priority); `UsageReport.Attrs` adds it to the
attributes as `mode`, unless the caller's set one. Bytes that are not one
JSON object, an object naming a member twice (readers disagree on which
count it is), or one the decoder cannot read at all are a
`*dialect.UsageError`; an object that states no count (null, nothing, `{}`,
every count null, invocation metrics without their counts) is
`dialect.ErrNoUsage`, in every dialect. A dialect whose answers carry no
usage object refuses with `errors.ErrUnsupported`.

Only the counts a dialect knows (those the neutral usage holds: tokens, cache
reads and writes, reasoning, modality splits, tool uses, units, charges) are
read as counts; members it does not know, in details objects or at the top,
are kept as they came in `Extra` whatever their values, and never make a
usage unreadable. A known count written as anything but a count
(`"output_tokens":"12"`, `12.0`, `-1`, one past an int; a unit or a charge
as anything but a number) leaves that count alone out: it is not reported,
never read as 0 or replaced by another figure, and is named in
`Usage.Unread` (`neutral.UnreadCount`: where it is, such as
`prompt_tokens_details.cached_tokens`, and its value as written;
`Usage.UnreadErr` is a `*neutral.UnreadCountsError` naming them). The other
counts are read all the same, and the usage is partial
(`neutral.UsagePartial`: the upstream reported some usage, but not all of
it). Encoders write such a count back as it came where the dialect is the
same, never as 0. A count stated as null is not a reported 0. The decoders
(a whole answer, a stream, an object on its own), the raw paths and the
stream scanners read the same counts and name the same unread ones
(`TestDecodeUsageStringCountUnread`, `TestDecodeUsageIgnoresUnknownMembers`).

A count a usage states twice is read only where both statements are counts,
what checks them holds, and they are equal; otherwise neither is read, and the
count is unread as above, never one statement taken over the other. Chat
Completions states the cache read twice where a DeepSeek usage has both
`prompt_cache_hit_tokens` (checked by hit plus `prompt_cache_miss_tokens`
being `prompt_tokens`) and `prompt_tokens_details.cached_tokens`. Where the
second is a count but cannot be confirmed (the hit count is no count, is
unchecked, or differs), its `UnreadCount.Unconfirmed` names the member it was
checked against (`TestUsageCacheStatedTwice`).

The raw paths, which forward what they read, never fail an event or a body
for its usage. An event whose usage has unread counts has `Facts.Usage` set
and `Facts.UsageCountErr` saying which; the stream's usage keeps them unread
till a later event reads the same count again (a report restating the whole
replaces the ones before it; one stating some counts is merged, a count it
reads again no longer unread), its `UsageCountErr` names those left and
`UsageStatus` is `neutral.UsagePartial` while there are any. The decoded
stream's usage events and an `Accumulator` hold the same counts and unread
counts (`TestUnreadCountBeforeFinalEvent`). Only a usage that cannot be read at all
(its member not an object, or not JSON) is unreadable: an event's
`Facts.UsageErr` says why (its `Usage` false, `RawUsage` the member as it
came, `FinalUsage` set where it is the final one, and its end, finish, text,
error and model as they would be); the stream's `UsageErr` is the first such
error and `UsageStatus` is `neutral.UsageUnreadable` from then on, whatever
comes after (what was read is then not the call's usage: the upstream's
objects are the record); `AddUsage` adds to an unreadable final usage object
as to a read one. A whole body (`ScanResponse`, `ReadRawResponse`,
`AssembleRaw`, `BodyAssembler`) is read and forwarded with
`RawResponse.UsageCountErr` or `RawResponse.UsageErr` and the same status.
The decoders refuse an answer whose usage cannot be read at all: a gateway
that must not lose the answer forwards it raw (`TestUnreadCountKeepsEvents`,
`TestUnreadableUsageKeepsEvents`, `TestUnreadCountKeepsBodies`,
`TestUnreadableUsageKeepsBodies`, `TestUnreadCountAssembled`).

The same holds for every number an answer is metered by that is not in its
usage object: a body's or a stream chunk's own top-level counts (Meta
Llama), Bedrock's invocation metrics (read where the chunks state no counts
of their own), a tool count (Responses' `tool_usage.web_search.num_requests`,
never replaced by the count of `web_search_call` items), a charge
(`cost`), units in a header (fal's `X-Fal-Billable-Units`), an image count,
an audio length a call is billed by. Written as anything but the number it
must be, it is left out and named in `Usage.Unread` (an answer without a
usage object then has one holding only it; a length it states, such as
`Seconds`, stays unset), the usage partial on the raw paths and in the
decoders alike (`TestMeteringNumbersStrictInStreams`,
`TestMeteringNumbersStrictInBodies`, `TestMeteringNumbersStrictDecoded`,
which change every number of every sample and, where the decoded usage or
length follows it, or the raw usage does, or it is a count of the final
usage object, write it as a string).

What the object does not hold the caller supplies:

- The model: the catalog model or offer view the call went to (the
  answer's `model`, a request's), to `Prepare` and `AssessUsage`.
- Request attributes a tariff tests, in `catalog.Attrs`: `inference_geo`
  (Anthropic's US-only inference, priced 1.1 times; the object's own
  `inference_geo` stays in `Extra`), `thinking_mode`, `tool_types`,
  `api_version`, `account`, and the parameters a tariff names. The counts'
  attributes (`input_tokens`, `output_tokens`, the video seconds) are
  `pricing.UsageAttrs`'s, which `AssessUsage` adds.
- The mode where the dialect states it outside the usage object: Chat
  Completions', Responses' and Interactions' `service_tier` are members of
  the answer, not of its usage, so their reports carry no `ServiceMode`.
- Counts an answer adds from members outside its usage object, which the
  object read on its own leaves out: the images an OpenAI, OpenRouter or
  xAI image answer holds (`images_out`), an xAI video's seconds
  (`video_out_seconds`), Responses' web and file searches counted from
  `web_search_call` and `file_search_call` items (and a compatible API's
  top-level `tool_usage`), Gemini's grounded prompts and search queries
  from `groundingMetadata` (`google_search_grounded_prompts`,
  `google_search_queries`). A caller that holds the answer reads them with
  it: the full priced usage of an answer body is `RawResponse.Usage()`
  (`ScanResponse` on a body it holds, `ReadRawResponse`, `AssembleRaw`,
  `BodyAssembler.Response`), and of a stream, once it has ended,
  `RawStream.Usage()` (or `EventScanner.Usage()` on events it frames
  itself), its `UsageStatus` reported once the final usage came: the usage
  object's counts and these, as the decoders read them
  (`TestRawPricedQuantities` and `TestResponsesToolCallsRaw` in
  `dialect/crosstest` check every sample, whole and streamed). Where a stream reports usage over several
  events (Anthropic's `message_start` and `message_delta`, whose counts are
  cumulative and a count left out unchanged), each event's object reads on
  its own, and `neutral.Merge` of them in order is the stream's usage, as
  the decoder and the passthrough merge them: a `message_delta` stating
  cache counts without `input_tokens` keeps the uncached input
  `message_start` stated. The decoder states that basis
  (`Usage.InputSplit`: Anthropic's input leaves out the cache counts), so
  `Merge` adds the parts up there, and takes the larger total where a
  dialect states the input as one total that holds its cached tokens
  (Chat Completions, Responses, Gemini).

The dialects whose answers carry their counts otherwise have no usage
object to read: members of the body itself (Titan embeddings and Llama
answers on InvokeModel, the `:predict` embeddings, MiniMax's asynchronous
speech and speech to text), counts made from the answer (MiniMax's
images), headers, or no usage at all.

### Streams end or are cut

Every stream decoder tells a complete stream from a cut one: `Next` ends at
the dialect's terminal event (Messages `message_stop`; Chat Completions
`[DONE]` or a `finish_reason`; Responses `response.completed`,
`response.incomplete` or `response.failed`; generateContent a
`finishReason`; Interactions `interaction.completed`; Bedrock `messageStop`
and `metadata`, or an invoke stream's `message_stop`) or an error event, and
`Err` is then nil (the error event's error, for one); input that ends
before it makes `Err` wrap `dialect.ErrTruncated` and `io.ErrUnexpectedEOF`.
A Chat Completions stream that ends after its `finish_reason` without
`[DONE]` (compatible APIs that send none) ends cleanly too; its end event is
then made at the end of input, so `Stream.Raw` at the end event is `[DONE]`
only where the upstream sent it.

Speech and transcription streams follow the same rule at their dialects'
terminal events (OpenAI `transcript.text.done`, MiniMax's `status: 2`
chunk or `finish`, DashScope's final chunk or, for Qwen-Audio-ASR, which
documents none, an event whose sentences have all ended). A raw audio body
(OpenAI speech, DeepSeek) has no terminal marker: the end of input is its
end, and a cut body is told only by a `Content-Length` it falls short of.
Every speech stream starts with one `start` event stating the format of
the audio that follows, as far as the stream, its headers and the asked
format state it; every transcription stream starts with one naming the
channel its text comes from.

## License

MIT; see [LICENSE](LICENSE). The AWS test vectors in `auth/testdata` and
`internal/eventstream/testdata` are under the Apache License 2.0; see the
LICENSE and NOTICE files beside them.
