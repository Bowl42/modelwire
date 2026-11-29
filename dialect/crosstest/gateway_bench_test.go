package crosstest

import (
	"bytes"
	"io"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/patch"
)

// A gateway forwarding an Anthropic Messages stream of 1000 text deltas to its caller, end to end through
// ReadRaw: the patch built for each request (the served model, and the gateway's other edits), or
// compiled once per route and bound to each request's model (Patch.WithModel); the read buffer allocated
// per stream, or lent by a pool (WithBufferPool).

// gatewayEdits are a gateway's request-independent edits.
var gatewayEdits = []patch.Option{
	patch.Delete(patch.Usage, "service_tier"),
	patch.Rename(patch.Response, "container", "x_container"),
	patch.Set(patch.Response, "x_gateway", []byte(`"gw-1"`)),
}

// gatewayStream is an Anthropic stream with n text deltas.
func gatewayStream(t testing.TB, n int) []byte {
	var b bytes.Buffer
	b.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_01S\",\"type\":\"message\",\"role\":\"assistant\"," +
		"\"model\":\"claude-opus-5-5\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":25," +
		"\"cache_creation_input_tokens\":0,\"cache_read_input_tokens\":10,\"output_tokens\":1}}}\n\n")
	b.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
	words := []string{"The", " quick", " brown", " fox", " jumps", " over", " the", " lazy", " dog", "."}
	for i := range n {
		b.WriteString("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"")
		b.WriteString(words[i%len(words)])
		b.WriteString("\"}}\n\n")
	}
	b.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	b.WriteString("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null}," +
		"\"usage\":{\"output_tokens\":1000}}\n\n")
	b.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	return b.Bytes()
}

// forward reads a stream with the options given and writes it to io.Discard, adding the charge to the
// final usage, as a gateway does.
func forward(a *dialect.Chat, up *replay, opts ...dialect.ReadOption) error {
	raw := a.ReadRaw(up.next(), opts...)
	defer raw.Close()
	w := a.NewRawWriter(io.Discard)
	for raw.Next() {
		if raw.Facts().FinalUsage {
			if err := raw.AddUsage(charge); err != nil {
				return err
			}
		}
		if err := w.Write(raw.Event()); err != nil {
			return err
		}
	}
	return raw.Err()
}

// sizedPool is a BufferPool of buffers by size class (powers of two), as a gateway would keep one: a
// bounded free list per class, so that neither Get nor Put allocates once it is warm.
type sizedPool struct{ classes [32]chan []byte }

func newSizedPool() *sizedPool {
	p := &sizedPool{}
	for i := range p.classes {
		p.classes[i] = make(chan []byte, 64)
	}
	return p
}

func (p *sizedPool) Get(n int) []byte {
	c := sizeClass(n)
	select {
	case b := <-p.classes[c]:
		return b[:n]
	default:
		return make([]byte, n, 1<<c)
	}
}

func (p *sizedPool) Put(b []byte) {
	if c := sizeClass(cap(b)); 1<<c == cap(b) {
		select {
		case p.classes[c] <- b[:0]:
		default:
		}
	}
}

// sizeClass is the smallest power of two at least n.
func sizeClass(n int) int {
	c := 0
	for 1<<c < n {
		c++
	}
	return c
}

