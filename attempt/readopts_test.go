package attempt_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/attempt"
	"github.com/Bowl42/modelwire/dialect"
)

// The options of the way the answer is read are those it is read with: a whole answer asked for that
// came as a stream is read with StreamOpts, its store untouched where they have none.
func TestReadOptsByWayRead(t *testing.T) {
	long := strings.Repeat("x", 200)
	big := "data: " + strings.Replace(chatChunk, `"Hi"`, `"`+long+`"`, 1) + "\n\n"
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sse") != "" {
			sse(w, big, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, strings.Replace(chatBody, `"hi"`, `"`+strings.Repeat("y", 4<<10)+`"`, 1))
	})
	large := []dialect.ReadOption{dialect.WithLargeEvents(failingStore{}, 100, 50)}
	whole := attempt.Request{Path: "chat/completions?sse=1", Body: []byte(`{"model":"m"}`), ReadAs: attempt.ReadWholeByContentType}

	// one set of options for both: the whole answer's store is used on the stream
	rec := drain(attempt.Send(context.Background(), tg, whole, attempt.Limits{}, large...))
	local(t, rec, attempt.BadResponse, attempt.PhaseRead, "spill")

	// apart: the stream is read with its own (none), and completes
	whole.WholeOpts, whole.StreamOpts = large, []dialect.ReadOption{}
	if rec := drain(attempt.Send(context.Background(), tg, whole, attempt.Limits{})); rec.Outcome != attempt.Completed || !rec.Streamed {
		t.Fatalf("stream options: %s %v", rec.Outcome, rec.Cause)
	}
	// and a whole answer with its own
	whole.Path = "chat/completions"
	rec = drain(attempt.Send(context.Background(), tg, whole, attempt.Limits{}))
	local(t, rec, attempt.BadResponse, attempt.PhaseRead, "spill")

	// nil is Send's
	whole.WholeOpts = nil
	if rec := drain(attempt.Send(context.Background(), tg, whole, attempt.Limits{})); rec.Outcome != attempt.Completed || rec.Streamed {
		t.Fatalf("Send's options: %s %v", rec.Outcome, rec.Cause)
	}
}
