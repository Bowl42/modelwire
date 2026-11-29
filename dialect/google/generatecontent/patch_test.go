package generatecontent

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

func TestPassthrough(t *testing.T) {
	dialecttest.PatchedBody(t, codec{}, dialecttest.Read(t, "testdata/response.json"))
	for _, f := range []string{"stream.sse", "stream_grounding.sse"} {
		t.Run(f, func(t *testing.T) { dialecttest.PatchedStream(t, codec{}, dialecttest.Read(t, "testdata/"+f)) })
	}
}

// Without alt=sse the stream is one JSON array of the same chunks; it decodes as the server-sent events do.
func TestStreamAsJSONArray(t *testing.T) {
	stream := dialecttest.Read(t, "testdata/stream.sse")
	r := sse.NewReader(bytes.NewReader(stream), wire.Buffers{})
	var arr bytes.Buffer
	arr.WriteString("[")
	for i := 0; ; i++ {
		ev, err := r.Next()
		if err != nil {
			break
		}
		if i > 0 {
			arr.WriteString(",\r\n")
		}
		arr.Write(ev.Data)
	}
	arr.WriteString("]")
	want := dialecttest.Accumulate(t, dialecttest.Events(t, codec{}, bytes.NewReader(stream)))
	got := dialecttest.Accumulate(t, dialecttest.Events(t, codec{}, bytes.NewReader(arr.Bytes())))
	if !dialecttest.Same(want, got) {
		t.Errorf("the array stream decodes otherwise")
	}
	// a cut array is a truncation
	dialecttest.Truncated(t, codec{}, arr.Bytes()[:arr.Len()/2])

	// the encoder writes the array form when asked, heartbeats as line ends
	var out bytes.Buffer
	enc := codec{}.NewEventEncoder(&out, wire.ResponseOptions{}, wire.StreamDescriptor{Requested: neutral.FramingJSONArray, Resolved: neutral.FramingJSONArray})
	for i, e := range dialecttest.Events(t, codec{}, bytes.NewReader(stream)) {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			_ = enc.Write(neutral.Event{Type: neutral.EventHeartbeat})
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if b := bytes.TrimSpace(out.Bytes()); !bytes.HasPrefix(b, []byte("[{")) || !bytes.HasSuffix(b, []byte("}]")) {
		t.Errorf("not one JSON array:\n%s", out.Bytes())
	}
	if again := dialecttest.Accumulate(t, dialecttest.Events(t, codec{}, &out)); !dialecttest.Same(want, again) {
		t.Errorf("the array the encoder wrote decodes otherwise")
	}
}
