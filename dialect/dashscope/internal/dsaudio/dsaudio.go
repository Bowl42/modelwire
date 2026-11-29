// Package dsaudio holds what the DashScope speech and transcription codecs share beyond dsapi: the strict
// reading of a request body (a member named twice is an error), exact durations from milliseconds, the
// server-sent-event writer and raw writer of DashScope's stream framing (id, event, the :HTTP_STATUS
// comment, data), and a body that carries a media's bytes as a lazy base64 data: URL inside JSON.
package dsaudio

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/transcript"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckDuplicates reports the first member named twice in any object of the JSON value b (a request body
// naming model twice is not one request); nil when there is none. b must be valid JSON as far as it is
// scanned; a syntax error is returned as it is.
func CheckDuplicates(dialect string, b []byte) error {
	var names []string
	_, err := dup(b, jsonscan.SkipSpace(b, 0), &names, dialect)
	return err
}

// dup scans the value at b[i], returning where it ends.
func dup(b []byte, i int, names *[]string, dialect string) (int, error) {
	i = jsonscan.SkipSpace(b, i)
	if i >= len(b) {
		return 0, jsonscan.ErrSyntax
	}
	switch b[i] {
	case '{':
		mark := len(*names)
		var inner error
		end, err := jsonscan.Each(b, i, func(m jsonscan.Member) bool {
			name := string(m.Key)
			if bytes.IndexByte(m.Key, '\\') >= 0 {
				name = m.Name()
			}
			for _, n := range (*names)[mark:] {
				if n == name {
					inner = fmt.Errorf("%s: the body names %q twice in one object", dialect, name)
					return false
				}
			}
			*names = append(*names, name)
			if c := b[m.Start]; c == '{' || c == '[' {
				if _, inner = dup(b, m.Start, names, dialect); inner != nil {
					return false
				}
			}
			return true
		})
		*names = (*names)[:mark]
		if inner != nil {
			return 0, inner
		}
		return end, err
	case '[':
		var inner error
		end, err := jsonscan.Elements(b, i, func(start, _ int) bool {
			if c := b[start]; c == '{' || c == '[' {
				_, inner = dup(b, start, names, dialect)
			}
			return inner == nil
		})
		if inner != nil {
			return 0, inner
		}
		return end, err
	}
	return jsonscan.Skip(b, i)
}

// CheckPath reports a request path that is not the dialect's (an empty path is taken as the dialect's).
func CheckPath(dialect, path, want string) error {
	p, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "?")
	if p != "" && p != want {
		return fmt.Errorf("%s: not its path: %s", dialect, path)
	}
	return nil
}

// Millis is n milliseconds as exact decimal seconds.
func Millis(n int64) neutral.Decimal {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n/1000, 10)
	if f := n % 1000; f != 0 {
		frac := strconv.FormatInt(f+1000, 10)[1:]
		s += "." + strings.TrimRight(frac, "0")
	}
	if neg {
		s = "-" + s
	}
	return neutral.Decimal(s)
}

// Seconds is n milliseconds as presentation seconds.
func Seconds(ms int64) float64 { return float64(ms) / 1000 }

// MillisOf is presentation seconds as whole milliseconds (rounded to the nearest), for writing times
// read from milliseconds back.
func MillisOf(s float64) int64 {
	if s < 0 {
		return int64(s*1000 - 0.5)
	}
	return int64(s*1000 + 0.5)
}

// ---------------------------------------------------------------- media in JSON

// Sentinel is the string a codec writes where a media's base64 data: URL goes in a JSON body: MediaBody
// splits the body there. It cannot come from a caller's text (it holds NUL characters, which JSON
// escapes).
const Sentinel = "\x00modelwire-media\x00"

// sentinelJSON is Sentinel as a JSON string.
var sentinelJSON = []byte(`"\u0000modelwire-media\u0000"`)

// MediaBody returns the body js with the JSON string Sentinel replaced by m as a URL: m's URL as it is, or
// its bytes as a data: URL whose base64 is a lazy segment over m.Data (not copied, not encoded until read).
// js holds Sentinel once, or not at all (then js is the body).
func MediaBody(js []byte, m neutral.Media) body.Body {
	return MediaBodies(js, []neutral.Media{m})
}

// MediaBodies is MediaBody for a body holding Sentinel once per media of ms: the k-th Sentinel is replaced
// by ms[k] (a Sentinel beyond the last media is left as it is).
func MediaBodies(js []byte, ms []neutral.Media) body.Body {
	var segs []body.Segment
	for _, m := range ms {
		i := bytes.Index(js, sentinelJSON)
		if i < 0 {
			break
		}
		segs = append(segs, body.Raw(js[:i]))
		js = js[i+len(sentinelJSON):]
		if m.Data == nil {
			u, _ := json.Marshal(m.URL)
			segs = append(segs, body.Raw(u))
			continue
		}
		head := append([]byte(`"data:`), m.MIMEType...)
		if t, _ := json.Marshal(m.MIMEType); len(t) != len(m.MIMEType)+2 {
			// a media type that JSON escapes: write its escaped text
			head = append([]byte(`"data:`), t[1:len(t)-1]...)
		}
		head = append(head, ";base64,"...)
		segs = append(segs, body.Raw(head), body.Base64(m.Data), body.Raw([]byte{'"'}))
	}
	if segs == nil {
		return body.Bytes(js)
	}
	return body.New(append(segs, body.Raw(js))...)
}

