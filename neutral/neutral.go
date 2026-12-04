// Package neutral is the dialect-independent form of a model request, its response and its stream.
//
// Every dialect codec decodes its wire format into these types and encodes them back, so a conversion
// between two dialects is a decode followed by an encode. Agents build and read these types directly.
//
// Conventions:
//   - A nil pointer or empty slice means "not set": the encoder leaves the field out and the API applies
//     its default. Zero values that matter (temperature 0) are therefore pointers.
//   - Names that the catalog defines (thinking modes and levels, service modes, built-in tool names) are
//     the catalog's words, not any one dialect's.
//   - Data only one dialect understands (signatures, encrypted reasoning, server tool results, citations)
//     carries the dialect it came from in Origin; an encoder for another dialect drops it rather than send
//     it on, and says so: a warning on a request (dialect.Fit) and on a response (EncodeResponse).
//   - Decoding and encoding again in the same dialect loses nothing: fields this package does not model
//     are kept in Extra under the dialect's name, and content blocks it does not know become opaque
//     parts. An encoder writes back only its own dialect's Extra and opaque parts.
//   - A proxy that forwards a dialect as it is need not use these types at all (dialect.API.ReadRaw
//     with a patch).
package neutral

import (
	"encoding/json"
	"time"
)

// Role of a message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	// RoleTool carries tool results back to the model. Dialects that put results in user messages
	// (Anthropic, Gemini) get them there; the encoder does the moving.
	RoleTool Role = "tool"
	// RoleSystem is an instruction given in the middle of the conversation. Instructions before the
	// first message belong in Request.System.
	RoleSystem Role = "system"
)

