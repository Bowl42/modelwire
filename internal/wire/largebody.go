package wire

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
)

// ReadLargeBody reads a JSON body as a skeleton (LargeEvents for a whole answer): head, the bytes of it
// already read, then the rest of r, each string over cfg.String bytes written to cfg.Store in its place
// and a placeholder left there (a string is any run from a double quote to the next one not escaped, its
// text taken as written, so that the skeleton expanded is the body's bytes exactly). The skeleton is
// bounded by max (ErrBodyTooLarge past it, checked after each read of r: past it by one read at most); want is the body's length where known (Content-Length; -1
// where not), a body ending short of it io.ErrUnexpectedEOF. l is nil where no string was spilled: the
// skeleton is then the body.
func ReadLargeBody(head []byte, r io.Reader, want int64, cfg LargeEvents, max int64) (skel []byte, l *Large, err error) {
	if cfg.String <= 0 {
		cfg.String = DefaultLargeString
	}
	l = &Large{Store: cfg.Store, Nonce: make([]byte, 16)}
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	hex.Encode(l.Nonce, nonce[:])
	b := bodySkeleton{sp: Spiller{Store: cfg.Store, String: cfg.String, Info: l}, max: max}
	defer b.sp.Abort()
	read := int64(len(head))
	if err := b.feed(head); err != nil {
		return nil, nil, err
	}
	buf := make([]byte, 32<<10)
	for {
		n, rerr := r.Read(buf)
		read += int64(n)
		if err := b.feed(buf[:n]); err != nil {
			return nil, nil, err
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, nil, rerr
		}
	}
	if want >= 0 && read != want {
		return nil, nil, fmt.Errorf("the body is %d bytes of its %d: %w", read, want, io.ErrUnexpectedEOF)
	}
	if b.inStr { // a body cut inside a string: kept as it came
		if b.skel, err = b.sp.End(b.skel); err != nil {
			return nil, nil, err
		}
	}
	if len(b.sp.Pieces) == 0 {
		return b.skel, nil, nil
	}
	l.Pieces = b.sp.Pieces
	return b.skel, l, nil
}

// bodySkeleton is the skeleton of a JSON body being read.
type bodySkeleton struct {
	sp         Spiller
	skel       []byte
	inStr, esc bool
	max        int64
}

// feed takes the body's next bytes.
func (b *bodySkeleton) feed(p []byte) error {
	for n := 0; n < len(p); {
		if !b.inStr {
			j := n
			for j < len(p) && p[j] != '"' {
				j++
			}
			b.skel = append(b.skel, p[n:j]...)
			if j < len(p) {
				b.skel = append(b.skel, '"')
				b.inStr, b.esc = true, false
				j++
			}
			n = j
			continue
		}
		j := n
		for j < len(p) && (p[j] != '"' || b.esc) {
			b.esc = p[j] == '\\' && !b.esc
			j++
		}
		if j > n {
			if err := b.sp.Text(p[n:j]); err != nil {
				return err
			}
		}
		if j < len(p) {
			var err error
			if b.skel, err = b.sp.End(b.skel); err != nil {
				return err
			}
			b.skel = append(b.skel, '"')
			b.inStr = false
			j++
		}
		n = j
	}
	if int64(len(b.skel)+b.sp.Pending()) > b.max {
		return fmt.Errorf("%w: the skeleton is over %d bytes", ErrBodyTooLarge, b.max)
	}
	return nil
}
