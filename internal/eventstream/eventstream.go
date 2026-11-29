// Package eventstream reads and writes AWS event-stream messages (application/vnd.amazon.eventstream),
// the binary framing of Amazon Bedrock's streaming responses.
//
// A message is a 12-byte prelude (total length, headers length, CRC32 of those 8 bytes), the headers,
// the payload, and a CRC32 of everything before it. All integers are big-endian; the checksums are
// CRC32 (IEEE).
package eventstream

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"
)

// Limits of the format.
const (
	preludeLen = 12
	crcLen     = 4
	// MaxMessage is the largest message accepted (16 MB of payload, 128 kB of headers, the framing).
	MaxMessage = 16*1024*1024 + 128*1024 + preludeLen + crcLen
	// MaxHeaders is the largest headers section accepted.
	MaxHeaders = 128 * 1024
)

// ValueType is a header value's type byte.
type ValueType byte

const (
	TypeTrue      ValueType = 0
	TypeFalse     ValueType = 1
	TypeByte      ValueType = 2
	TypeShort     ValueType = 3
	TypeInt       ValueType = 4
	TypeLong      ValueType = 5
	TypeBytes     ValueType = 6
	TypeString    ValueType = 7
	TypeTimestamp ValueType = 8
	TypeUUID      ValueType = 9
)

// Value is a header value; the field its Type names is set (Int for byte, short, int and long; Bool for
// true and false; Bytes for bytes; String for string; Time for timestamp, in milliseconds; UUID).
type Value struct {
	Type   ValueType
	Bool   bool
	Int    int64
	Bytes  []byte
	String string
	Time   time.Time
	UUID   [16]byte
}

// StringValue is a string header value.
func StringValue(s string) Value { return Value{Type: TypeString, String: s} }

// Header is one message header.
type Header struct {
	Name  string
	Value Value
}

// Message is one event-stream message.
type Message struct {
	Headers []Header
	Payload []byte
}

// Header returns the string value of a header, or "" when the message has no such string header.
func (m Message) Header(name string) string {
	for _, h := range m.Headers {
		if h.Name == name && h.Value.Type == TypeString {
			return h.Value.String
		}
	}
	return ""
}

// ErrChecksum is wrapped by the error a decoder returns when a checksum does not match.
var ErrChecksum = errors.New("eventstream: checksum mismatch")

// ErrTooLarge is wrapped by the error a decoder returns for a message larger than its maximum.
var ErrTooLarge = fmt.Errorf("eventstream: message too large: %w", wire.ErrEventTooLarge)

// initialBuffer is a decoder's first buffer size. It doubles the buffer to fit the largest message, up to
// its maximum, and keeps that high-water buffer while the stream runs (no shrink in the middle of a
// stream, which would regrow it for every large message of a stream that alternates large and small
// ones); it gives the buffer up at the end of input, at a read error, or at Close.
const initialBuffer = 1 << 10

// Decoder reads messages through one buffer it owns: a message (Next's, its headers' byte values, and
// NextBytes') is valid until the next call unless Copy is set.
type Decoder struct {
	r io.Reader
	// Copy has each message copied out of the buffer, for a caller that keeps messages.
	Copy bool
	// Max is the largest message accepted (MaxMessage when 0 or larger).
	Max int
	// Buffers lends the decoder its buffers (its Pool, else the library's), which it gives back when it
	// gives them up: before a read with nothing buffered (wire.ReadParked), at the end, at Close.
	Buffers  wire.Buffers
	buf      []byte               // lease.B
	lease    wire.Lease           // the buffer, lent while it holds bytes not consumed or the message read last
	probe    [wire.ProbeSize]byte // what a read waiting with nothing buffered reads into
	leave    bool                 // Next leaves a read with nothing buffered to its caller (wire.Parker)
	off, end int
	err      error
	headers  []Header
	hdrs     [4]Header // headers' first array: an event message has three
	last     []byte
	// grows counts the buffer's growths and transient is the largest old + new buffer size during one (both
	// exist for the copy): for the package's tests of the buffer policy
	grows, transient int
}

// Last is the whole message Next or NextBytes read last, as it came (prelude, headers, payload,
// checksum); valid as long as the message is.
func (d *Decoder) Last() []byte { return d.last }

// NewDecoder reads messages from r.
func NewDecoder(r io.Reader) *Decoder { return &Decoder{r: r} }

// Buffered is the number of bytes read from the input and not yet consumed.
func (d *Decoder) Buffered() int { return d.end - d.off }

