package titanembed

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

func answer(body []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body))}
}

// Through package dialect: the request, the records read as they arrive, the passthrough's usage.
func TestAPI(t *testing.T) {
	req, _, err := TextEmbeddings.NewRequest(context.Background(), &neutral.EmbeddingRequest{Model: "amazon.titan-embed-text-v2:0",
		Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}}}}},
		dialect.WithBaseURL("https://bedrock-runtime.us-east-1.amazonaws.com"))
	if err != nil || req.URL.String() != "https://bedrock-runtime.us-east-1.amazonaws.com/model/amazon.titan-embed-text-v2:0/invoke" {
		t.Fatalf("%v %v", req, err)
	}
	b, err := TextEmbeddings.ReadEmbeddings(answer(bedrocktest.Read(t, "testdata/response_v2.json")))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	n := 0
	for b.Next() {
		n++
	}
	r, err := b.Response()
	if b.Err() != nil || err != nil || n != 1 || r.Usage.InputTokens != 9 {
		t.Errorf("%d %+v %v %v", n, r, err, b.Err())
	}
	raw, err := MultimodalEmbeddings.ReadRawResponse(answer(bedrocktest.Read(t, "testdata/mm_response.json")))
	if err != nil || raw.Usage().InputTokens != 9 {
		t.Errorf("%+v %v", raw, err)
	}
}