// ---------------------------------------------------------------- server-sent events

// EventNames are the event names of DashScope streams.
var EventNames = sse.NewNames("result", dsapi.ErrorEvent)

// Writer writes DashScope's server-sent events (id:N, event:result or error, :HTTP_STATUS/N, data) from a
// buffer it reuses.
type Writer struct {
	w  io.Writer
	id int
	b  []byte
}

// NewWriter writes to w.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// Result writes one result event with data (one line of JSON).
func (s *Writer) Result(data []byte) error { return s.event("result", 200, data) }

// Error writes an error event: the error object of origin's error body, with its HTTP status.
func (s *Writer) Error(origin string, e *neutral.Error) error {
	status := e.Status
	if status == 0 {
		status = 500
	}
	return s.event(dsapi.ErrorEvent, status, dsapi.ErrorBody(origin, e))
}

func (s *Writer) event(name string, status int, data []byte) error {
	s.id++
	b := strconv.AppendInt(append(s.b[:0], "id:"...), int64(s.id), 10)
	b = append(append(append(b, "\nevent:"...), name...), "\n:HTTP_STATUS/"...)
	b = strconv.AppendInt(b, int64(status), 10)
	b = append(b, '\n')
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			b = append(append(append(b, "data:"...), data...), '\n')
			break
		}
		b = append(append(append(b, "data:"...), data[:i]...), '\n')
		data = data[i+1:]
	}
	s.b = append(b, '\n')
	_, err := s.w.Write(s.b)
	return err
}

// Comment writes a comment (a heartbeat).
func (s *Writer) Comment() error {
	_, err := io.WriteString(s.w, ":\n\n")
	return err
}

// RawWriter writes wire events as DashScope frames them (a passthrough): the event's frame as it came, else
// id, event, the HTTP status comment and the data.
type RawWriter struct {
	w   io.Writer
	buf []byte
}

// NewRawWriter writes to w.
func NewRawWriter(w io.Writer) *RawWriter { return &RawWriter{w: w} }

func (r *RawWriter) Write(ev wire.RawEvent) error {
	if ev.Frame != nil {
		_, err := r.w.Write(ev.Frame)
		return err
	}
	b := r.buf[:0]
	if ev.Comment {
		b = append(append(append(b, ':'), ev.Data...), "\n\n"...)
	} else {
		if ev.ID != nil {
			b = append(append(append(b, "id:"...), ev.ID...), '\n')
		}
		if ev.Name != "" {
			b = append(append(append(b, "event:"...), ev.Name...), '\n')
		}
		status := 200
		if ev.Name == dsapi.ErrorEvent {
			status = dsapi.StreamError("", ev.Data).Status
		}
		if status != 0 {
			b = append(strconv.AppendInt(append(b, ":HTTP_STATUS/"...), int64(status), 10), '\n')
		}
		data := ev.Data
		for {
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				b = append(append(append(b, "data:"...), data...), '\n')
				break
			}
			b = append(append(append(b, "data:"...), data[:i]...), '\n')
			data = data[i+1:]
		}
		b = append(b, '\n')
	}
	r.buf = b
	_, err := r.w.Write(b)
	return err
}

// NewRawReader reads DashScope's server-sent events.
func NewRawReader(r io.Reader, buf wire.Buffers) wire.RawReader {
	return sse.NewRawEvents(r, buf, EventNames)
}

// StreamError reads an error event's data as origin's error; its HTTP status comes from the event's
// :HTTP_STATUS comment, which the reader does not keep, so it is the code's status where known.
func StreamError(origin string, data []byte) *neutral.Error { return dsapi.StreamError(origin, data) }

// ErrNotObject is returned for a body or event that is not a JSON object.
var ErrNotObject = errors.New("not a JSON object")

// ---------------------------------------------------------------- appending JSON

// AppendString appends s as a JSON string.
func AppendString(b []byte, s string) []byte {
	return transcript.AppendString(b, s)
}

// AppendKey appends `,"name":` (without the comma right after an opening brace or bracket, or at the start).
func AppendKey(b []byte, name string) []byte {
	if n := len(b); n > 0 && b[n-1] != '{' && b[n-1] != '[' {
		b = append(b, ',')
	}
	b = append(append(append(b, '"'), name...), '"')
	return append(b, ':')
}

// AppendInt appends `"name":n` with AppendKey's comma rule.
func AppendInt(b []byte, name string, n int64) []byte {
	return strconv.AppendInt(AppendKey(b, name), n, 10)
}

// AppendRaw appends `"name":raw`.
func AppendRaw(b []byte, name string, raw []byte) []byte { return append(AppendKey(b, name), raw...) }