// Ready reports whether Next returns without reading: a whole message is buffered (by its prelude's
// length, which Next checks), or the input has ended or failed.
func (d *Decoder) Ready() bool {
	if d.err != nil {
		return true
	}
	n := d.end - d.off
	return n >= preludeLen && n >= int(binary.BigEndian.Uint32(d.buf[d.off:d.off+4]))
}

// Close gives up the decoder's buffer.
func (d *Decoder) Close() { d.release() }

// release gives up the decoder's buffers, at the end of the stream or at Close.
func (d *Decoder) release() {
	d.lease.Return()
	d.buf, d.headers, d.last, d.off, d.end = nil, nil, nil, 0, 0
}

// Next reads the next message. It returns io.EOF when the input ends between messages, and an error
// wrapping io.ErrUnexpectedEOF when it ends inside one. The checksums are checked once.
func (d *Decoder) Next() (Message, error) {
	b, err := d.NextBytes()
	if err != nil {
		return Message{}, err
	}
	hs := d.headers[:0]
	switch {
	case d.Copy:
		hs = nil
	case hs == nil:
		hs = d.hdrs[:0]
	}
	hlen := binary.BigEndian.Uint32(b[4:8])
	hs, err = decodeHeaders(hs, b[preludeLen:preludeLen+hlen], d.Copy)
	if err != nil {
		return Message{}, err
	}
	if !d.Copy {
		d.headers = hs
	}
	return Message{Headers: hs, Payload: b[preludeLen+hlen : len(b)-crcLen]}, nil
}

// NextBytes reads the next message as it came (prelude, headers, payload, checksum), its checksums
// checked; errors as Next's.
func (d *Decoder) NextBytes() ([]byte, error) {
	if err := d.need(preludeLen); err != nil {
		return nil, err
	}
	prelude := d.buf[d.off : d.off+preludeLen]
	total := binary.BigEndian.Uint32(prelude[0:4])
	hlen := binary.BigEndian.Uint32(prelude[4:8])
	if got, want := crc32.ChecksumIEEE(prelude[:8]), binary.BigEndian.Uint32(prelude[8:12]); got != want {
		return nil, fmt.Errorf("%w: prelude crc %08x, computed %08x", ErrChecksum, want, got)
	}
	max := d.Max
	if max <= 0 || max > MaxMessage {
		max = MaxMessage
	}
	if total < preludeLen+crcLen || hlen > MaxHeaders || hlen > total-preludeLen-crcLen {
		return nil, fmt.Errorf("eventstream: bad lengths (total %d, headers %d)", total, hlen)
	}
	if int64(total) > int64(max) {
		return nil, fmt.Errorf("%w: %d bytes, the maximum is %d", ErrTooLarge, total, max)
	}
	if err := d.need(int(total)); err != nil {
		return nil, err
	}
	b := d.buf[d.off : d.off+int(total) : d.off+int(total)]
	end := total - crcLen
	if got, want := crc32.ChecksumIEEE(b[:end]), binary.BigEndian.Uint32(b[end:]); got != want {
		return nil, fmt.Errorf("%w: message crc %08x, computed %08x", ErrChecksum, want, got)
	}
	d.off += int(total)
	if d.Copy {
		b = append([]byte(nil), b...)
	}
	d.last = b
	return b, nil
}

// need reads until n bytes from off are buffered, growing the buffer as needed.
func (d *Decoder) need(n int) error {
	for d.end-d.off < n {
		if d.err != nil {
			clean := d.err == io.EOF && d.off == d.end
			d.release() // the stream is over: what is left of it is not a message
			if clean {
				return io.EOF
			}
			return cut(d.err)
		}
		if d.off == d.end {
			// nothing read and not consumed (the message read last no longer valid): the read, which may
			// wait for the upstream, holds no buffer
			if d.leave {
				return wire.ErrPark
			}
			d.park(n)
			continue
		}
		if d.off+n > len(d.buf) {
			size := max(len(d.buf), initialBuffer)
			for size < n {
				size *= 2
			}
			if size > len(d.buf) {
				nb := d.Buffers.Lend(size)
				d.end = copy(nb.B, d.buf[d.off:d.end])
				d.transient = max(d.transient, len(d.buf)+len(nb.B))
				d.lease.Return()
				d.lease, d.buf, d.off = nb, nb.B, 0
				d.grows++
			} else {
				d.end = copy(d.buf, d.buf[d.off:d.end])
				d.off = 0
			}
		}
		k, err := io.ReadAtLeast(d.r, d.buf[d.end:], 1)
		d.end += k
		if err != nil {
			d.err = err
		}
	}
	return nil
}

