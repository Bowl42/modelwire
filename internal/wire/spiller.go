package wire

import (
	"fmt"
	"io"
)

// Spiller builds the strings of a skeleton (a large event's, a large body's): a string's text is kept
// while it is at most String bytes, and spilled to Store once it is longer, its placeholder (of Info's
// nonce) left in its place. The text is taken as written, escapes and all, so that the skeleton expanded
// is the bytes as they came.
type Spiller struct {
	Store  SpillStore
	String int
	Info   *Large
	// Pieces are the strings spilled so far, in order
	Pieces []Piece
	pend   []byte // the string's text so far, while it is short
	w      io.WriteCloser
	ref    uint64
	n      int64 // the bytes written to w
}

// Reset starts a new skeleton: no string pending, no piece.
func (p *Spiller) Reset() {
	p.pend, p.Pieces = p.pend[:0], p.Pieces[:0]
}

// Release gives up the spiller's buffers.
func (p *Spiller) Release() { p.pend, p.Pieces = nil, nil }

// Pending is the length of the string text held, not spilled.
func (p *Spiller) Pending() int { return len(p.pend) }

// Text takes the next piece of a string's text.
func (p *Spiller) Text(t []byte) error {
	if p.w == nil && len(p.pend)+len(t) <= p.String {
		p.pend = append(p.pend, t...)
		return nil
	}
	if p.w == nil {
		w, ref, err := p.Store.Spill()
		if err != nil {
			return fmt.Errorf("spilling a long string: %w: %w", ErrStore, err)
		}
		p.w, p.ref, p.n = w, ref, 0
		if err := p.write(p.pend); err != nil {
			return err
		}
		p.pend = p.pend[:0]
	}
	return p.write(t)
}

func (p *Spiller) write(b []byte) error {
	m, err := p.w.Write(b)
	p.n += int64(m)
	if err == nil && m < len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		p.w.Close()
		p.w = nil
		return fmt.Errorf("spilling a long string: %w: %w", ErrStore, err)
	}
	return nil
}

// End ends the string: its text, or its placeholder, appended to skel.
func (p *Spiller) End(skel []byte) ([]byte, error) {
	if p.w != nil {
		err := p.w.Close()
		p.w = nil
		if err != nil {
			return skel, fmt.Errorf("spilling a long string: %w: %w", ErrStore, err)
		}
		skel = p.Info.Placeholder(skel, len(p.Pieces))
		p.Pieces = append(p.Pieces, Piece{Ref: p.ref, Len: p.n})
		return skel, nil
	}
	skel = append(skel, p.pend...)
	p.pend = p.pend[:0]
	return skel, nil
}

// Abort gives up the string being spilled, if any: its piece is closed.
func (p *Spiller) Abort() {
	if p.w != nil {
		p.w.Close()
		p.w = nil
	}
}
