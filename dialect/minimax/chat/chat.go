// Package chat is the codec of MiniMax's native chat API, minimax.chatcompletion_v2: POST
// /v1/text/chatcompletion_v2 (MiniMax-M3.1-Flash, MiniMax-M3).
//
// The body is Chat Completions' with MiniMax's additions (a name on messages, mask_sensitive_info; on
// the answer input_sensitive, output_sensitive and their types, and base_resp), which the
// openai.chat_completions codec reads and writes, keeping the additions in its Extra: this codec hands
// requests and answers to it, so their Extra and Origin are under that dialect's name. What is this
// dialect's own:
//
//   - A failure can come with HTTP 200 and a non-zero base_resp.status_code: DecodeResponse returns it as
//     the error, and the stream decoder as an error event.
//   - A stream ends without data: [DONE]: after the chunk with the finish_reason comes one more chunk,
//     object chat.completion, with the whole message, the usage and base_resp. The encoder writes that
//     chunk too, built from the events, instead of [DONE] and a usage chunk.
//   - Errors are written as MiniMax writes them: HTTP 200 with the code in base_resp.
//
// Sources (checked 2026-11-18): https://platform.minimax.io/docs/api-reference/text-post.md (the OpenAPI
// document, request, response and stream examples), https://platform.minimax.io/docs/api-reference/errorcode.md ,
// https://platform.minimax.io/docs/guides/text-generation.md .
package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	_ "github.com/Bowl42/modelwire/dialect/openai/chat" // the body's codec
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "minimax.chatcompletion_v2"
	// Path is relative to https://api.minimax.io (https://api.minimax.cn).
	Path = "v1/text/chatcompletion_v2"
	body = "openai.chat_completions"
)

// Completions is the MiniMax ChatCompletion v2 API (minimax.chatcompletion_v2).
var Completions = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

// codec is the minimax.chatcompletion_v2 codec.
type codec struct{}

var _ wire.Codec = codec{}

func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

func (codec) Name() string { return Name }

func inner() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](body)
	if err != nil {
		panic(err)
	}
	return c
}

// CheckRequest checks the body as the Chat Completions codec does, for this dialect.
func (codec) CheckRequest(req *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	inner().CheckRequest(req, opt.As(Name), d)
}

func (codec) EncodeRequest(req *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	w, err := inner().EncodeRequest(req, opt.As(Name))
	if err != nil {
		return nil, err
	}
	w.Method, w.Path = "POST", Path
	return w, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not the chat path: %s", Name, w.Path)
	}
	return inner().DecodeRequest(w)
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return inner().Peek(w) }

func (c codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	var x struct {
		BaseResp json.RawMessage `json:"base_resp"`
	}
	if err := json.Unmarshal(w.Body, &x); err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if e := mmwire.Failed(Name, w.Status, x.BaseResp); e != nil {
		return nil, e
	}
	return inner().DecodeResponse(w)
}

// EncodeResponse writes the answer; one of another dialect gets a successful base_resp, as MiniMax's
// answers always carry one.
func (codec) EncodeResponse(r *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := inner().EncodeResponse(r, opt)
	if err != nil {
		return nil, err
	}
	if _, ok := r.Extra.Of(body)["base_resp"]; !ok {
		o, err := wirejson.Parse(w.Body)
		if err != nil {
			return nil, err
		}
		o["base_resp"], _ = json.Marshal(mmwire.BaseOf(Name, nil))
		w.Body, _ = json.Marshal(o)
	}
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeBase(Name, e) }

// ---------------------------------------------------------------- stream

// NewEventDecoder reads the stream through the Chat Completions decoder, a chunk whose base_resp
// reports a failure handed to it as an error chunk. The bound applies to the upstream's events, which the
// rewriter reads; what it hands on is bytes made from them, read with no bound of their own.
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return inner().NewEventDecoder(&rewriter{r: sse.NewReader(r, sc.Buffers())}, sc.Unbounded())
}