// Request is one call to a model.
type Request struct {
	// Model is the id the API takes (a catalog id or alias, or any id the API knows).
	Model string `json:"model"`
	// System holds the system (developer) instructions, as text parts.
	System []Part `json:"system,omitempty"`
	// Messages is the conversation, oldest first.
	Messages []Message `json:"messages"`

	Tools      []Tool      `json:"tools,omitempty"`
	ToolChoice *ToolChoice `json:"tool_choice,omitempty"`
	// ParallelToolCalls false asks the model for at most one tool call per turn.
	ParallelToolCalls *bool `json:"parallel_tool_calls,omitempty"`

	// MaxOutputTokens bounds the answer, reasoning included where the dialect counts it so.
	MaxOutputTokens *int     `json:"max_output_tokens,omitempty"`
	Temperature     *float64 `json:"temperature,omitempty"`
	TopP            *float64 `json:"top_p,omitempty"`
	TopK            *int     `json:"top_k,omitempty"`
	Stop            []string `json:"stop,omitempty"`
	Seed            *int64   `json:"seed,omitempty"`

	Thinking *Thinking `json:"thinking,omitempty"`
	// Output constrains the answer's format.
	Output *OutputFormat `json:"output,omitempty"`
	// OutputModalities are what the answer is to carry, in the request's order: text, audio, image (the
	// catalog's modality words). Nil leaves it to the API, which answers in text unless the model makes
	// only another modality. A dialect whose request has no such field cannot carry it (CheckRequest:
	// Unrepresentable).
	OutputModalities []string `json:"output_modalities,omitempty"`
	// Speech is how audio in the answer is to sound and be written: the voice and the format. The same
	// Voice and AudioFormat as a SpeechRequest's, read against the same catalog blocks (audio.voices,
	// audio.output_formats).
	Speech *ChatSpeech `json:"speech,omitempty"`
	// ServiceMode is a catalog mode name (batch, flex, priority, fast, ...); empty is the standard service.
	ServiceMode string `json:"service_mode,omitempty"`
	// InferenceGeo is where inference runs, a catalog inference geo (model inference_geos), on dialects
	// whose request chooses it (Anthropic Messages inference_geo). On a platform the model id the request
	// names chooses it instead (an inference profile).
	InferenceGeo string `json:"inference_geo,omitempty"`
	// Features are features the request turns on that no request field carries, only a header the
	// catalog names for the model (a needs_header constraint on the same target): thinking.interleaved,
	// tools.token_efficient, fallback_credit. The encoder adds the header; a feature the catalog names no
	// header for is dropped with a warning.
	Features []string `json:"features,omitempty"`

	Stream bool `json:"stream,omitempty"`
	// User identifies the end user to the API, for abuse monitoring.
	User     string            `json:"user,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
	// Store asks the API to keep the request and response (OpenAI Responses, Gemini Interactions).
	Store *bool `json:"store,omitempty"`
	// PreviousResponseID continues a conversation the API stored, instead of resending it.
	PreviousResponseID string `json:"previous_response_id,omitempty"`

	// Extra holds top-level fields a dialect takes that this type does not model.
	Extra Extra `json:"extra,omitempty"`
}

// ChatSpeech is the audio a chat answer speaks in (Request.Speech).
type ChatSpeech struct {
	// Voice chooses the voice; nil leaves it to the API (some require one: CheckRequest says so).
	Voice *Voice `json:"voice,omitempty"`
	// Format is the audio format asked for; a field left open is the API's choice. An encoder writes the
	// dialect's wire value whose description matches (the catalog model's audio.output_formats, else the
	// dialect's documented table).
	Format AudioFormat `json:"format,omitempty"`
	// Extra holds a dialect's speech settings this type does not model (a language, a multi-speaker
	// configuration), by dialect, as Request.Extra does.
	Extra Extra `json:"extra,omitempty"`
}

// Extra holds a dialect's fields that these types do not model: by dialect name, then by field name, the
// field's JSON. The encoder for that dialect writes them back; other encoders leave them out, each with a
// warning.
type Extra map[string]map[string]json.RawMessage

// Of returns the fields kept for a dialect.
func (e Extra) Of(dialect string) map[string]json.RawMessage { return e[dialect] }

// Set keeps a dialect's field.
func (e *Extra) Set(dialect, field string, v json.RawMessage) {
	if *e == nil {
		*e = Extra{}
	}
	if (*e)[dialect] == nil {
		(*e)[dialect] = map[string]json.RawMessage{}
	}
	(*e)[dialect][field] = v
}

// Message is one turn.
type Message struct {
	Role  Role   `json:"role"`
	Parts []Part `json:"parts"`
	Extra Extra  `json:"extra,omitempty"`
}

// PartType says which of a Part's fields is set.
type PartType string

const (
	PartText             PartType = "text"
	PartImage            PartType = "image"
	PartAudio            PartType = "audio"
	PartVideo            PartType = "video"
	PartDocument         PartType = "document" // PDF and other documents
	PartFile             PartType = "file"     // a file of another kind, passed by reference
	PartReasoning        PartType = "reasoning"
	PartToolCall         PartType = "tool_call"
	PartToolResult       PartType = "tool_result"
	PartServerToolCall   PartType = "server_tool_call"
	PartServerToolResult PartType = "server_tool_result"
	PartRefusal          PartType = "refusal"
	// PartOpaque is a content block this package does not model, kept whole in Raw for its Origin.
	PartOpaque PartType = "opaque"
)

// Part is one piece of a message: exactly the field its Type names is set.
type Part struct {
	Type PartType `json:"type"`

	// Text of a text or refusal part.
	Text      string     `json:"text,omitempty"`
	Citations []Citation `json:"citations,omitempty"`

	Media *Media `json:"media,omitempty"`
	// Audio is what an audio part of an answer says of itself beyond its bytes (Media): the spoken
	// audio's format, transcript and timing, and how long the API keeps it for later turns (where ID
	// names it, Origin's dialect sends it back by that id).
	Audio            *SpokenAudio      `json:"audio,omitempty"`
	Reasoning        *Reasoning        `json:"reasoning,omitempty"`
	ToolCall         *ToolCall         `json:"tool_call,omitempty"`
	ToolResult       *ToolResult       `json:"tool_result,omitempty"`
	ServerToolCall   *ServerToolCall   `json:"server_tool_call,omitempty"`
	ServerToolResult *ServerToolResult `json:"server_tool_result,omitempty"`

	// Cache marks the end of a prefix to cache (a breakpoint), for dialects that take breakpoints.
	Cache *Cache `json:"cache,omitempty"`

	// Signature is opaque data the API attached to this part and wants back unchanged when the part is
	// resent (Anthropic thinking signature, Gemini thoughtSignature on any part). Valid only for Origin.
	Signature string `json:"signature,omitempty"`
	// Origin is the dialect that produced the part's opaque data (Signature, encrypted reasoning, server
	// tool payloads, IDs). Empty for parts the caller wrote.
	Origin string `json:"origin,omitempty"`
	// ID is the API's own id of the part or item, where it has one (OpenAI Responses item ids).
	ID string `json:"id,omitempty"`
	// Group ties parts that were one item or step on the wire (an OpenAI Responses message item, a
	// Gemini Interactions step) when the API gives them no ID: parts with the same non-empty Group were
	// one. Empty: the encoder groups as its dialect does.
	Group string `json:"group,omitempty"`

	// Raw is an opaque part's block, as Origin sent it.
	Raw   json.RawMessage `json:"raw,omitempty"`
	Extra Extra           `json:"extra,omitempty"`
}

// SpokenAudio is what an answer's audio part says of itself beyond its bytes (Chat Completions
// message.audio, a Gemini inline audio part), in the vocabulary speech synthesis uses.
type SpokenAudio struct {
	// Format is the audio's format as far as the API, the request it answers or the media type state it.
	Format AudioFormat `json:"format,omitempty"`
	// Transcript is what the audio says, where the API gives it.
	Transcript string `json:"transcript,omitempty"`
	// Words time the transcript, where the API does.
	Words []Word `json:"words,omitempty"`
	// ExpiresAt is when the API stops keeping the audio for later turns (Unix seconds); 0: not said.
	ExpiresAt int64 `json:"expires_at,omitempty"`
}

// Media is an image, audio, video, document or file, carried inline, by URL or by a file id.
// Exactly one of Data, URL and FileID is set.
type Media struct {
	MIMEType string `json:"mime_type,omitempty"`
	Data     []byte `json:"data,omitempty"` // raw bytes; base64 only on the wire
	URL      string `json:"url,omitempty"`  // an http(s) URL, or a storage URI the API accepts (gs://)
	FileID   string `json:"file_id,omitempty"`
	Filename string `json:"filename,omitempty"`
	// Title and Context describe a document to the model (Anthropic document title and context).
	Title   string `json:"title,omitempty"`
	Context string `json:"context,omitempty"`
	// Detail is the catalog's image detail level or media resolution (low, high, auto, ...).
	Detail string `json:"detail,omitempty"`
	// Citations asks the model to cite this document.
	Citations bool `json:"citations,omitempty"`
}

// Reasoning is the model's thinking, as the API shows it.
type Reasoning struct {
	// Text is the reasoning, or a summary of it when Summary is set; empty when the API shows nothing.
	Text    string `json:"text,omitempty"`
	Summary bool   `json:"summary,omitempty"`
	// Encrypted is reasoning the API returns only in opaque form, to be sent back (Anthropic
	// redacted_thinking data, OpenAI encrypted_content). Valid only for the part's Origin.
	Encrypted string `json:"encrypted,omitempty"`
}

// ToolCall is the model asking the client to run a tool.
type ToolCall struct {
	// ID pairs the call with its result. Gemini may leave it empty; then calls pair by order and name.
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// Arguments is a JSON object as text. While streaming, deltas append to it.
	Arguments json.RawMessage `json:"arguments"`
	// Input is the free text a freeform tool was called with, instead of Arguments. While streaming,
	// deltas append to Arguments; the accumulator moves them here for a freeform call.
	Input string `json:"input,omitempty"`
	// Freeform marks a call of a freeform tool (Tool.Freeform).
	Freeform bool `json:"freeform,omitempty"`
	// Namespace is the namespace of the tool called (Tool.Tools), where the call names one.
	Namespace string `json:"namespace,omitempty"`
}

// ToolResult answers one tool call.
type ToolResult struct {
	CallID string `json:"call_id,omitempty"`
	// Name of the tool, which some dialects need besides the id (Gemini functionResponse).
	Name string `json:"name,omitempty"`
	// Content is text, images or documents.
	Content []Part `json:"content,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
	// Namespace is the namespace of the tool that produced the result, where the result names one.
	Namespace string `json:"namespace,omitempty"`
}

