package responses

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
)

func TestPassthrough(t *testing.T) {
	dialecttest.PatchedBody(t, codec{}, dialecttest.Read(t, "testdata/response.json"))
	dialecttest.PatchedStream(t, codec{}, dialecttest.Read(t, "testdata/stream.sse"))
}