func BenchmarkGatewayPassthrough(b *testing.B) {
	a := chatAPI(b, "anthropic.messages")
	stream := gatewayStream(b, 1000)
	up := newReplay(stream)
	route := patch.New(gatewayEdits...)
	pool := newSizedPool()
	run := func(b *testing.B, f func() error) {
		b.SetBytes(int64(len(stream)))
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := f(); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Run("bare", func(b *testing.B) {
		run(b, func() error { return forward(a, up) })
	})
	b.Run("patch-per-request", func(b *testing.B) {
		run(b, func() error {
			return forward(a, up, dialect.WithPatch(patch.New(append([]patch.Option{patch.Model("served-model")}, gatewayEdits...)...)))
		})
	})
	b.Run("patch-reused", func(b *testing.B) {
		run(b, func() error { return forward(a, up, dialect.WithPatch(route.WithModel("served-model"))) })
	})
	b.Run("patch-reused-pooled", func(b *testing.B) {
		run(b, func() error {
			return forward(a, up, dialect.WithPatch(route.WithModel("served-model")), dialect.WithBufferPool(pool))
		})
	})
}

// The buffer a pool lends a stream comes back to it once the stream gives it up, and the stream reads
// nothing from it after: every buffer got is put back once, by the end of the stream or at Close, and the
// stream's events are as they are without the pool.
func TestBufferPool(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	stream := gatewayStream(t, 300)
	for _, c := range []struct {
		what  string
		input []byte
		close bool // closed before its end
	}{
		{"to its end", stream, false},
		{"closed early", stream, true},
		{"cut", stream[:len(stream)-30], false},
		// an event over the starting buffer: the pool lends a larger one and takes the outgrown one back
		{"a large event", insertEvents(stream, 5, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,"+
			"\"delta\":{\"type\":\"text_delta\",\"text\":\""+string(bytes.Repeat([]byte("x"), 40<<10))+"\"}}\n\n"), false},
	} {
		p := &countingPool{out: map[*byte]bool{}}
		want, _, _, werr := rawRead(a, c.input, benchPatch)
		got, _, _, err := rawRead(a, c.input, benchPatch, dialect.WithBufferPool(p))
		if !bytes.Equal(got, want) || (err == nil) != (werr == nil) {
			t.Errorf("%s: the stream read with a pool differs (%v, %v)", c.what, err, werr)
		}
		raw := a.ReadRaw(upstream(c.input), dialect.WithBufferPool(p))
		n := 0
		for raw.Next() {
			if n++; c.close && n == 10 {
				break
			}
		}
		if !c.close && len(p.out) > 0 {
			t.Errorf("%s: %d buffers not given back at the end of the stream", c.what, len(p.out))
		}
		raw.Close()
		raw.Close()
		if len(p.out) > 0 || p.gets == 0 || p.gets != p.puts {
			t.Errorf("%s: %d got, %d put, %d out", c.what, p.gets, p.puts, len(p.out))
		}
	}
}

// countingPool lends new buffers and checks that each comes back once; one given back is overwritten.
type countingPool struct {
	out        map[*byte]bool
	gets, puts int
}

func (p *countingPool) Get(n int) []byte {
	b := make([]byte, n)
	p.out[&b[:1][0]] = true
	p.gets++
	return b
}

func (p *countingPool) Put(b []byte) {
	k := &b[:1][0]
	if !p.out[k] {
		panic("a buffer put back that is not out")
	}
	delete(p.out, k)
	p.puts++
	for i := range b[:cap(b)] { // a stream that read it after would forward this
		b[:cap(b)][i] = '#'
	}
}

var _ wire.BufferPool = (*countingPool)(nil)

// Every framing's reader takes its buffer from the pool and gives it back: server-sent events, AWS event
// stream frames, Bedrock's chunk events, Gemini's frames.
func TestBufferPoolFramings(t *testing.T) {
	for _, name := range []string{"openai.chat_completions", "bedrock.converse", "bedrock.anthropic_messages", "google.generate_content"} {
		d := byName(t, name)
		a := chatAPI(t, name)
		stream := lengthen(t, d.c.(wire.Patcher), streamBytes(t, d.chatDialect.streams[0]), 200)
		want, _, _, err := rawRead(a, stream, benchPatch)
		if err != nil {
			t.Fatal(err)
		}
		p := &countingPool{out: map[*byte]bool{}}
		got, _, _, err := rawRead(a, stream, benchPatch, dialect.WithBufferPool(p))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: the stream read with a pool differs (%v)", name, err)
		}
		raw := a.ReadRaw(upstream(stream), dialect.WithBufferPool(p))
		for n := 0; n < 5 && raw.Next(); n++ {
		}
		raw.Close()
		if len(p.out) > 0 || p.gets == 0 || p.gets != p.puts {
			t.Errorf("%s: %d got, %d put, %d out", name, p.gets, p.puts, len(p.out))
		}
	}
}
