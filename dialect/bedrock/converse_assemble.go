package bedrock

import (
	"errors"
	"fmt"

	"github.com/Bowl42/modelwire/internal/jsonasm"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
)

// Assembling a ConverseStream into the response Converse answers with (wire.Assemblers), from the
// stream's events and the response's members as the API reference documents them
// (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_ConverseStream.html,
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_Converse.html, ContentBlockStart,
// ContentBlockDelta, CitationsDelta, CitationsContentBlock, ImageBlockDelta, ToolResultBlockStart,
// ToolResultBlockDelta, ToolUseBlockStart; checked 2026-11-22). The response is
// {output: {message: {role, content}}, stopReason, usage, metrics, ...}:
//
//   - messageStart's members (role) are the message's;
//   - each content block is the element of content its contentBlockIndex numbers: contentBlockStart's
//     start (a union) opens it, toolUse as {toolUse: {toolUseId, name, type, input}}, toolResult as
//     {toolResult: {toolUseId, status, type, content}}, image as {image: {format, source}}, any other as
//     written; a text or reasoning block has no start, its first delta opens it;
//   - contentBlockDelta's delta (a union): text joined into the block's text; toolUse's input pieces
//     joined as the JSON text of the toolUse's input (an object in the response; {} where no piece
//     came); reasoningContent's text joined and signature set into reasoningText, its redactedContent
//     (base64) joined; a citation appended to the citations of a citationsContent block, whose content
//     is the block's text as one generated text ({text}): the block a text with citations is in a
//     response (CitationsContentBlock), the delta's members being a Citation's; image's source bytes
//     (base64) joined, its error set; toolResult's pieces appended to the result's content, text
//     joined to the text element before it;
//   - messageStop's members (stopReason, additionalModelResponseFields) and metadata's (usage, metrics,
//     trace, performanceConfig, serviceTier) are the response's top-level members;
//   - every payload's p, a padding of streamed events only, is left out; contentBlockStop adds nothing.
//
// The reference documents each event and each response member, not how a stream's blocks map to the
// response's; the mapping is the members' own (the same names in the start, the delta and the block).

// NewAssembler starts assembling a stream into a Converse response (wire.Assemblers).
func (converse) NewAssembler() wire.Assembler { return &converseAssembler{t: jsonasm.New()} }

type converseAssembler struct {
	t        *jsonasm.Tree
	message  jsonasm.Node
	content  jsonasm.Node
	started  bool
	blocks   []converseBlockState
	idx, dlt jsonscan.Cursor
}

// converseBlockState is a content block's element, and where its text goes.
type converseBlockState struct {
	num   int64
	el    jsonasm.Node
	inner jsonasm.Node // the union member's object (toolUse, reasoningContent.reasoningText, ...)
	kind  uint8
	text  jsonasm.Node // a text block's: the object its text member is in (el, or the generated text)
	cited bool         // a text block with citations: a citationsContent block
	// a tool result's text element later text pieces join, while resultText
	result     jsonasm.Node
	resultText bool
}

const (
	blockNone uint8 = iota
	blockText
	blockToolUse
	blockToolResult
	blockImage
	blockReasoning
	blockOther
)

var (
	keyOutput         = []byte("output")
	keyMessage        = []byte("message")
	keyConvContent    = []byte("content")
	keyText           = []byte("text")
	keyInput          = []byte("input")
	keySource         = []byte("source")
	keyBytes          = []byte("bytes")
	keyReasoning      = []byte("reasoningContent")
	keyReasoningText  = []byte("reasoningText")
	keySignature      = []byte("signature")
	keyRedacted       = []byte("redactedContent")
	keyCitationsBlock = []byte("citationsContent")
	keyCitations      = []byte("citations")
	emptyInput        = []byte("{}")
	errBeforeStart    = errors.New("an event before messageStart")
)

func (a *converseAssembler) Add(ev wire.RawEvent) error {
	d := ev.Data
	switch ev.Name {
	case "messageStart":
		return a.start(d)
	case "contentBlockStart":
		return a.blockStart(d)
	case "contentBlockDelta":
		return a.delta(d)
	case "messageStop", "metadata":
		if !a.started {
			return errBeforeStart
		}
		_, err := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
			if !m.Is("p") {
				a.t.Set(jsonasm.Root, m.Key, d[m.Start:m.End])
			}
			return true
		})
		return err
	}
	return nil // contentBlockStop, and events this package does not know
}

