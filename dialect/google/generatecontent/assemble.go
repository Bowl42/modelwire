package generatecontent

import (
	"errors"

	"github.com/Bowl42/modelwire/internal/jsonasm"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
)

// Assembling a stream into the GenerateContentResponse a call that does not stream answers with
// (wire.Assemblers). streamGenerateContent streams GenerateContentResponse objects, each a chunk of the
// answer (https://aistudio.google.com/api-reference/generate-content, GenerateContentResponse and
// Candidate, checked 2026-11-22); the whole body is one of them, made of the chunks as the stream decoder
// reads them:
//
//   - the chunks' members, in the order they first came, each the last value a chunk gave it (a later
//     null, or an empty string, does not replace a value): responseId, modelVersion, promptFeedback,
//     modelStatus and any other; usageMetadata is the last chunk's whole (every chunk states the usage so
//     far, not an increment);
//   - candidates by their index (else their place in the chunk's list), each with its members so
//     (finishReason, finishMessage, safetyRatings, citationMetadata, ...), but groundingMetadata, whose
//     groundingChunks and groundingSupports are appended to those of the chunks before ("when streaming,
//     this only contains the grounding chunks that have not been included in the grounding metadata of
//     previous responses"; a support's groundingChunkIndices "refer to the indices across all
//     responses"), its other members set;
//   - a candidate's content: its members set (role), its parts appended in order, but that a text part
//     (text, with thought true or not and a thoughtSignature, nothing else) continues the text part
//     before it of the same kind, its text joined, unless both carry a thoughtSignature: as the stream
//     decoder joins them, the pieces of one part streamed. Function calls, code, media and other parts
//     come whole and are kept as they came.
//
// The page does not say how a whole answer splits text into parts; the parts are as the stream carries
// them, joined as above.

// NewAssembler starts assembling a stream into a GenerateContentResponse (wire.Assemblers).
func (codec) NewAssembler() wire.Assembler { return &assembler{t: jsonasm.New()} }

type assembler struct {
	t       *jsonasm.Tree
	started bool
	cands   []candState
	members []member // a candidate's members, reused
	buf     [12]member
}

// candState is a candidate's element and its open text part.
type candState struct {
	num     int64
	el      jsonasm.Node
	parts   jsonasm.Node
	hasList bool
	open    jsonasm.Node // the text part later pieces continue; valid while hasOpen
	hasOpen bool
	thought bool // the open part is a thought
	signed  bool // the open part has a thoughtSignature
}

var (
	keyCandidates = []byte("candidates")
	keyContent    = []byte("content")
	keyParts      = []byte("parts")
	keyGrounding  = []byte("groundingMetadata")
	keyText       = []byte("text")
	keyThought    = []byte("thought")
	keySignature  = []byte("thoughtSignature")
	valTrue       = []byte("true")
)

// Add reads a chunk in one pass: its members, its candidates and their parts.
func (a *assembler) Add(ev wire.RawEvent) error {
	if ev.Comment {
		return nil
	}
	d := ev.Data
	if i := jsonscan.SkipSpace(d, 0); i >= len(d) || d[i] != '{' {
		return errors.New("a chunk that is not an object")
	}
	a.started = true
	var top, arr jsonscan.Cursor
	top.Reset(d, 0)
	for {
		k, vs, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.IsName(k, "candidates") && d[vs] == '[':
			list, err := a.t.Array(jsonasm.Root, keyCandidates)
			if err != nil {
				return err
			}
			arr.Reset(d, vs)
			for at := int64(0); ; at++ {
				_, cs, ok := arr.Next()
				if !ok {
					break
				}
				if d[cs] != '{' {
					arr.Skip()
					continue
				}
				end, err := a.candidate(list, d, cs, at)
				if err != nil {
					return err
				}
				arr.Past(end)
			}
			if err := arr.Err(); err != nil {
				return err
			}
			top.Past(arr.End())
		case jsonscan.IsName(k, "usageMetadata"):
			a.t.Put(jsonasm.Root, k, d[vs:top.Skip()]) // the usage so far: the last chunk's is the answer's
		default:
			a.t.Set(jsonasm.Root, k, d[vs:top.Skip()])
		}
	}
	return top.Err()
}

// state is the state of the candidate numbered num.
func (a *assembler) state(list jsonasm.Node, num int64) *candState {
	for i := range a.cands {
		if a.cands[i].num == num {
			return &a.cands[i]
		}
	}
	el, _ := a.t.Elem(list, num)
	a.cands = append(a.cands, candState{num: num, el: el})
	return &a.cands[len(a.cands)-1]
}

