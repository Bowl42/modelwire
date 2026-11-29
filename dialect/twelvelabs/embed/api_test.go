package embed

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// Through package dialect: a deferred request is a task, polled at its id; an answer is read as it
// arrives.
func TestAPI(t *testing.T) {
	base := dialect.WithBaseURL("https://api.twelvelabs.io/v1.3")
	req, _, err := Embeddings.NewRequest(context.Background(), &neutral.EmbeddingRequest{Model: "marengo3.5", Deferred: true,
		Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartAudio, Media: &neutral.Media{URL: "https://user-bucket.com/audio/a.wav"}}}}}}, base)
	if err != nil || req.URL.Path != "/v1.3/embed-v2/tasks" || req.Method != http.MethodPost {
		t.Fatalf("%v %v", req, err)
	}
	body, _ := io.ReadAll(req.Body)
	if string(body) != `{"input_type":"audio","model_name":"marengo3.5","audio":{"media_source":{"url":"https://user-bucket.com/audio/a.wav"}}}` {
		t.Errorf("%s", body)
	}
	poll, err := Embeddings.NewPoll(context.Background(), "64f8d2c7e4a1b37f8a9c5d12", base)
	if err != nil || poll.Method != http.MethodGet || poll.URL.Path != "/v1.3/embed-v2/tasks/64f8d2c7e4a1b37f8a9c5d12" {
		t.Fatalf("%v %v", poll, err)
	}
	b, err := Embeddings.ReadEmbeddings(&http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(read(t, "get_01_task_completed_with_results.response.json")))})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	n := 0
	for b.Next() {
		if b.Vector().Input != 0 || b.Vector().Type != neutral.VectorFloat {
			t.Errorf("%+v", b.Vector())
		}
		n++
	}
	r, err := b.Response()
	if err != nil || n == 0 || b.Err() != nil || r.Job == nil || r.Job.Status != neutral.JobCompleted {
		t.Errorf("%d %+v %v %v", n, r, err, b.Err())
	}
}
