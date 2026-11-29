package anthropic

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
)

func TestPassthrough(t *testing.T) {
	c := codec{}
	dialecttest.PatchedBody(t, c, dialecttest.Read(t, "testdata/response.json"))
	dialecttest.PatchedStream(t, c, dialecttest.Read(t, "testdata/stream.sse"))
}