// ServerToolCall is a built-in tool the API ran itself (web search, code execution, ...).
type ServerToolCall struct {
	ID string `json:"id,omitempty"`
	// Name is the catalog's neutral tool name (web_search, code_execution, ...).
	Name string `json:"name"`
	// Input as the API reported it.
	Input json.RawMessage `json:"input,omitempty"`
}

// ServerToolResult is the outcome of a ServerToolCall, kept in the Origin dialect's own shape.
type ServerToolResult struct {
	CallID string `json:"call_id,omitempty"`
	Name   string `json:"name"`
	// Type is the Origin dialect's own name for the block (web_search_tool_result, ...).
	Type    string          `json:"type,omitempty"`
	Content json.RawMessage `json:"content,omitempty"`
	IsError bool            `json:"is_error,omitempty"`
}

// Citation ties text to a source.
type Citation struct {
	// Type: url, document (a page or character range of a request document), search_result, file.
	Type      string `json:"type"`
	URL       string `json:"url,omitempty"`
	Title     string `json:"title,omitempty"`
	CitedText string `json:"cited_text,omitempty"`
	// Document is the index of the cited document among the request's documents.
	Document *int   `json:"document,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	// Start and End locate the citation: characters of the answer text (url citations) or of the
	// document, or pages; which, the Origin dialect's raw form tells.
	Start *int `json:"start,omitempty"`
	End   *int `json:"end,omitempty"`
	// Raw is the Origin dialect's citation as it came.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// Cache is a cache breakpoint.
type Cache struct {
	// TTL is a catalog cache lifetime name (5m, 1h, ...); empty takes the API's default.
	TTL string `json:"ttl,omitempty"`
}

// Tool is a tool the model may call.
type Tool struct {
	// Builtin is a catalog built-in tool name (web_search, code_interpreter, shell, computer, ...); empty
	// for a function the client defines and runs.
	Builtin string `json:"builtin,omitempty"`
	// Client marks a built-in tool the client runs (the catalog's client list), for names a publisher has
	// on both sides (shell: a hosted container, or the caller's machine). False: server-run where the
	// model has it, else client-run.
	Client bool `json:"client,omitempty"`

	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"` // JSON Schema of the arguments
	Strict      *bool           `json:"strict,omitempty"`
	// Freeform tools take free text instead of JSON arguments (OpenAI custom tools), optionally
	// constrained by Grammar, in the dialect's own shape by dialect.
	Freeform bool                       `json:"freeform,omitempty"`
	Grammar  map[string]json.RawMessage `json:"grammar,omitempty"`

	// Config holds a built-in tool's settings in the encoding dialect's own shape (max_uses,
	// allowed_domains, display size, ...), by dialect.
	Config map[string]json.RawMessage `json:"config,omitempty"`
	Cache  *Cache                     `json:"cache,omitempty"`
	// Raw is a tool of a kind this package does not model, by dialect; only that dialect sends it.
	Raw map[string]json.RawMessage `json:"raw,omitempty"`
	// Tools make the tool a namespace (OpenAI Responses' namespace tool): a group of function and
	// freeform tools under one name the model calls them by, Name and Description the group's; its
	// tools' calls name it (ToolCall.Namespace). A dialect without namespaces takes its tools as tools
	// of their own, the namespace lost (the check's action flattens them).
	Tools []Tool `json:"tools,omitempty"`
	Extra Extra  `json:"extra,omitempty"`
}

