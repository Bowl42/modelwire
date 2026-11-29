// Package bedrock holds the codecs of Amazon Bedrock Runtime: bedrock.converse (Converse and
// ConverseStream), bedrock.anthropic_messages (Anthropic Messages bodies on InvokeModel and
// InvokeModelWithResponseStream) and bedrock.openai_chat_completions (Chat Completions bodies on
// InvokeModel), on the base URL https://bedrock-runtime.{region}.amazonaws.com. Bedrock streams are AWS
// event streams (internal/eventstream), not server-sent events. Sources (checked 2026-11-18):
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_Converse.html ,
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_ConverseStream.html ,
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html ,
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModelWithResponseStream.html ,
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-anthropic-claude-messages.html .
package bedrock
