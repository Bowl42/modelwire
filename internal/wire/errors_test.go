package wire

import (
	"net/http"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/neutral"
)

func TestKindOfPaymentStatus(t *testing.T) {
	if k := KindOfStatus(402); k != neutral.ErrPayment {
		t.Error(k)
	}
}

// Retry-After as RFC 9110 section 10.2.3 writes it: seconds, or an HTTP date (its example), measured from
// the response's Date.
func TestRetryAfter(t *testing.T) {
	for _, c := range []struct {
		h    http.Header
		want time.Duration
	}{
		{http.Header{"Retry-After": {"120"}}, 120 * time.Second},
		{http.Header{"Retry-After": {"Fri, 31 Dec 1999 23:59:59 GMT"}, "Date": {"Fri, 31 Dec 1999 23:58:59 GMT"}}, time.Minute},
		{http.Header{"Retry-After": {"Fri, 31 Dec 1999 23:59:59 GMT"}, "Date": {"Sat, 01 Jan 2000 00:00:00 GMT"}}, 0},
		{http.Header{"Retry-After": {"soon"}}, 0},
		{nil, 0},
	} {
		if got := RetryAfter(c.h); got != c.want {
			t.Errorf("%v: %v, want %v", c.h, got, c.want)
		}
	}
}

func TestExtendError(t *testing.T) {
	w := JSONError(403, []byte(`{"type":"error","error":{"type":"permission_error","message":"no"},"request_id":"req_1"}`))
	if err := ExtendError(w, map[string]any{"reason": "moderation", "category": "violence"}); err != nil {
		t.Fatal(err)
	}
	same(t, "wrapped", []byte(`{"type":"error","error":{"type":"permission_error","message":"no",`+
		`"reason":"moderation","category":"violence"},"request_id":"req_1"}`), w.Body)
	w = JSONError(400, []byte(`{"request_id":"r","code":"InvalidParameter","message":"m"}`))
	if err := ExtendError(w, map[string]any{"reason": "context_length"}); err != nil {
		t.Fatal(err)
	}
	same(t, "bare", []byte(`{"request_id":"r","code":"InvalidParameter","message":"m","reason":"context_length"}`), w.Body)
	if ExtendError(JSONError(500, []byte("oops")), map[string]any{"a": 1}) == nil {
		t.Error("a body that is not an object was extended")
	}
}

func TestKeptMembers(t *testing.T) {
	e := &neutral.Error{Origin: "d"}
	KeepMembers(e, []byte(`{"type":"t","metadata":{"a":1}}`), "", "type")
	KeepMembers(e, []byte(`{"error":{},"request_id":"r"}`), BodyMember, "error")
	if m := KeptMembers(e, "d", ""); len(m) != 1 || string(m["metadata"]) != `{"a":1}` {
		t.Errorf("%v", m)
	}
	if m := KeptMembers(e, "d", BodyMember); len(m) != 1 || string(m["request_id"]) != `"r"` {
		t.Errorf("%v", m)
	}
	if KeptMembers(e, "other", "") != nil {
		t.Error("kept members given to another dialect")
	}
}

func same(t *testing.T, what string, want, got []byte) {
	t.Helper()
	if !JSONEqual(want, got) {
		t.Errorf("%s: got %s, want %s", what, got, want)
	}
}
