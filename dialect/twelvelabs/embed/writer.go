package embed

import (
	"encoding/json"
	"strconv"

	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
)

// writer writes a JSON body as segments: the JSON text as it is, and inline media as lazy base64 segments
// (body.Base64) that alias the media's bytes. A segment never covers bytes written after it was cut, so
// the text buffer may grow freely.
type writer struct {
	buf   []byte
	cut   int // the start of the text not yet in a segment
	segs  []body.Segment
	first []bool // per open object or array: no member written yet
}

func (w *writer) open(c byte) {
	w.buf = append(w.buf, c)
	w.first = append(w.first, true)
}

func (w *writer) close(c byte) {
	w.buf = append(w.buf, c)
	w.first = w.first[:len(w.first)-1]
}

func (w *writer) sep() {
	n := len(w.first) - 1
	if !w.first[n] {
		w.buf = append(w.buf, ',')
	}
	w.first[n] = false
}

// key writes a member's name and colon; the value follows.
func (w *writer) key(name string) {
	w.sep()
	w.buf = wire.AppendJSONString(w.buf, []byte(name))
	w.buf = append(w.buf, ':')
}

// elem starts an array element.
func (w *writer) elem() { w.sep() }

// value writes a value that cannot fail to marshal.
func (w *writer) value(v any) {
	switch x := v.(type) {
	case json.RawMessage:
		w.buf = append(w.buf, x...)
	case string:
		w.buf = wire.AppendJSONString(w.buf, []byte(x))
	case int:
		w.buf = strconv.AppendInt(w.buf, int64(x), 10)
	case bool:
		w.buf = strconv.AppendBool(w.buf, x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			panic(err)
		}
		w.buf = append(w.buf, b...)
	}
}

func (w *writer) member(name string, v any) {
	w.key(name)
	w.value(v)
}

// base64String writes data as a JSON string of standard base64, encoded lazily as the body is read.
func (w *writer) base64String(data []byte) {
	w.buf = append(w.buf, '"')
	w.flush()
	w.segs = append(w.segs, body.Base64(data))
	w.buf = append(w.buf, '"')
}

func (w *writer) flush() {
	if len(w.buf) > w.cut {
		w.segs = append(w.segs, body.Raw(w.buf[w.cut:len(w.buf):len(w.buf)]))
		w.cut = len(w.buf)
	}
}

// ordered writes the members of x named in order, in that order, then the other members (not private
// markers, not in skip) in name order.
func (w *writer) ordered(x map[string]json.RawMessage, order []string, skip ...string) {
	for _, k := range order {
		if v, ok := x[k]; ok {
			w.member(k, v)
		}
	}
	for _, k := range wire.SortedKeys(x) {
		if wirejson.Private(k) || contains(order, k) || contains(skip, k) {
			continue
		}
		w.member(k, x[k])
	}
}

func (w *writer) body() body.Body {
	w.flush()
	return body.New(w.segs...)
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
