package dialect_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/responses"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/patch"
)

// Every codec that reads a body through an io.ReaderAt reads what its Peek reads from the same bytes,
// refusals included.
func TestPeekAtAsPeek(t *testing.T) {
	bodies := []string{
		`{"model":"m-1","stream":true,"messages":[]}`,
		`{"stream":false,"input":"x","model":"a\"b"}`,
		`{"model":null,"stream":null}`,
		`{"model":"m","model":"n"}`,
		`{"stream":true,"stream":false}`,
		`{"mod\u0065l":"m"}`,
		`{"model":1}`,
		`{"stream":"yes","model":"m"}`,
		`{"model":"m",`,
		`[1]`,
		`{"model":"` + strings.Repeat("é", 10) + `","x":{"y":["` + strings.Repeat(`\\\"`, 50000) + `"]}}`,
	}
	n := 0
	for _, name := range dialect.Names() {
		pa, err := wire.CodecOf[wire.PeekerAt](name)
		if err != nil {
			continue
		}
		n++
		c, err := wire.CodecOf[interface {
			Peek(*wire.Inbound) (wire.Peek, error)
		}](name)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bodies {
			want, werr := c.Peek(&wire.Inbound{Body: []byte(b)})
			got, err := pa.PeekAt(strings.NewReader(b), int64(len(b)))
			if fmt.Sprint(got) != fmt.Sprint(want) || (err == nil) != (werr == nil) {
				t.Errorf("%s %.40s: PeekAt %+v %v, Peek %+v %v", name, b, got, err, want, werr)
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d codecs read bodies through an io.ReaderAt", n)
	}
	for _, name := range []string{anthropic.Name, chat.Name, responses.Name} {
		if _, err := wire.CodecOf[wire.PeekerAt](name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A body patched through an io.ReaderAt is the body patched in memory, byte for byte, whatever the patch
// (model, member edits, echoed reasoning) and whatever the body.
func TestPatchRequestAtAsPatchRequest(t *testing.T) {
	bodies := []string{
		`{"model":"gpt-x","messages":[],"user":"u","metadata":{"a":1}}`,
		`{"user":"u","model":"m"}`,
		`{"user":"u"}`,
		`{ "a" : 1 , "user" : 2 , "b" : 3 }`,
		`{"model":"gpt-y","metadata":{}}`,
		`{"store":true,"user":1,"model":"x"}`,
		`{}`,
		`{"model":"m","model":"n"}`,
		`{"model":"m",`,
		`{"model":"m","messages":[{"role":"user","content":"hi","reasoning":"not an assistant's"},` +
			`{"role":"assistant","content":"a","reasoning_details":[{"type":"reasoning.text","text":"step 1. "},` +
			`{"type":"reasoning.encrypted","data":"x"},{"type":"reasoning.text","text":"step \"2\""}],"reasoning":"other"},` +
			`{"role":"assistant","reasoning":"plain"},{"role":"assistant","reasoning_content":"kept","reasoning":"r"},` +
			`"not an object",{"role":"assistant","reasoning":7,"reasoning":"second"}]}`,
	}
	patches := []*patch.Patch{
		patch.New(patch.Model("gpt-y")),
		patch.New(patch.Model("m")),
		patch.New(patch.Model("gpt-y"), patch.Delete(patch.Request, "user"), patch.Rename(patch.Request, "metadata", "meta"),
			patch.Set(patch.Request, "store", []byte(`false`))),
		patch.New(patch.Delete(patch.Request, "model"), patch.Delete(patch.Request, "messages")),
		patch.New(patch.Model("served"), patch.EchoReasoning()),
	}
	for _, b := range bodies {
		for i, p := range patches {
			want, werr := p.Request(chat.Completions, "application/json", []byte(b))
			got, err := p.RequestAt(chat.Completions, "application/json", strings.NewReader(b), int64(len(b)))
			if (err == nil) != (werr == nil) {
				t.Errorf("patch %d %s: %v, in memory %v", i, b, err, werr)
				continue
			}
			if err != nil {
				continue
			}
			w, _ := want.AppendTo(nil)
			g, gerr := got.AppendTo(nil)
			r, _ := io.ReadAll(got.Reader())
			if gerr != nil || string(g) != string(w) || string(r) != string(w) || got.Len() != int64(len(w)) {
				t.Errorf("patch %d %s:\n got %s (%d)\nwant %s", i, b, g, got.Len(), w)
			}
		}
	}
	// a multipart body is not patched through a reader
	if _, err := patch.New(patch.Model("x")).RequestAt(transcriptions.Transcriptions, "multipart/form-data; boundary=b",
		strings.NewReader("--b--"), 5); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("multipart: %v", err)
	}
}

// big is a request body generated as it is read, never held: head, n filler bytes, tail.
type big struct {
	head, tail string
	n          int64
	fill       byte
}

func (b *big) size() int64 { return int64(len(b.head)) + b.n + int64(len(b.tail)) }

func (b *big) ReadAt(p []byte, off int64) (int, error) {
	k := 0
	for k < len(p) {
		o := off + int64(k)
		switch h, n := int64(len(b.head)), b.n; {
		case o < h:
			k += copy(p[k:], b.head[o:])
		case o < h+n:
			m := min(int64(len(p)-k), h+n-o)
			for i := range m {
				p[k+int(i)] = b.fill
			}
			k += int(m)
		case o < h+n+int64(len(b.tail)):
			k += copy(p[k:], b.tail[o-h-n:])
		default:
			return k, io.EOF
		}
	}
	return k, nil
}

// sum hashes what r reads.
func sum(t *testing.T, r io.Reader) [32]byte {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		t.Fatal(err)
	}
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// A 50 MB request forwarded with a model patch, read through an io.ReaderAt (Anthropic Messages and
// Responses): Inbound scans it and the patch splices it without holding it; what the forwarded body
// reads is the body with the model changed, and the whole round (Inbound, patch, reading the patched
// body out) allocates under 512 KB.
func TestBodyAtFiftyMegabytes(t *testing.T) {
	const n = 50 << 20
	cases := []struct {
		api        interface{ Name() string }
		path       string
		head, tail string
		inbound    func(r *http.Request, src io.ReaderAt, size int64) (model string, stream bool, at io.ReaderAt, atSize int64, err error)
	}{
		{anthropic.Messages, "/v1/messages",
			`{"model":"claude-gw","max_tokens":16,"stream":true,"metadata":{"user_id":"u-1"},"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"`,
			`"}},{"type":"text","text":"What is this?"}]}]}`,
			func(r *http.Request, src io.ReaderAt, size int64) (string, bool, io.ReaderAt, int64, error) {
				in, err := anthropic.Messages.Inbound(r, dialect.WithBodyAt(src, size), dialect.WithMaxBody(64<<20))
				if err != nil {
					return "", false, nil, 0, err
				}
				at, sz, _ := in.BodyAt()
				return in.Model(), in.Stream(), at, sz, nil
			}},
		{responses.Responses, "/responses",
			`{"model":"gpt-gw","prompt_cache_key":"k-1","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,`,
			`"},{"type":"input_text","text":"What is this?"}]}],"stream":true}`,
			func(r *http.Request, src io.ReaderAt, size int64) (string, bool, io.ReaderAt, int64, error) {
				in, err := responses.Responses.Inbound(r, dialect.WithBodyAt(src, size), dialect.WithMaxBody(64<<20))
				if err != nil {
					return "", false, nil, 0, err
				}
				at, sz, _ := in.BodyAt()
				return in.Model(), in.Stream(), at, sz, nil
			}},
	}
	p := patch.New(patch.Model("upstream-model-id"))
	for _, c := range cases {
		body := &big{head: c.head, tail: c.tail, n: n, fill: 'A'}
		patched := strings.NewReplacer(`"claude-gw"`, `"upstream-model-id"`, `"gpt-gw"`, `"upstream-model-id"`).Replace(c.head)
		want := sum(t, io.NewSectionReader(&big{head: patched, tail: c.tail, n: n, fill: 'A'}, 0, int64(len(patched))+n+int64(len(c.tail))))
		r := httptest.NewRequest(http.MethodPost, c.path, nil)
		round := func() *patch.Spliced {
			model, stream, at, size, err := c.inbound(r, body, body.size())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(model, "-gw") || !stream || at == nil || size != body.size() {
				t.Fatalf("%s: model %q stream %v", c.api.Name(), model, stream)
			}
			sp, err := p.RequestAt(c.api.(patch.Bodies), "application/json", at, size)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sp.Reader().(io.WriterTo).WriteTo(io.Discard); err != nil {
				t.Fatal(err)
			}
			return sp
		}
		sp := round()
		if got := sum(t, sp.Reader()); got != want || sp.Len() != int64(len(patched))+n+int64(len(c.tail)) {
			t.Fatalf("%s: the patched body is not the body with the model changed", c.api.Name())
		}
		round() // warm the pools
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		round()
		runtime.ReadMemStats(&after)
		alloc := after.TotalAlloc - before.TotalAlloc
		if alloc > 256<<10 {
			t.Errorf("%s: a round over a %d MB body allocates %d bytes", c.api.Name(), n>>20, alloc)
		}
		t.Logf("%s: a round over a %d MB body allocates %d bytes, %d allocations", c.api.Name(), n>>20, alloc, after.Mallocs-before.Mallocs)
	}
}

// From a file: Inbound reads the routing facts and the sessions through the file, patching splices it,
// Decode reads it whole only when asked; a dialect that does not scan bodies in place refuses the option,
// and a body over the bound is refused as one read would be.
func TestBodyAtFile(t *testing.T) {
	body := []byte(`{"model":"claude-gw","max_tokens":16,"metadata":{"user_id":"user_abc_account__session_0b6e8b9c-1c1d-4a0e-9b7a-2c3d4e5f6a7b"},"messages":[{"role":"user","content":"hi"}],"stream":true}`)
	path := filepath.Join(t.TempDir(), "body.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	in, err := anthropic.Messages.Inbound(r, dialect.WithBodyAt(f, int64(len(body))))
	if err != nil {
		t.Fatal(err)
	}
	mem, err := anthropic.Messages.Inbound(httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	if in.Model() != "claude-gw" || !in.Stream() || in.Body() != nil {
		t.Fatalf("model %q stream %v", in.Model(), in.Stream())
	}
	if got, want := fmt.Sprint(in.SessionCandidates()), fmt.Sprint(mem.SessionCandidates()); got != want || want == "[]" {
		t.Errorf("sessions %s, in memory %s", got, want)
	}
	src, size, ok := in.BodyAt()
	sp, err := patch.New(patch.Model("claude-up")).RequestAt(anthropic.Messages, "application/json", src, size)
	if !ok || err != nil {
		t.Fatal(err)
	}
	if out, _ := io.ReadAll(sp.Reader()); string(out) != strings.Replace(string(body), "claude-gw", "claude-up", 1) {
		t.Errorf("%s", out)
	}
	req, err := in.Decode()
	if err != nil || req.Model != "claude-gw" || len(req.Messages) != 1 {
		t.Fatalf("Decode: %+v %v", req, err)
	}

	// a multipart dialect does not scan its bodies in place
	if _, err := transcriptions.Transcriptions.Inbound(httptest.NewRequest(http.MethodPost, "/audio/transcriptions", nil),
		dialect.WithBodyAt(f, int64(len(body)))); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("multipart: %v", err)
	}
	// over the bound
	_, err = anthropic.Messages.Inbound(r, dialect.WithBodyAt(f, int64(len(body))), dialect.WithMaxBody(10))
	var ie *dialect.InboundError
	if !errors.As(err, &ie) || ie.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("over the bound: %v", err)
	}
	// a malformed body is refused as one in memory is
	bad := []byte(`{"model":"a","model":"b"}`)
	if _, err := anthropic.Messages.Inbound(r, dialect.WithBodyAt(bytes.NewReader(bad), int64(len(bad)))); !errors.As(err, &ie) || ie.Status != http.StatusBadRequest {
		t.Errorf("model twice: %v", err)
	}
	// the last of WithBody and WithBodyAt holds
	in, err = anthropic.Messages.Inbound(r, dialect.WithBodyAt(f, int64(len(body))), dialect.WithBody(bad[:13]))
	if err == nil {
		t.Errorf("WithBody after WithBodyAt: %q", in.Model())
	}
}
