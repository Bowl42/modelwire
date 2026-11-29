package novaembed

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Through package dialect: a deferred request is a StartAsyncInvoke; an InvokeModel answer is read as
// it arrives.
func TestAPI(t *testing.T) {
	req, _, err := Embeddings.NewRequest(context.Background(), &neutral.EmbeddingRequest{Model: model, Purpose: "document", Deferred: true,
		Output: &neutral.Media{URL: "s3://amzn-s3-demo-bucket"}, Inputs: []neutral.EmbeddingInput{{
			Parts: []neutral.Part{{Type: neutral.PartAudio, Media: &neutral.Media{MIMEType: "audio/mpeg", URL: "s3://amzn-s3-demo-bucket/a.mp3"}}},
			Extra: neutral.Extra{Name: {"segmentationConfig": []byte(`{"durationSeconds":10}`)}}}}},
		dialect.WithBaseURL("https://bedrock-runtime.us-east-1.amazonaws.com"))
	if err != nil || req.URL.Path != "/async-invoke" {
		t.Fatalf("%v %v", req, err)
	}
	body, _ := io.ReadAll(req.Body)
	if !bytes.Contains(body, []byte(`"audio":{"format":"mp3","source":{"s3Location":{"uri":"s3://amzn-s3-demo-bucket/a.mp3"}},"segmentationConfig":{"durationSeconds":10}}`)) {
		t.Errorf("%s", body)
	}
	b, err := Embeddings.ReadEmbeddings(&http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(bedrocktest.Read(t, "testdata/sync_response.json")))})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	n := 0
	for b.Next() {
		if b.Vector().Modality != "text" {
			t.Errorf("%+v", b.Vector())
		}
		n++
	}
	if _, err := b.Response(); err != nil || n != 1 || b.Err() != nil {
		t.Errorf("%d %v %v", n, err, b.Err())
	}
}