func (a *converseAssembler) start(d []byte) error {
	if !a.started {
		out, err := a.t.Object(jsonasm.Root, keyOutput)
		if err != nil {
			return err
		}
		if a.message, err = a.t.Object(out, keyMessage); err != nil {
			return err
		}
		a.started = true
	}
	_, err := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		if !m.Is("p") {
			a.t.Set(a.message, m.Key, d[m.Start:m.End])
		}
		return true
	})
	if err == nil {
		a.content, err = a.t.Array(a.message, keyConvContent)
	}
	return err
}

// head reads an event's contentBlockIndex and one member's value.
func (a *converseAssembler) head(d []byte, name string) (num int64, v []byte, err error) {
	num = -1
	c := &a.idx
	c.Reset(d, 0)
	for {
		k, vs, ok := c.Next()
		if !ok {
			break
		}
		end := c.Skip()
		switch {
		case jsonscan.IsName(k, "contentBlockIndex"):
			if n, ok := jsonscan.Int(d[vs:end]); ok {
				num = int64(n)
			}
		case jsonscan.IsName(k, name):
			v = d[vs:end]
		}
	}
	if err := c.Err(); err != nil {
		return 0, nil, err
	}
	if num < 0 || v == nil {
		return 0, nil, fmt.Errorf("an event without its contentBlockIndex or %s", name)
	}
	return num, v, nil
}

// block is the state of the content block numbered num, made where it has none.
func (a *converseAssembler) block(num int64) *converseBlockState {
	for i := range a.blocks {
		if a.blocks[i].num == num {
			return &a.blocks[i]
		}
	}
	el, _ := a.t.Elem(a.content, num)
	a.blocks = append(a.blocks, converseBlockState{num: num, el: el})
	return &a.blocks[len(a.blocks)-1]
}

func (a *converseAssembler) blockStart(d []byte) error {
	if !a.started {
		return errBeforeStart
	}
	num, start, err := a.head(d, "start")
	if err != nil {
		return err
	}
	b := a.block(num)
	if b.kind != blockNone {
		return fmt.Errorf("content block %d started twice", num)
	}
	b.kind = blockOther
	var serr error
	_, err = jsonscan.Each(start, 0, func(m jsonscan.Member) bool {
		v := start[m.Start:m.End]
		kind := blockOther
		switch {
		case m.Is("toolUse"):
			kind = blockToolUse
		case m.Is("toolResult"):
			kind = blockToolResult
		case m.Is("image"):
			kind = blockImage
		}
		if kind == blockOther || len(v) == 0 || v[0] != '{' {
			a.t.Set(b.el, m.Key, v)
			return true
		}
		b.kind = kind
		if b.inner, serr = a.t.Object(b.el, m.Key); serr != nil {
			return false
		}
		_, serr = jsonscan.Each(v, 0, func(im jsonscan.Member) bool {
			a.t.Set(b.inner, im.Key, v[im.Start:im.End])
			return true
		})
		if serr == nil && kind == blockToolUse {
			if _, has := a.t.Member(b.inner, keyInput); !has {
				a.t.Set(b.inner, keyInput, emptyInput) // the input while no piece comes
			}
		}
		return serr == nil
	})
	if err != nil {
		return err
	}
	return serr
}

func (a *converseAssembler) delta(d []byte) error {
	if !a.started {
		return errBeforeStart
	}
	num, dl, err := a.head(d, "delta")
	if err != nil {
		return err
	}
	if len(dl) == 0 || dl[0] != '{' {
		return nil
	}
	b := a.block(num)
	c := &a.dlt
	c.Reset(dl, 0)
	for {
		k, vs, ok := c.Next()
		if !ok {
			break
		}
		end := c.Skip()
		v := dl[vs:end]
		switch {
		case jsonscan.IsName(k, "text"):
			if b.kind == blockNone {
				b.kind, b.text = blockText, b.el
			}
			if b.kind == blockText {
				a.t.AppendText(b.text, keyText, v)
			}
		case jsonscan.IsName(k, "toolUse"):
			if b.kind == blockToolUse {
				if in, ok := jsonscan.Find(v, "input"); ok {
					a.t.AppendJSON(b.inner, keyInput, in)
				}
			}
		case jsonscan.IsName(k, "reasoningContent"):
			err = a.reasoning(b, v)
		case jsonscan.IsName(k, "citation"):
			err = a.citation(b, v)
		case jsonscan.IsName(k, "image"):
			if b.kind == blockImage {
				err = a.image(b, v)
			}
		case jsonscan.IsName(k, "toolResult"):
			if b.kind == blockToolResult {
				err = a.toolResult(b, v)
			}
		}
		if err != nil {
			return err
		}
	}
	return c.Err()
}