// park reads with nothing buffered into the probe, the buffer given back first (wire.ReadParked), then
// into a buffer lent again of at least n bytes.
func (d *Decoder) park(n int) {
	d.off, d.end = 0, 0
	k, err := 0, error(nil)
	for range 100 {
		if k, err = wire.ReadParked(d.r, &d.lease, d.probe[:]); k > 0 || err != nil {
			break
		}
	}
	if k == 0 && err == nil {
		err = io.ErrNoProgress
	}
	d.buf = nil
	if k > 0 {
		d.lease = d.Buffers.Lend(max(initialBuffer, n, k))
		d.buf = d.lease.B
		d.end = copy(d.buf, d.probe[:k])
	}
	if err != nil {
		d.err = err
	}
}

// LeaveWaits has Next leave a read with nothing buffered to its caller, who calls Park (wire.Parker).
func (d *Decoder) LeaveWaits() { d.leave = true }

// Park reads with nothing buffered, holding no buffer while it waits; a failed read is Next's to report.
func (d *Decoder) Park() {
	if d.err == nil && d.off == d.end {
		d.park(preludeLen)
	}
}

// Decode reads one whole encoded message.
func Decode(b []byte) (Message, error) { return decode(b, nil) }

// decode reads a message, its headers appended to hs.
func decode(b []byte, hs []Header) (Message, error) {
	if len(b) < preludeLen+crcLen {
		return Message{}, fmt.Errorf("eventstream: message cut short: %w", io.ErrUnexpectedEOF)
	}
	total := binary.BigEndian.Uint32(b[0:4])
	hlen := binary.BigEndian.Uint32(b[4:8])
	if got, want := crc32.ChecksumIEEE(b[:8]), binary.BigEndian.Uint32(b[8:12]); got != want {
		return Message{}, fmt.Errorf("%w: prelude crc %08x, computed %08x", ErrChecksum, want, got)
	}
	if int(total) != len(b) || hlen > total-preludeLen-crcLen {
		return Message{}, fmt.Errorf("eventstream: bad lengths (total %d, headers %d, %d bytes)", total, hlen, len(b))
	}
	end := total - crcLen
	if got, want := crc32.ChecksumIEEE(b[:end]), binary.BigEndian.Uint32(b[end:]); got != want {
		return Message{}, fmt.Errorf("%w: message crc %08x, computed %08x", ErrChecksum, want, got)
	}
	hs, err := decodeHeaders(hs, b[preludeLen:preludeLen+hlen], true)
	if err != nil {
		return Message{}, err
	}
	return Message{Headers: hs, Payload: b[preludeLen+hlen : end]}, nil
}

func cut(err error) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return fmt.Errorf("eventstream: message cut short: %w", io.ErrUnexpectedEOF)
	}
	return err
}

// common are the header names and values Bedrock sends, so that reading them allocates nothing.
var common = map[string]string{}

func init() {
	for _, s := range []string{":event-type", ":content-type", ":message-type", ":exception-type", ":error-code",
		":error-message", "chunk", "event", "exception", "error", "application/json", "messageStart",
		"contentBlockStart", "contentBlockDelta", "contentBlockStop", "messageStop", "metadata"} {
		common[s] = s
	}
}

func str(b []byte) string {
	if s, ok := common[string(b)]; ok {
		return s
	}
	return string(b)
}

// fixedSize is the size of a header value of a fixed-size type.
func fixedSize(t ValueType) int {
	switch t {
	case TypeByte:
		return 1
	case TypeShort:
		return 2
	case TypeInt:
		return 4
	case TypeLong, TypeTimestamp:
		return 8
	case TypeUUID:
		return 16
	}
	return 0
}