// ToolChoiceMode says whether the model must call a tool.
type ToolChoiceMode string

const (
	ToolAuto     ToolChoiceMode = "auto"     // the model decides
	ToolNone     ToolChoiceMode = "none"     // no tool call
	ToolRequired ToolChoiceMode = "required" // at least one tool call
	ToolNamed    ToolChoiceMode = "named"    // a call to the tool in Name
)

type ToolChoice struct {
	Mode ToolChoiceMode `json:"mode"`
	Name string         `json:"name,omitempty"`
}

// Thinking sets how the model reasons, in the catalog's words for the model: a thinking mode, a level,
// or both, and the yes/no settings a request may make without a catalog word. The encoder renders them
// through a thinking control of the registry (the model's, else Control, else one the dialect lists).
type Thinking struct {
	// Mode is a catalog thinking mode name (enabled, adaptive, dynamic, off, ...).
	Mode string `json:"mode,omitempty"`
	// Level is a catalog thinking level name, or a word the catalog lists as its alias.
	Level string `json:"level,omitempty"`
	// Budget is a token budget, for modes that take one.
	Budget *int `json:"budget,omitempty"`
	// Display is a catalog thinking display name (summary, omitted, ...).
	Display string `json:"display,omitempty"`
	// On turns thinking on (true) or off (false) where the request says so without a mode word (a boolean
	// switch such as enable_thinking).
	On *bool `json:"on,omitempty"`
	// Shown asks for the reasoning to be shown (true) or not (false), without a display word
	// (includeThoughts).
	Shown *bool `json:"shown,omitempty"`
	// Retain keeps (true) or clears (false) the reasoning of earlier turns in the model's input.
	Retain *bool `json:"retain,omitempty"`
	// Split asks for reasoning in a field of its own (true) or inline in the text (false).
	Split *bool `json:"split,omitempty"`
	// Control is the registry thinking control whose request fields carried the settings, and Origin the
	// dialect they were read on; decoders set both. An encoder without a model writes the settings through
	// Control where Origin is its own dialect (Claude's thinking object on Anthropic's Chat Completions
	// endpoint) or empty (the caller chose the control); an encoder of another dialect uses its own.
	Control string `json:"control,omitempty"`
	Origin  string `json:"origin,omitempty"`
}

