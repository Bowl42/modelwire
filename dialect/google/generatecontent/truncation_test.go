package generatecontent

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
)

func TestTruncation(t *testing.T) {
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"testdata/stream.sse", "testdata/stream_grounding.sse"} {
		stream := dialecttest.Read(t, f)
		dialecttest.Events(t, c, bytes.NewReader(stream)) // whole: a clean end
		for _, cut := range dialecttest.Cuts(stream, 3)[0:] {
			dialecttest.Truncated(t, c, cut)
		}
		dialecttest.Truncated(t, c, nil)
	}
}

func TestRaw(t *testing.T) {
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	d := c.NewEventDecoder(bytes.NewReader(dialecttest.Read(t, "testdata/stream.sse")), wire.StreamContext{})
	if _, err := d.Next(); err != nil {
		t.Fatal(err)
	}
	if raw := d.Raw(); raw.Name != "" || !strings.HasPrefix(string(raw.Data), "{") {
		t.Errorf("raw event %q %s", raw.Name, raw.Data)
	}
}
