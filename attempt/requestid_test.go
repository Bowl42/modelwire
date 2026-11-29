package attempt_test

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/attempt"
)

// A router's or relay's request id is read where the dialect's own header is absent; the dialect's wins.
func TestRequestIDOfRouters(t *testing.T) {
	handler := func(h map[string]string, status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for k, v := range h {
				w.Header().Set(k, v)
			}
			if status != 200 {
				w.WriteHeader(status)
				io.WriteString(w, `{"error":{"message":"m","type":"new_api_error","code":"model_not_found"}}`)
				return
			}
			sse(w, chatStream)
		}
	}
	for _, c := range []struct {
		name    string
		headers map[string]string
		status  int
		ids     []string
		want    string
	}{
		{"openrouter", map[string]string{"X-Generation-Id": "gen-1"}, 200, nil, "gen-1"},
		{"relay", map[string]string{"X-Oneapi-Request-Id": "r-1"}, 503, nil, "r-1"},
		{"dialect first on an error", map[string]string{"X-Request-Id": "req-1", "X-Oneapi-Request-Id": "r-1"}, 503, nil, "req-1"},
		{"dialect first", map[string]string{"X-Request-Id": "req-1", "X-Generation-Id": "gen-1"}, 200, nil, "req-1"},
		{"none asked", map[string]string{"X-Generation-Id": "gen-1"}, 200, []string{}, ""},
		{"own list", map[string]string{"X-Trace": "t-1", "X-Generation-Id": "gen-1"}, 200, []string{"X-Trace"}, "t-1"},
	} {
		tg := serve(t, chatName, handler(c.headers, c.status))
		tg.RequestIDHeaders = c.ids
		rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}))
		if rec.Meta.RequestID != c.want {
			t.Errorf("%s: %q", c.name, rec.Meta.RequestID)
		}
		if c.status != 200 && (rec.Error.Meta.RequestID != c.want || rec.Class != attempt.ClassModelUnavailable || rec.Fault != attempt.FaultTarget) {
			t.Errorf("%s: %+v", c.name, rec)
		}
	}
}