// Empty reports whether the thinking settings set nothing (Control alone names no setting).
func (t *Thinking) Empty() bool {
	return t == nil || t.Mode == "" && t.Level == "" && t.Budget == nil && t.Display == "" && t.On == nil &&
		t.Shown == nil && t.Retain == nil && t.Split == nil
}

// OutputFormat constrains the answer.
type OutputFormat struct {
	// Type: text, json (any JSON object), json_schema.
	Type   string          `json:"type"`
	Name   string          `json:"name,omitempty"`
	Schema json.RawMessage `json:"schema,omitempty"`
	Strict *bool           `json:"strict,omitempty"`
}

// StopReason says why the model stopped.
type StopReason string

const (
	StopEnd           StopReason = "end"           // finished its turn
	StopMaxTokens     StopReason = "max_tokens"    // hit the output limit
	StopSequence      StopReason = "stop_sequence" // produced a stop sequence
	StopToolCall      StopReason = "tool_call"     // waits for tool results
	StopPause         StopReason = "pause"         // paused a long turn; resend to continue
	StopRefusal       StopReason = "refusal"       // declined
	StopContentFilter StopReason = "content_filter"
	StopContextFull   StopReason = "context_full" // the context window is full
	StopOther         StopReason = "other"
)

// Response is a model's answer.
type Response struct {
	ID    string `json:"id,omitempty"`
	Model string `json:"model,omitempty"`
	// Parts of the assistant's turn, in order.
	Parts []Part `json:"parts"`

	StopReason StopReason `json:"stop_reason,omitempty"`
	// StopDetail is the dialect's own stop reason, and the stop sequence hit, when there is one.
	StopDetail   string `json:"stop_detail,omitempty"`
	StopSequence string `json:"stop_sequence,omitempty"`

	Usage *Usage `json:"usage,omitempty"`
	// ServiceMode the API says it served the request in, when it says.
	ServiceMode string `json:"service_mode,omitempty"`
	// Job is set for a request the API runs as a job (an asynchronous chat completion): its state, and
	// the error a failed one ended with; the answer itself is in Parts once the job completed.
	Job *Job `json:"job,omitempty"`
	// Origin is the dialect the response was decoded from.
	Origin string `json:"origin,omitempty"`
	Extra  Extra  `json:"extra,omitempty"`
}

