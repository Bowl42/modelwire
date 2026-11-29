package apierror

import (
	"strings"

	"github.com/Bowl42/modelwire/neutral"
)

// Volcano Engine Ark's error codes, read from https://docs.volcengine.com/docs/zh/ark/error-codes.md
// (checked 2026-11-18; the reason and rate-limit-source codes 2026-11-20; InvalidParameter and the
// SensitiveContentDetected codes again 2026-11-27). Every Ark inference API writes them in this shape,
// {"error": {"code", "message", "param", "type"}}, the chat and responses APIs served under the OpenAI
// dialects too; a failed task's error object carries the same codes. By code as that table lists it:
//   - moderation: SensitiveContentDetected, the Input/Output Text, Image, Video and Audio
//     SensitiveContentDetected codes and the Input/Output Text and Image RiskDetection codes, with their
//     listed sub-codes (.SevereViolation, .Violence, .PolicyViolation, .PrivacyInformation, .DeepFake);
//     Category is the code;
//   - context_length: OutofContextError (text and image tokens over the model's context length);
//   - invalid_messages: InvalidArgumentError (a message in messages without a role);
//   - insufficient_balance: AccountOverdueError (balance below zero) and OperationDenied.ServiceOverdue
//     (an overdue bill), both of kind payment;
//   - quota_exhausted: AccountQuotaExceeded, ModelAccountTpdRateLimitExceeded (the daily token quota),
//     SetLimitExceeded (a usage cap the account set), QuotaExceeded.DoubaoSearchFreeQuotaExceeded and
//     QuotaExceeded.AgentPlanQuotaExceeded; the bare QuotaExceeded is listed both for a used-up quota and
//     for too many queued tasks, so it has no reason;
//   - RateLimitSource account: the endpoint's RPM, TPM and Flex TPM limits
//     (RateLimitExceeded.Endpoint*Exceeded), the account's per-model RPM, TPM, Flex TPM, IPM and
//     concurrency limits (ModelAccount*Exceeded), its per-API RPM (APIAccountRpmRateLimitExceeded) and
//     AccountRateLimitExceeded; upstream: ServerOverloaded (the service's resources are short);
//   - kind invalid_request where no status tells (a task's error, an error event): InvalidParameter and
//     its sub-codes, every row of them 400.

// arkModerated are the codes, without their listed sub-codes, of content the safety systems refused.
var arkModerated = map[string]bool{
	"SensitiveContentDetected":            true,
	"InputTextSensitiveContentDetected":   true,
	"InputImageSensitiveContentDetected":  true,
	"InputVideoSensitiveContentDetected":  true,
	"InputAudioSensitiveContentDetected":  true,
	"OutputTextSensitiveContentDetected":  true,
	"OutputImageSensitiveContentDetected": true,
	"OutputVideoSensitiveContentDetected": true,
	"OutputAudioSensitiveContentDetected": true,
	"InputTextRiskDetection":              true,
	"InputImageRiskDetection":             true,
	"OutputTextRiskDetection":             true,
	"OutputImageRiskDetection":            true,
}

// arkReasons are the other codes that name a reason.
var arkReasons = map[string]neutral.ErrorReason{
	"OutofContextError":                           neutral.ReasonContextLength,
	"InvalidArgumentError":                        neutral.ReasonInvalidMessages,
	"AccountOverdueError":                         neutral.ReasonInsufficientBalance,
	"OperationDenied.ServiceOverdue":              neutral.ReasonInsufficientBalance,
	"AccountQuotaExceeded":                        neutral.ReasonQuotaExhausted,
	"ModelAccountTpdRateLimitExceeded":            neutral.ReasonQuotaExhausted,
	"SetLimitExceeded":                            neutral.ReasonQuotaExhausted,
	"QuotaExceeded.DoubaoSearchFreeQuotaExceeded": neutral.ReasonQuotaExhausted,
	"QuotaExceeded.AgentPlanQuotaExceeded":        neutral.ReasonQuotaExhausted,
}

// arkSources are the rate-limit codes that say whose limit ran out.
var arkSources = map[string]neutral.RateLimitSource{
	"RateLimitExceeded.EndpointRPMExceeded":       neutral.RateLimitAccount,
	"RateLimitExceeded.EndpointTPMExceeded":       neutral.RateLimitAccount,
	"RateLimitExceeded.EndpointFlexTPMExceeded":   neutral.RateLimitAccount,
	"ModelAccountRpmRateLimitExceeded":            neutral.RateLimitAccount,
	"ModelAccountTpmRateLimitExceeded":            neutral.RateLimitAccount,
	"ModelAccountFlexTpmRateLimitExceeded":        neutral.RateLimitAccount,
	"ModelAccountIpmRateLimitExceeded":            neutral.RateLimitAccount,
	"ModelAccountConcurrentRequestsLimitExceeded": neutral.RateLimitAccount,
	"APIAccountRpmRateLimitExceeded":              neutral.RateLimitAccount,
	"AccountRateLimitExceeded":                    neutral.RateLimitAccount,
	"ServerOverloaded":                            neutral.RateLimitUpstream,
}

// ark adds the reason, category, rate-limit source and kind an Ark code names.
func ark(e *neutral.Error) {
	base, _, _ := strings.Cut(e.Code, ".")
	switch r, ok := arkReasons[e.Code]; {
	case arkModerated[base]:
		e.Reason, e.Category = neutral.ReasonModeration, e.Code
	case ok:
		e.Reason = r
		if r == neutral.ReasonInsufficientBalance {
			e.Kind = neutral.ErrPayment
		}
	}
	if s, ok := arkSources[e.Code]; ok {
		e.RateLimitSource = s
	}
	if base == "InvalidParameter" && e.Kind == neutral.ErrOther {
		e.Kind = neutral.ErrInvalidRequest
	}
}