// decodeHeaders appends the headers of a headers section to hs; a bytes value is copied when own (else it
// is a subslice of b).
func decodeHeaders(hs []Header, b []byte, own bool) ([]Header, error) {
	bad := func(what string) error { return fmt.Errorf("eventstream: header %s runs past the headers", what) }
	for len(b) > 0 {
		nl := int(b[0])
		if len(b) < 1+nl+1 {
			return nil, bad("name")
		}
		h := Header{Name: str(b[1 : 1+nl])}
		t := ValueType(b[1+nl])
		b = b[2+nl:]
		h.Value.Type = t
		switch t {
		case TypeTrue, TypeFalse:
			h.Value.Bool = t == TypeTrue
		case TypeByte, TypeShort, TypeInt, TypeLong, TypeTimestamp, TypeUUID:
			n := fixedSize(t)
			if len(b) < n {
				return nil, bad(h.Name)
			}
			v := b[:n]
			b = b[n:]
			switch t {
			case TypeByte:
				h.Value.Int = int64(int8(v[0]))
			case TypeShort:
				h.Value.Int = int64(int16(binary.BigEndian.Uint16(v)))
			case TypeInt:
				h.Value.Int = int64(int32(binary.BigEndian.Uint32(v)))
			case TypeLong:
				h.Value.Int = int64(binary.BigEndian.Uint64(v))
			case TypeTimestamp:
				h.Value.Time = time.UnixMilli(int64(binary.BigEndian.Uint64(v))).UTC()
			case TypeUUID:
				copy(h.Value.UUID[:], v)
			}
		case TypeBytes, TypeString:
			if len(b) < 2 {
				return nil, bad(h.Name)
			}
			n := int(binary.BigEndian.Uint16(b))
			if len(b) < 2+n {
				return nil, bad(h.Name)
			}
			v := b[2 : 2+n]
			b = b[2+n:]
			if t == TypeBytes {
				h.Value.Bytes = v
				if own {
					h.Value.Bytes = append([]byte(nil), v...)
				}
			} else {
				h.Value.String = str(v)
			}
		default:
			return nil, fmt.Errorf("eventstream: header %s has unknown type %d", h.Name, t)
		}
		hs = append(hs, h)
	}
	return hs, nil
}

// encodeHeaders renders a headers section, as a message carries it.
func encodeHeaders(hb []byte, hs []Header) ([]byte, error) {
	start := len(hb)
	for _, h := range hs {
		if len(h.Name) == 0 || len(h.Name) > 255 {
			return nil, fmt.Errorf("eventstream: header name %q must be 1 to 255 bytes", h.Name)
		}
		hb = append(hb, byte(len(h.Name)))
		hb = append(hb, h.Name...)
		v := h.Value
		hb = append(hb, byte(v.Type))
		switch v.Type {
		case TypeTrue, TypeFalse:
		case TypeByte:
			hb = append(hb, byte(int8(v.Int)))
		case TypeShort:
			hb = binary.BigEndian.AppendUint16(hb, uint16(int16(v.Int)))
		case TypeInt:
			hb = binary.BigEndian.AppendUint32(hb, uint32(int32(v.Int)))
		case TypeLong:
			hb = binary.BigEndian.AppendUint64(hb, uint64(v.Int))
		case TypeTimestamp:
			hb = binary.BigEndian.AppendUint64(hb, uint64(v.Time.UnixMilli()))
		case TypeUUID:
			hb = append(hb, v.UUID[:]...)
		case TypeBytes, TypeString:
			n := len(v.Bytes)
			if v.Type == TypeString {
				n = len(v.String)
			}
			if n > 0xffff {
				return nil, fmt.Errorf("eventstream: header %s value too long", h.Name)
			}
			hb = binary.BigEndian.AppendUint16(hb, uint16(n))
			if v.Type == TypeString {
				hb = append(hb, v.String...)
			} else {
				hb = append(hb, v.Bytes...)
			}
		default:
			return nil, fmt.Errorf("eventstream: header %s has unknown type %d", h.Name, v.Type)
		}
	}
	if len(hb)-start > MaxHeaders {
		return nil, fmt.Errorf("eventstream: headers too long")
	}
	return hb, nil
}

var zeroPrelude [preludeLen]byte

// Reframe completes a message whose payload changed: b holds the message's prelude and headers as they
// were and then the new payload; its total length and the checksums are set.
func Reframe(b []byte) []byte {
	binary.BigEndian.PutUint32(b[0:4], uint32(len(b)+crcLen))
	binary.BigEndian.PutUint32(b[8:12], crc32.ChecksumIEEE(b[:8]))
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
}

// Encode renders a message.
func Encode(m Message) ([]byte, error) { return AppendEncode(nil, m) }

// AppendEncode renders a message at the end of dst.
func AppendEncode(dst []byte, m Message) ([]byte, error) {
	at := len(dst)
	out := append(dst, zeroPrelude[:]...)
	out, err := encodeHeaders(out, m.Headers)
	if err != nil {
		return nil, err
	}
	hlen := len(out) - at - preludeLen
	total := preludeLen + hlen + len(m.Payload) + crcLen
	if total > MaxMessage {
		return nil, fmt.Errorf("eventstream: message too long")
	}
	binary.BigEndian.PutUint32(out[at:], uint32(total))
	binary.BigEndian.PutUint32(out[at+4:], uint32(hlen))
	binary.BigEndian.PutUint32(out[at+8:], crc32.ChecksumIEEE(out[at:at+8]))
	out = append(out, m.Payload...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[at:])), nil
}

// Write encodes a message to w, in one Write call; it never flushes.
func Write(w io.Writer, m Message) error {
	b, err := Encode(m)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}