// Usage counts tokens and billed tool uses. Decoders normalize every dialect to these meanings.
type Usage struct {
	// InputTokens counts all input, cached or not.
	InputTokens int `json:"input_tokens"`
	// CacheReadTokens of InputTokens were read from cache.
	CacheReadTokens int `json:"cache_read_tokens,omitempty"`
	// CacheWriteTokens of InputTokens were written to cache, by catalog lifetime name ("" when the
	// dialect does not say which).
	CacheWriteTokens map[string]int `json:"cache_write_tokens,omitempty"`
	// OutputTokens counts all output, reasoning included.
	OutputTokens int `json:"output_tokens"`
	// ReasoningTokens of OutputTokens were reasoning.
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
	// InputByModality splits InputTokens by modality (text, image, audio, video, document), as far as the
	// API does: the input tokens it counts apart for each modality. Tokens of InputTokens that no
	// modality holds are text (an API may count only some modalities apart: Chat Completions reports
	// audio_tokens, and compatible APIs image_tokens, beside the prompt's total).
	InputByModality map[string]int `json:"input_by_modality,omitempty"`
	// CacheReadByModality splits CacheReadTokens by modality, when the API does (priced by the
	// cache_read_<modality> meters).
	CacheReadByModality map[string]int `json:"cache_read_by_modality,omitempty"`
	// ToolUses counts billed uses of built-in tools, by the catalog meter they are priced by
	// (web_search, google_search_queries, ...).
	ToolUses map[string]int `json:"tool_uses,omitempty"`
	// ToolInputTokens of InputTokens were tool prompts the API added (Gemini toolUsePromptTokenCount,
	// Interactions total_tool_use_tokens).
	ToolInputTokens int `json:"tool_input_tokens,omitempty"`
	// OutputByModality splits OutputTokens by modality (text, image, audio, video) as far as the API does;
	// tokens of OutputTokens that no modality holds are text (or reasoning, ReasoningTokens).
	OutputByModality map[string]int `json:"output_by_modality,omitempty"`
	// Units counts billed quantities that are not tokens, by catalog meter name (images_out,
	// video_out_seconds, video_tokens, requests, ...), as the API reported them: exact, the API's own figures.
	Units map[string]Decimal `json:"units,omitempty"`
	// Cost is the charge the API itself reported for the call (resellers such as OpenRouter do), in the
	// API's own figures; nil when it reports none. It is not computed from catalog prices.
	Cost *Cost `json:"cost,omitempty"`
	// Reported says which of the scalar counts the upstream stated: a count it states as 0 is reported (a
	// report of zero), one it leaves out is not and reads 0. A count of a map (CacheWriteTokens,
	// InputByModality, ..., Units) is reported where its key is present, with whatever value. Decoders set
	// it from the wire; a usage a caller makes states what it knows. Encoders write a reported count, 0
	// too, wherever their dialect has a member for it. Merge takes the union of two
	// reports of one call; Sum the intersection (see Sum).
	Reported UsageFields `json:"reported,omitempty"`
	// InputSplit says the dialect states the input apart from the cache counts (Anthropic's input_tokens
	// leaves out cache reads and writes): InputTokens is then the stated uncached input plus the cache
	// counts, and Merge takes each part from the report that states it, where a total stated as one
	// (Chat Completions' prompt_tokens holds its cached tokens) takes the larger total. A basis the
	// decoder states, not a count: encoders do not write it.
	InputSplit bool `json:"input_split,omitempty"`
	// Calls is the number of separate calls a Sum adds up; 0 for the usage of one call, as every decoder
	// gives it. A sum is for showing a merged answer's total: pricing reads the calls' own usages
	// (EmbeddingResponse.Parts), never a sum (pricing.Quantities refuses one).
	Calls int `json:"calls,omitempty"`
	// Unread are the counts the upstream stated that could not be read (UnreadCount): each is left out of
	// the counts above, which are read all the same; a usage with any is partial (UsagePartial). Nil
	// where every count stated was read. Merge keeps those a later report does not read again; Sum takes
	// the union.
	Unread []UnreadCount `json:"unread,omitempty"`
	Extra  Extra         `json:"extra,omitempty"`
	// Marks are what the dialect the usage was read in noted of it that its counts cannot say (a member
	// left out, not a count of 0), for its encoder to write it again as it came: see UsageMarks.
	Marks UsageMarks `json:"marks,omitzero"`
	// Raw is the usage object as the upstream sent it, the bytes the counts were read from, for a ledger
	// to keep the upstream's own figures: set by decoders, never read by encoders, not serialised. Where
	// a stream reports usage in several events, it is the object of the event the usage was last read
	// from (Anthropic: the message_delta's, which carries the final output count and may leave out the
	// input counts message_start gave; Gemini: the last chunk's usageMetadata). Nil where the usage was
	// not read from one JSON object (counts that are members of the body itself, headers) or was made
	// by the caller. It shares the bytes decoded (the body, the event's data), not copied: they are not
	// to be written to.
	Raw json.RawMessage `json:"-"`
}

// Cost is an amount of money as an API reported it.
type Cost struct {
	// Amount is a decimal string, copied as reported.
	Amount string `json:"amount"`
	// Currency is an ISO 4217 code (USD, CNY), or the API's own unit name (credits) when it is not money.
	Currency string `json:"currency"`
}

// EventType names a stream event.
type EventType string

const (
	// EventStart opens the response: Response carries what is known at the start (ID, Model, and
	// where the dialect states them first, Usage and ServiceMode, which stream writers write there).
	EventStart EventType = "start"
	// EventPartStart opens part Index: Part carries its type and what is known before content
	// (tool call ID and Name, server tool name, media type).
	EventPartStart EventType = "part_start"
	// EventDelta adds to part Index.
	EventDelta EventType = "delta"
	// EventPartEnd closes part Index: Part carries the complete part when the dialect sends it.
	EventPartEnd EventType = "part_end"
	// EventUsage reports usage so far; the last one wins.
	EventUsage EventType = "usage"
	// EventEnd closes the response: Response carries StopReason, StopDetail, StopSequence.
	EventEnd EventType = "end"
	// EventError reports an error inside the stream.
	EventError EventType = "error"
	// EventHeartbeat keeps the connection alive and carries nothing: a decoder emits it for its dialect's
	// heartbeat (Anthropic's ping event, a Responses keepalive event, a server-sent-event comment line such
	// as a reseller's processing notice), and an encoder writes its dialect's form (a comment line where
	// the dialect has no heartbeat event of its own; nothing on a stream that has neither).
	EventHeartbeat EventType = "heartbeat"
)

