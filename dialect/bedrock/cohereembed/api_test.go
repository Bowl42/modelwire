package cohereembed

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

// Through package dialect: the request with an image as a data URI, the records read as they arrive.
func TestAPI(t *testing.T) {
	req, _, err := Embeddings.NewRequest(context.Background(), &neutral.EmbeddingRequest{Model: "cohere.embed-v4:0", Purpose: "query",
		Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{bedrocktest.PNG()}}}}, dialect.WithBaseURL("https://bedrock-runtime.us-east-1.amazonaws.com"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(req.Body)
	if string(body) != `{"input_type":"search_query","images":["data:image/png;base64,iVBORw0KGgo="]}` {
		t.Errorf("%s", body)
	}
	b, err := Embeddings.ReadEmbeddings(&http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(bedrocktest.Read(t, "testdata/response_by_type_kept.json")))})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	n := 0
	for b.Next() {
		n++
	}
	if _, err := b.Response(); err != nil || n != 4 || b.Err() != nil {
		t.Errorf("%d %v %v", n, err, b.Err())
	}
}
