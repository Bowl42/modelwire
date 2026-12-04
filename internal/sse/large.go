package sse

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"
)

// Large events (wire.LargeEvents): an event whose bytes pass the threshold before its end is read as a
// skeleton. The reader's buffer stops growing; what is buffered of the event and what is read after it go
// through a skeleton, byte by byte, until the blank line that ends the event: its lines and their ends as
// they came, each JSON string over the string threshold written to the store in its place (its text as
// written, between the quotes) and a placeholder left there. A string is any run from a double quote to
// the next one not escaped, on one line (a line end ends it: strings hold none, and the bytes are kept as
// they came either way), so that the skeleton expanded is the event's bytes exactly. The skeleton is
// parsed as an event read whole (its fields, its canonical frame where it needs one).

// largeRead is the state of the skeleton of a large event being read, and of the last one read.
type largeRead struct {
	cfg   wire.LargeEvents
	nonce [16]byte
	info  wire.Large // the last large event's (Pieces), returned by Large
	// active: an event is being read as a skeleton
	active bool
	skel   []byte // the event's bytes so far, its long strings left out
	// lineLen counts the bytes of the line being read (without its line end), lines the event's lines
	lineLen, lines int
	cr             bool // the byte before was a CR: a LF now ends the same line
	// endCR: the blank line that ends the event ended with a CR, and a LF may follow as part of it;
	// comment: the event is a comment line outside an event, which ends with its line, and the blank
	// line right after it (afterComment)
	endCR, comment, afterComment bool
	inStr, esc                   bool
	lineAt                       int    // where the line being read starts in skel
	pend                         []byte // the string's text so far, up to the threshold, not spilled
	w                            io.WriteCloser
	ref                          uint64
	n                            int64 // the bytes written to w
	pieces                       []wire.Piece
}

// EnableLarge has a reader that reads without copying (NewFrameReader) read events over l's threshold as
// skeletons (l nil: none), for a raw reader that tells them (wire.LargeReader: Large).
func (s *Reader) EnableLarge(l *wire.LargeEvents) {
	if !s.own {
		s.enableLarge(l)
	}
}

var dataField = []byte("data:")

// enableLarge has events over l's threshold read as skeletons; l must not change while the reader is
// used. What reads them is made with the first (startLarge): a stream without one allocates nothing for it.
func (s *Reader) enableLarge(l *wire.LargeEvents) {
	if l == nil || l.Store == nil {
		return
	}
	s.large = l
}

// largeConfig is the configuration events are read as skeletons by: l's, its defaults filled in.
func (s *Reader) largeConfig() wire.LargeEvents {
	cfg := *s.large
	if cfg.Event <= 0 {
		cfg.Event = wire.DefaultLargeEvent
	}
	if cfg.String <= 0 {
		cfg.String = wire.DefaultLargeString
	}
	// at most the reader's maximum, which would end the stream before the threshold is reached: the
	// threshold is checked before the buffer grows, and the buffer grows no further than it
	cfg.Event = max(min(cfg.Event, s.max), 1)
	return cfg
}

// largeAt is the length an event is read as a skeleton from (largeConfig's Event).
func (s *Reader) largeAt() int {
	n := s.large.Event
	if n <= 0 {
		n = wire.DefaultLargeEvent
	}
	return max(min(n, s.max), 1)
}

// startLarge starts reading the event at s.off as a skeleton.
func (s *Reader) startLarge() {
	if s.lg == nil {
		s.lg = &largeRead{cfg: s.largeConfig()}
		s.lg.info = wire.Large{Store: s.lg.cfg.Store}
	}
	g := s.lg
	if g.info.Nonce == nil {
		// the stream's placeholders' nonce, made once it has a large event: a stream without one (most)
		// draws no random bytes
		var r [8]byte
		_, _ = rand.Read(r[:])
		hex.Encode(g.nonce[:], r[:])
		g.info.Nonce = g.nonce[:]
	}
	g.active = true
	g.skel, g.pieces = g.skel[:0], g.pieces[:0]
	g.lineLen, g.lines, g.lineAt = 0, 0, 0
	g.cr, g.endCR, g.comment, g.afterComment, g.inStr, g.esc = false, false, false, false, false, false
	g.pend = g.pend[:0]
}