// Event is one step of a streamed response. Parts are opened, filled and closed in Index order; a
// dialect that interleaves parts still gives each its own Index.
type Event struct {
	Type     EventType `json:"type"`
	Index    int       `json:"index,omitempty"`
	Part     *Part     `json:"part,omitempty"`
	Delta    *Delta    `json:"delta,omitempty"`
	Response *Response `json:"response,omitempty"`
	Usage    *Usage    `json:"usage,omitempty"`
	Error    *Error    `json:"error,omitempty"`
}

// HasContent reports whether an event carries content: text, reasoning, a signature, a citation, a tool
// call, a whole part (media, a server tool result, an opaque block). The start, a part opened empty, usage,
// the end, errors and heartbeats do not.
func (e Event) HasContent() bool {
	switch e.Type {
	case EventDelta:
		d := e.Delta
		return d != nil && (d.Text != "" || d.Signature != "" || d.Encrypted != "" || d.Citation != nil)
	case EventPartStart, EventPartEnd:
		p := e.Part
		if p == nil {
			return false
		}
		switch p.Type {
		case PartText, PartRefusal:
			return p.Text != ""
		case PartReasoning:
			return p.Reasoning != nil && (p.Reasoning.Text != "" || p.Reasoning.Encrypted != "") || p.Signature != ""
		case PartToolCall:
			return p.ToolCall != nil && (p.ToolCall.Name != "" || len(p.ToolCall.Arguments) > 0)
		}
		return true
	}
	return false
}

// Delta is content added to a part.
type Delta struct {
	// Text appends to a text, refusal or reasoning part's text, to a tool call's arguments, or to an
	// audio part's transcript (Audio.Transcript).
	Text string `json:"text,omitempty"`
	// Media's Data appends to an audio part's bytes (Media.Data), decoded, and its MIMEType states the
	// part's media type where the part has none yet; valid until the stream's next event. A pointer, so
	// that a delta stays in its allocation size class.
	Media *Media `json:"media,omitempty"`
	// Signature replaces the part's signature.
	Signature string `json:"signature,omitempty"`
	// Encrypted replaces a reasoning part's encrypted reasoning.
	Encrypted string `json:"encrypted,omitempty"`
	// Citation is added to the part's citations.
	Citation *Citation `json:"citation,omitempty"`
}

// ErrorKind classifies an API error the same way for every dialect.
type ErrorKind string

const (
	ErrInvalidRequest ErrorKind = "invalid_request"
	ErrAuthentication ErrorKind = "authentication"
	// ErrPayment: the account cannot pay for the request (HTTP 402, an insufficient balance or an
	// unpaid bill).
	ErrPayment    ErrorKind = "payment"
	ErrPermission ErrorKind = "permission"
	ErrNotFound   ErrorKind = "not_found"
	ErrTooLarge   ErrorKind = "too_large"
	ErrRateLimit  ErrorKind = "rate_limit"
	ErrOverloaded ErrorKind = "overloaded"
	ErrServer     ErrorKind = "server"
	ErrTimeout    ErrorKind = "timeout"
	ErrOther      ErrorKind = "other"
)

// ErrorReason classifies an error more finely than its Kind. A decoder sets it only from what the
// documentation of those who write the dialect's errors names (an error code or type its error page
// lists for the case), or the open source of a relay that writes them; an error it cannot place that way
// has none.
type ErrorReason string

const (
	// ReasonModeration: the input or output was refused by moderation or a safety system; Category is
	// the category the API names, when it names one.
	ReasonModeration ErrorReason = "moderation"
	// ReasonContextLength: the input (with the output asked for) does not fit the model's context.
	ReasonContextLength ErrorReason = "context_length"
	// ReasonUnsupportedTool: the request names a tool the model or endpoint does not take; Tool names it
	// when the API does.
	ReasonUnsupportedTool ErrorReason = "unsupported_tool"
	// ReasonInvalidMessages: the conversation is malformed (a tool result without its call, roles out of
	// order); CallID is the tool call it is about when the API names one.
	ReasonInvalidMessages ErrorReason = "invalid_messages"
	// ReasonMediaFetch: the API could not fetch or read media the request points to by URL.
	ReasonMediaFetch ErrorReason = "media_fetch"
	// ReasonInsufficientBalance: the account's balance or credits do not cover the request.
	ReasonInsufficientBalance ErrorReason = "insufficient_balance"
	// ReasonQuotaExhausted: a usage quota (not a rate) is used up until it resets.
	ReasonQuotaExhausted ErrorReason = "quota_exhausted"
	// ReasonUnsupportedInput: the request carries an input the model or endpoint cannot take (a
	// modality, a media type).
	ReasonUnsupportedInput ErrorReason = "unsupported_input"
	// ReasonModelUnavailable: the model the request names is not served to the caller there (a relay
	// with no channel for it); another target may serve it.
	ReasonModelUnavailable ErrorReason = "model_unavailable"
)