// rewriter re-serves a stream's events, rewriting failed chunks; input that ends before the chunk with
// base_resp (or an error) is a truncated stream.
type rewriter struct {
	r     *sse.Reader
	buf   bytes.Buffer
	err   error
	final bool
}

func (w *rewriter) Read(p []byte) (int, error) {
	for w.buf.Len() == 0 {
		if w.err != nil {
			return 0, w.err
		}
		ev, err := w.r.Next()
		if err == io.EOF && !w.final {
			err = wire.Truncated(Name, "the chunk with base_resp")
		}
		if err != nil {
			w.err = err
			continue
		}
		if ev.Comment {
			w.buf.WriteString(":" + string(ev.Data) + "\n\n")
			continue
		}
		data := ev.Data
		var x struct {
			BaseResp json.RawMessage `json:"base_resp"`
			Error    json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &x) == nil && !w.r.Partial() {
			w.final = w.final || x.BaseResp != nil || x.Error != nil
			if e := mmwire.Failed(Name, 0, x.BaseResp); e != nil {
				data, _ = json.Marshal(map[string]any{"error": map[string]string{"message": e.Message, "type": "error", "code": e.Code}})
			}
		}
		if ev.Name != "" {
			w.buf.WriteString("event: " + ev.Name + "\n")
		}
		for _, l := range strings.Split(string(data), "\n") {
			w.buf.WriteString("data: " + l + "\n")
		}
		if !w.r.Partial() {
			w.buf.WriteString("\n")
		}
	}
	return w.buf.Read(p)
}

// NewEventEncoder writes the chunks the Chat Completions encoder writes, without its usage chunk and
// [DONE], and ends with the chunk holding the whole message, the usage and base_resp.
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	e := &encoder{w: w, opt: opt}
	e.inner = inner().NewEventEncoder(&e.out, opt, d)
	return e
}

type encoder struct {
	w     io.Writer
	opt   wire.ResponseOptions
	out   bytes.Buffer
	inner wire.EventEncoder[neutral.Event]
	acc   neutral.Accumulator
	err   *neutral.Error
}

func (e *encoder) Write(ev neutral.Event) error {
	if err := e.acc.Add(ev); err != nil {
		return err
	}
	if ev.Type == neutral.EventError {
		e.err = ev.Error
		b, _ := json.Marshal(map[string]any{"base_resp": mmwire.BaseOf(Name, ev.Error)})
		return sse.NewWriter(e.w).Write("", b)
	}
	if err := e.inner.Write(ev); err != nil {
		return err
	}
	return e.flush()
}

// flush forwards the inner encoder's events but usage-only chunks and [DONE].
func (e *encoder) flush() error {
	r := sse.NewReader(bytes.NewReader(bytes.Clone(e.out.Bytes())), wire.Buffers{})
	e.out.Reset()
	out := sse.NewWriter(e.w)
	for {
		ev, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if ev.Comment {
			if err := out.Comment(string(ev.Data)); err != nil {
				return err
			}
			continue
		}
		if string(ev.Data) == "[DONE]" {
			continue
		}
		var x struct {
			Choices []json.RawMessage `json:"choices"`
			Usage   json.RawMessage   `json:"usage"`
		}
		if json.Unmarshal(ev.Data, &x) == nil && len(x.Choices) == 0 && x.Usage != nil {
			continue
		}
		if err := out.Write(ev.Name, ev.Data); err != nil {
			return err
		}
	}
}

func (e *encoder) Close() error {
	if err := e.inner.Close(); err != nil {
		return err
	}
	if err := e.flush(); err != nil {
		return err
	}
	if e.err != nil {
		return nil
	}
	resp, _ := e.acc.Response()
	w, err := inner().EncodeResponse(resp, e.opt)
	if err != nil {
		return err
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return err
	}
	o["object"] = json.RawMessage(`"chat.completion"`)
	if _, ok := o["base_resp"]; !ok {
		o["base_resp"], _ = json.Marshal(mmwire.BaseOf(Name, nil))
	}
	b, _ := json.Marshal(o)
	return sse.NewWriter(e.w).Write("", b)
}