func (a *converseAssembler) reasoning(b *converseBlockState, v []byte) error {
	if b.kind == blockNone {
		rc, err := a.t.Object(b.el, keyReasoning)
		if err != nil {
			return err
		}
		b.kind, b.inner = blockReasoning, rc
	}
	if b.kind != blockReasoning {
		return nil
	}
	var err error
	_, serr := jsonscan.Each(v, 0, func(m jsonscan.Member) bool {
		mv := v[m.Start:m.End]
		switch {
		case m.Is("text") || m.Is("signature"):
			var rt jsonasm.Node
			if rt, err = a.t.Object(b.inner, keyReasoningText); err != nil {
				return false
			}
			if m.Is("text") {
				a.t.AppendText(rt, keyText, mv)
			} else {
				a.t.Put(rt, keySignature, mv)
			}
		case m.Is("redactedContent"):
			a.t.AppendBase64(b.inner, keyRedacted, mv)
		default:
			a.t.Set(b.inner, m.Key, mv)
		}
		return true
	})
	if serr != nil {
		return serr
	}
	return err
}

// citation appends a citation to a text block, which becomes a citationsContent block: its text the one
// generated text of its content.
func (a *converseAssembler) citation(b *converseBlockState, v []byte) error {
	if b.kind != blockNone && b.kind != blockText {
		return nil
	}
	cc, err := a.t.Object(b.el, keyCitationsBlock)
	if err != nil {
		return err
	}
	if !b.cited {
		content, err := a.t.Array(cc, keyConvContent)
		if err != nil {
			return err
		}
		gen := a.t.NewElem(content)
		if b.kind == blockText {
			a.t.Move(b.el, keyText, gen) // the text so far, from the block to its generated text
		}
		b.kind, b.text, b.cited = blockText, gen, true
	}
	cs, err := a.t.Array(cc, keyCitations)
	if err != nil {
		return err
	}
	a.t.Append(cs, v) // a CitationsDelta's members are a Citation's
	return nil
}

func (a *converseAssembler) image(b *converseBlockState, v []byte) error {
	var err error
	_, serr := jsonscan.Each(v, 0, func(m jsonscan.Member) bool {
		mv := v[m.Start:m.End]
		if !m.Is("source") || len(mv) == 0 || mv[0] != '{' {
			a.t.Set(b.inner, m.Key, mv)
			return true
		}
		var src jsonasm.Node
		if src, err = a.t.Object(b.inner, keySource); err != nil {
			return false
		}
		_, err = jsonscan.Each(mv, 0, func(sm jsonscan.Member) bool {
			if sm.Is("bytes") {
				a.t.AppendBase64(src, keyBytes, mv[sm.Start:sm.End])
			} else {
				a.t.Set(src, sm.Key, mv[sm.Start:sm.End])
			}
			return true
		})
		return err == nil
	})
	if serr != nil {
		return serr
	}
	return err
}

// toolResult appends a delta's pieces to the result's content: a text piece joined to a text element
// before it, a json piece as an element of its own.
func (a *converseAssembler) toolResult(b *converseBlockState, v []byte) error {
	if len(v) == 0 || v[0] != '[' {
		return nil
	}
	content, err := a.t.Array(b.inner, keyConvContent)
	if err != nil {
		return err
	}
	_, err = jsonscan.Elements(v, 0, func(s, e int) bool {
		piece := v[s:e]
		if t, ok := jsonscan.Find(piece, "text"); ok {
			if !b.resultText {
				b.result, b.resultText = a.t.NewElem(content), true
			}
			a.t.AppendText(b.result, keyText, t)
			return true
		}
		b.resultText = false
		a.t.Append(content, piece)
		return true
	})
	return err
}

func (a *converseAssembler) Body() ([]byte, error) {
	if !a.started {
		return nil, errors.New("the stream has no messageStart")
	}
	return a.t.AppendTo(make([]byte, 0, a.t.Size()))
}