// RateLimitSource says whose limit a rate-limit error is about. A decoder sets it only from what the
// documentation of those who write the dialect's errors names (an error code or member that says which),
// or the open source of a relay that writes them; an error it cannot place that way has none.
type RateLimitSource string

const (
	// RateLimitAccount: a limit of the caller's own account, key, project or endpoint.
	RateLimitAccount RateLimitSource = "account"
	// RateLimitUpstream: a pool the caller shares with others: the provider's capacity, or the upstream
	// provider a router forwarded the request to.
	RateLimitUpstream RateLimitSource = "upstream"
)

// Error is an API error.
type Error struct {
	Kind    ErrorKind `json:"kind"`
	Status  int       `json:"status,omitempty"` // HTTP status, when known
	Message string    `json:"message"`
	// Type is the dialect's own error type, and Code its error code where it has both.
	Type string `json:"type,omitempty"`
	Code string `json:"code,omitempty"`
	// Param is the request field the error is about, in the dialect's own path words, as the API reports it.
	Param string `json:"param,omitempty"`

	// Reason classifies the error more finely, from what the dialect's error writers document (or a
	// relay's source); empty when nothing does.
	Reason ErrorReason `json:"reason,omitempty"`
	// Category is the moderation category the API names (Reason moderation), in its own words.
	Category string `json:"category,omitempty"`
	// Tool is the tool an unsupported_tool error names; CallID the tool call an invalid_messages error
	// names.
	Tool   string `json:"tool,omitempty"`
	CallID string `json:"call_id,omitempty"`
	// RateLimitSource says whose limit a rate-limit error is about, where that is documented (ErrorReason).
	RateLimitSource RateLimitSource `json:"rate_limit_source,omitempty"`
	// Relayed says a relay reports the error as the failure of the upstream it forwarded the request to,
	// where its software marks that: the status and words are the upstream's, and a key, account or
	// limit they speak of is the relay's own with that upstream, not the caller's.
	Relayed bool `json:"relayed,omitempty"`
	// RetryAfter is how long the API asks the client to wait before trying again (a Retry-After header,
	// a rate-limit reset header, or a retry delay in the body), measured from when the response was
	// made; zero when it does not say.
	RetryAfter time.Duration `json:"retry_after,omitempty"`
	// Meta is what the error response's headers said (request id, retry delay, rate limits), where the
	// error came in an HTTP response; zero otherwise.
	Meta Meta `json:"-"`
	// Cause is what kept the error from being read as the API wrote it (its body over the reader's bound,
	// a failed read), where that happened; errors.Is and errors.As see it. Nil when the error was read.
	Cause error `json:"-"`
	// Raw is the error as the upstream sent it, whatever its media type (JSON, plain text, HTML): the
	// body of an error response (or of a 2xx answer that reports an error), or the data of a stream's
	// error event. A body read in full is Raw whole; one over the reader's bound (WithMaxBody) is kept as
	// its head, as many bytes as the bound, and one whose read failed as what was read, both with
	// RawTruncated set and Cause saying why. A body's Raw is the bytes read (or the caller's, decoding a
	// body it holds), not copied; an event's is a copy, the stream's buffers being reused. Nil for an
	// error the library makes (a refusal, a stream cut short), or reads from within a successful answer
	// (a failed job's error in its state) or from a body read as it arrives (ReadAudio), whose bytes are
	// not held.
	Raw []byte `json:"-"`
	// RawTruncated says Raw is only the head of the body: it was over the reader's bound or its read
	// failed.
	RawTruncated bool `json:"-"`

	Origin string `json:"origin,omitempty"`
	// Extra holds what the error said beyond these fields, by dialect (Origin's), then by member name of
	// its error object: a reason, metadata, details, nested errors, as they came. The encoder of that
	// dialect writes them back.
	Extra Extra `json:"extra,omitempty"`
}

func (e *Error) Error() string { return string(e.Kind) + ": " + e.Message }

// Unwrap is the Cause.
func (e *Error) Unwrap() error { return e.Cause }
