package attempt_test

import (
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
	"github.com/Bowl42/modelwire/neutral"
)

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		e     neutral.Error
		class attempt.Class
		basis attempt.Basis
		fault attempt.Fault
		retry attempt.Retryable
	}{
		{neutral.Error{Kind: neutral.ErrInvalidRequest, Status: 400, Reason: neutral.ReasonModeration}, attempt.ClassContentRejected, attempt.BasisCode, attempt.FaultContent, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrOther, Status: 200, Reason: neutral.ReasonModeration}, attempt.ClassContentRejected, attempt.BasisCode, attempt.FaultContent, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrInvalidRequest, Status: 400, Reason: neutral.ReasonContextLength}, attempt.ClassContextLength, attempt.BasisCode, attempt.FaultRequest, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrOther, Status: 413}, attempt.ClassTooLarge, attempt.BasisStatus, attempt.FaultRequest, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrTooLarge, Status: 413}, attempt.ClassTooLarge, attempt.BasisStatus, attempt.FaultRequest, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrInvalidRequest, Status: 400}, attempt.ClassInvalidRequest, attempt.BasisStatus, attempt.FaultRequest, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrAuthentication, Status: 401}, attempt.ClassAuthentication, attempt.BasisStatus, attempt.FaultCredential, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrPermission, Status: 403}, attempt.ClassPermission, attempt.BasisStatus, attempt.FaultCredential, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrNotFound, Status: 404}, attempt.ClassModelUnavailable, attempt.BasisStatus, attempt.FaultTarget, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrInvalidRequest, Status: 400, Reason: neutral.ReasonInsufficientBalance}, attempt.ClassPayment, attempt.BasisCode, attempt.FaultAccount, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrPayment, Status: 402}, attempt.ClassPayment, attempt.BasisStatus, attempt.FaultAccount, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrRateLimit, Status: 429, Reason: neutral.ReasonQuotaExhausted}, attempt.ClassQuotaExhausted, attempt.BasisCode, attempt.FaultAccount, attempt.RetryUnknown},
		{neutral.Error{Kind: neutral.ErrRateLimit, Status: 429, Reason: neutral.ReasonQuotaExhausted, RetryAfter: time.Hour}, attempt.ClassQuotaExhausted, attempt.BasisCode, attempt.FaultAccount, attempt.RetryLater},
		{neutral.Error{Kind: neutral.ErrRateLimit, Status: 429}, attempt.ClassRateLimit, attempt.BasisStatus, attempt.FaultUnknown, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrRateLimit, Status: 429, RateLimitSource: neutral.RateLimitAccount, Meta: neutral.Meta{RetryAfter: time.Second}}, attempt.ClassRateLimit, attempt.BasisStatus, attempt.FaultAccount, attempt.RetryLater},
		{neutral.Error{Kind: neutral.ErrRateLimit, Status: 429, RateLimitSource: neutral.RateLimitUpstream}, attempt.ClassRateLimit, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrOverloaded, Status: 529}, attempt.ClassOverloaded, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrOverloaded, Status: 200}, attempt.ClassOverloaded, attempt.BasisCode, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrServer, Status: 500}, attempt.ClassServer, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrOther, Status: 502}, attempt.ClassServer, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrTimeout, Status: 504}, attempt.ClassTimeout, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrOther, Status: 418}, attempt.ClassOther, "", attempt.FaultUnknown, attempt.RetryUnknown},
		// the error's own Kind wins over its status, whichever way round
		{neutral.Error{Kind: neutral.ErrPayment, Status: 401}, attempt.ClassPayment, attempt.BasisCode, attempt.FaultAccount, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrOverloaded, Status: 429}, attempt.ClassOverloaded, attempt.BasisCode, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrInvalidRequest, Status: 413}, attempt.ClassInvalidRequest, attempt.BasisCode, attempt.FaultRequest, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrRateLimit, Status: 403}, attempt.ClassRateLimit, attempt.BasisCode, attempt.FaultUnknown, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrOther, Status: 200}, attempt.ClassOther, "", attempt.FaultUnknown, attempt.RetryUnknown},
		{neutral.Error{Status: 503}, attempt.ClassOverloaded, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrOverloaded, Status: 503, Reason: neutral.ReasonModelUnavailable}, attempt.ClassModelUnavailable, attempt.BasisCode, attempt.FaultTarget, attempt.RetryCannot},
		// a relay's upstream failure: the key and account are the relay's
		{neutral.Error{Kind: neutral.ErrAuthentication, Status: 401, Relayed: true}, attempt.ClassAuthentication, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrPayment, Status: 402, Relayed: true}, attempt.ClassPayment, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrRateLimit, Status: 429, RateLimitSource: neutral.RateLimitUpstream, Relayed: true}, attempt.ClassRateLimit, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrRateLimit, Status: 429, RateLimitSource: neutral.RateLimitAccount, Relayed: true}, attempt.ClassRateLimit, attempt.BasisStatus, attempt.FaultUpstream, attempt.RetryCan},
		{neutral.Error{Kind: neutral.ErrInvalidRequest, Status: 400, Relayed: true}, attempt.ClassInvalidRequest, attempt.BasisStatus, attempt.FaultRequest, attempt.RetryCannot},
		{neutral.Error{Kind: neutral.ErrInvalidRequest, Status: 400, Reason: neutral.ReasonModeration, Relayed: true}, attempt.ClassContentRejected, attempt.BasisCode, attempt.FaultContent, attempt.RetryCannot},
	} {
		v := attempt.Classify(&c.e)
		if v.Class != c.class || v.Basis != c.basis || v.Fault != c.fault || v.Retry != c.retry {
			t.Errorf("%+v: got %q %q %q %q, want %q %q %q %q", c.e, v.Class, v.Basis, v.Fault, v.Retry, c.class, c.basis, c.fault, c.retry)
		}
	}
}