// feed takes b, the event's next bytes, into the skeleton; n is how many it took (all of them, unless
// the event ended before b's end), done that the event ended.
func (s *Reader) feed(b []byte) (n int, done bool, err error) {
	g := s.lg
	for n < len(b) {
		c := b[n]
		switch {
		case g.endCR:
			if c == '\n' {
				g.skel = append(g.skel, c)
				n++
			}
			return n, true, nil
		case g.cr && c == '\n': // the LF of a CRLF
			g.cr = false
			g.skel = append(g.skel, c)
			g.lineAt = len(g.skel)
			n++
			continue
		case g.afterComment: // a blank line right after the comment is its event's; anything else is not
			switch c {
			case '\n':
				g.skel = append(g.skel, c)
				return n + 1, true, nil
			case '\r':
				if n+1 == len(b) {
					return n, true, nil // whether a LF follows is not read yet: not waited for (as cut)
				}
				g.skel = append(g.skel, c)
				if b[n+1] == '\n' {
					g.skel = append(g.skel, '\n')
					n++
				}
				return n + 1, true, nil
			}
			return n, true, nil
		}
		g.cr = false
		if c == '\r' || c == '\n' {
			if g.inStr {
				if err := s.endString(false); err != nil {
					return n, false, err
				}
			}
			g.skel = append(g.skel, c)
			n++
			blank := g.lineLen == 0
			g.lineLen = 0
			g.lineAt = len(g.skel) // a CRLF's LF is appended after: it starts no line
			switch {
			case blank && g.lines == 0: // a blank line before any field
			case blank:
				if c == '\r' {
					g.endCR = true
					continue
				}
				return n, true, nil
			case g.comment:
				g.afterComment = true
				g.lines++
			default:
				g.lines++
			}
			g.cr = c == '\r'
			continue
		}
		if g.lineLen == 0 && g.lines == 0 && c == ':' {
			g.comment = true
		}
		if !g.inStr {
			// outside a string: up to the next quote or line end, as it came
			j := n
			for j < len(b) && b[j] != '"' && b[j] != '\r' && b[j] != '\n' {
				j++
			}
			if j > n {
				g.skel = append(g.skel, b[n:j]...)
				g.lineLen += j - n
				n = j
				continue
			}
			g.skel = append(g.skel, '"')
			g.lineLen++
			// strings are read in data lines only: an event's name and id are kept as they are
			g.inStr, g.esc = bytes.HasPrefix(g.skel[g.lineAt:], dataField), false
			n++
			continue
		}
		// inside a string: its text up to the quote that ends it, or a line end
		j := n
		for j < len(b) {
			d := b[j]
			if d == '\r' || d == '\n' || d == '"' && !g.esc {
				break
			}
			g.esc = d == '\\' && !g.esc
			j++
		}
		if j > n {
			if err := s.text(b[n:j]); err != nil {
				return n, false, err
			}
			g.lineLen += j - n
			n = j
		}
		if j < len(b) && b[j] == '"' {
			if err := s.endString(true); err != nil {
				return n, false, err
			}
			g.lineLen++
			n++
		}
	}
	if err := s.bounded(); err != nil {
		return n, false, err
	}
	if g.afterComment && !g.cr {
		// a comment's line ended with what is buffered: it is an event of its own, the blank line after it
		// not waited for (as cut reads one: a heartbeat is not held back)
		return n, true, nil
	}
	return n, false, nil
}

// text takes a piece of a string's text: kept while the string is short, spilled once it is long.
func (s *Reader) text(t []byte) error {
	g := s.lg
	if g.w == nil && len(g.pend)+len(t) <= g.cfg.String {
		g.pend = append(g.pend, t...)
		return nil
	}
	if g.w == nil {
		w, ref, err := g.cfg.Store.Spill()
		if err != nil {
			return fmt.Errorf("sse: spilling a long string: %w: %w", wire.ErrStore, err)
		}
		g.w, g.ref, g.n = w, ref, 0
		if err := s.spill(g.pend); err != nil {
			return err
		}
		g.pend = g.pend[:0]
	}
	return s.spill(t)
}

func (s *Reader) spill(b []byte) error {
	g := s.lg
	m, err := g.w.Write(b)
	g.n += int64(m)
	if err == nil && m < len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		g.w.Close()
		g.w = nil
		return fmt.Errorf("sse: spilling a long string: %w: %w", wire.ErrStore, err)
	}
	return nil
}

// endString ends the string being read: its text, or its placeholder, into the skeleton, then its
// closing quote where it has one.
func (s *Reader) endString(quote bool) error {
	g := s.lg
	g.inStr, g.esc = false, false
	if g.w != nil {
		err := g.w.Close()
		g.w = nil
		if err != nil {
			return fmt.Errorf("sse: spilling a long string: %w: %w", wire.ErrStore, err)
		}
		g.skel = g.info.Placeholder(g.skel, len(g.pieces))
		g.pieces = append(g.pieces, wire.Piece{Ref: g.ref, Len: g.n})
	} else {
		g.skel = append(g.skel, g.pend...)
		g.pend = g.pend[:0]
	}
	if quote {
		g.skel = append(g.skel, '"')
	}
	return s.bounded()
}

// bounded refuses a skeleton over the reader's maximum event size.
func (s *Reader) bounded() error {
	if len(s.lg.skel)+len(s.lg.pend) > s.max {
		return fmt.Errorf("sse: the skeleton of a large event is over %d bytes: %w", s.max, wire.ErrEventTooLarge)
	}
	return nil
}

// stopLarge ends a large event's read: its string is ended where the input ended inside one, a piece open
// closed. The skeleton is the event's frame, refused over the reader's maximum (the bytes the event ends
// with are taken in one feed, after its last check).
func (s *Reader) stopLarge() ([]byte, error) {
	g := s.lg
	g.active = false
	if g.inStr {
		if err := s.endString(false); err != nil {
			return nil, err
		}
	}
	if err := s.bounded(); err != nil {
		return nil, err
	}
	g.info.Pieces = g.pieces
	return g.skel, nil
}

// abortLarge gives up a large event's read after an error: a piece open is closed.
func (s *Reader) abortLarge() {
	g := s.lg
	g.active = false
	if g.w != nil {
		g.w.Close()
		g.w = nil
	}
	g.info.Pieces = nil
}