// candidate merges the candidate at d[cs], at place at in the chunk's list, into its element, and
// returns where it ends. Its members are read once, then merged: the index, which names the element,
// comes after the content in the API's chunks.
func (a *assembler) candidate(list jsonasm.Node, d []byte, cs int, at int64) (int, error) {
	num := at
	if a.members == nil {
		a.members = a.buf[:0]
	}
	ms := a.members[:0]
	var cur jsonscan.Cursor
	cur.Reset(d, cs)
	for {
		k, vs, ok := cur.Next()
		if !ok {
			break
		}
		end := cur.Skip()
		if jsonscan.IsName(k, "index") {
			if n, ok := jsonscan.Int(d[vs:end]); ok {
				num = int64(n)
			}
		}
		ms = append(ms, member{k, vs, end})
	}
	a.members = ms
	if err := cur.Err(); err != nil {
		return 0, err
	}
	st := a.state(list, num)
	for _, m := range ms {
		v := d[m.start:m.end]
		var err error
		switch {
		case jsonscan.IsName(m.key, "content") && v[0] == '{':
			err = a.content(st, v)
		case jsonscan.IsName(m.key, "groundingMetadata") && v[0] == '{':
			err = a.grounding(st.el, v)
		default:
			a.t.Set(st.el, m.key, v)
		}
		if err != nil {
			return 0, err
		}
	}
	return cur.End(), nil
}

// member is a member of a candidate: its key and where its value is.
type member struct {
	key        []byte
	start, end int
}

// grounding merges a chunk's groundingMetadata: its chunks and supports appended, its other members set.
func (a *assembler) grounding(el jsonasm.Node, v []byte) error {
	g, err := a.t.Object(el, keyGrounding)
	if err != nil {
		return err
	}
	var aerr error
	_, err = jsonscan.Each(v, 0, func(m jsonscan.Member) bool {
		mv := v[m.Start:m.End]
		if (m.Is("groundingChunks") || m.Is("groundingSupports")) && len(mv) > 0 && mv[0] == '[' {
			var arr jsonasm.Node
			if arr, aerr = a.t.Array(g, m.Key); aerr != nil {
				return false
			}
			_, aerr = jsonscan.Elements(mv, 0, func(s, e int) bool {
				a.t.Append(arr, mv[s:e])
				return true
			})
			return aerr == nil
		}
		a.t.Set(g, m.Key, mv)
		return true
	})
	if err != nil {
		return err
	}
	return aerr
}

// content merges a chunk's content: its parts appended (text pieces joined), its other members set.
func (a *assembler) content(st *candState, v []byte) error {
	ct, err := a.t.Object(st.el, keyContent)
	if err != nil {
		return err
	}
	var cur, parts jsonscan.Cursor
	cur.Reset(v, 0)
	for {
		k, vs, ok := cur.Next()
		if !ok {
			break
		}
		if !jsonscan.IsName(k, "parts") || v[vs] != '[' {
			a.t.Set(ct, k, v[vs:cur.Skip()])
			continue
		}
		if !st.hasList {
			if st.parts, err = a.t.Array(ct, keyParts); err != nil {
				return err
			}
			st.hasList = true
		}
		parts.Reset(v, vs)
		for {
			_, ps, ok := parts.Next()
			if !ok {
				break
			}
			end := parts.Skip()
			if err := a.part(st, v[ps:end]); err != nil {
				return err
			}
		}
		if err := parts.Err(); err != nil {
			return err
		}
		cur.Past(parts.End())
	}
	return cur.Err()
}

// part appends a part, or joins a text piece to the open text part.
func (a *assembler) part(st *candState, p []byte) error {
	var text, sig []byte
	thought, plain := false, len(p) > 0 && p[0] == '{'
	if plain {
		if _, err := jsonscan.Each(p, 0, func(m jsonscan.Member) bool {
			v := p[m.Start:m.End]
			switch {
			case m.Is("text"):
				text = v
			case m.Is("thought"):
				thought = string(v) == "true"
				plain = thought // thought false is a member the decoder keeps: not a plain piece
			case m.Is("thoughtSignature") || m.Is("thought_signature"):
				sig = v
			default:
				plain = false
			}
			return plain
		}); err != nil {
			return err
		}
	}
	if !plain || text == nil || len(text) < 2 || text[0] != '"' {
		st.hasOpen = false
		a.t.Append(st.parts, p)
		return nil
	}
	signed := len(sig) > 2 // a signature that is not ""
	if !st.hasOpen || st.thought != thought || st.signed && signed {
		st.open, st.hasOpen, st.thought, st.signed = a.t.NewElem(st.parts), true, thought, false
		a.t.AppendText(st.open, keyText, text)
		if thought {
			a.t.Set(st.open, keyThought, valTrue)
		}
	} else {
		a.t.AppendText(st.open, keyText, text)
	}
	if signed {
		a.t.Put(st.open, keySignature, sig)
		st.signed = true
	}
	return nil
}

func (a *assembler) Body() ([]byte, error) {
	if !a.started {
		return nil, errors.New("the stream has no chunk")
	}
	return a.t.AppendTo(make([]byte, 0, a.t.Size()))
}
