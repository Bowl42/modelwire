package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

// KindOfStatus classifies an HTTP status when the body does not say.
func KindOfStatus(status int) neutral.ErrorKind {
	switch {
	case status == 400 || status == 422:
		return neutral.ErrInvalidRequest
	case status == 401:
		return neutral.ErrAuthentication
	case status == 402:
		return neutral.ErrPayment
	case status == 403:
		return neutral.ErrPermission
	case status == 404:
		return neutral.ErrNotFound
	case status == 413:
		return neutral.ErrTooLarge
	case status == 429:
		return neutral.ErrRateLimit
	case status == 503 || status == 529:
		return neutral.ErrOverloaded
	case status == 504 || status == 408:
		return neutral.ErrTimeout
	case status >= 500:
		return neutral.ErrServer
	}
	return neutral.ErrOther
}

// ResponseTime is when a response was made: its Date header, else now.
func ResponseTime(h http.Header) time.Time {
	if d := h.Get(HeaderDate); d != "" {
		if t, err := http.ParseTime(d); err == nil {
			return t
		}
	}
	return time.Now()
}

// RetryAfter reads the Retry-After header (RFC 9110 section 10.2.3): a number of seconds, or an HTTP date
// measured from the response's Date header (else now). Zero when it is absent, malformed or past.
func RetryAfter(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get(HeaderRetryAfter))
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseFloat(v, 64); err == nil {
		if n <= 0 || math.IsInf(n, 0) || math.IsNaN(n) {
			return 0
		}
		return time.Duration(n * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(ResponseTime(h)); d > 0 {
			return d
		}
	}
	return 0
}

// Until is the time from a response's making (ResponseTime) to t; zero when t is not after it.
func Until(h http.Header, t time.Time) time.Duration {
	if d := t.Sub(ResponseTime(h)); d > 0 {
		return d
	}
	return 0
}

// KeepMembers keeps, in e.Extra under e.Origin, the members of a JSON object the codec does not model
// (not among known), each under its name with prefix (Origin's codec reads them back with KeptMembers).
// Objects that do not parse keep nothing.
func KeepMembers(e *neutral.Error, obj []byte, prefix string, known ...string) {
	if !IsObject(obj) {
		return
	}
	it := jsonscan.Open(obj)
	for m, ok := it.Next(); ok; m, ok = it.Next() {
		k := memberName(m)
		skip := false
		for _, x := range known {
			skip = skip || x == k
		}
		if !skip {
			// a member named twice is kept as it is last, as a decoder into a map takes it
			e.Extra.Set(e.Origin, prefix+k, append(json.RawMessage(nil), obj[m.Start:m.End]...))
		}
	}
}

// IsObject reports whether b is one valid JSON object (white space around it allowed): what
// encoding/json decodes into a map without an error, null aside.
func IsObject(b []byte) bool {
	i := jsonscan.SkipSpace(b, 0)
	return i < len(b) && b[i] == '{' && json.Valid(b)
}

// memberName is a member's name as encoding/json decodes it (invalid UTF-8 as U+FFFD).
func memberName(m jsonscan.Member) string {
	if utf8.Valid(m.Key) {
		return m.Name()
	}
	var s string
	_ = json.Unmarshal(append(append([]byte{'"'}, m.Key...), '"'), &s)
	return s
}

// KeptMembers returns the members KeepMembers kept with prefix for the dialect own, by name without the
// prefix; nil for an error of another origin.
func KeptMembers(e *neutral.Error, own, prefix string) map[string]json.RawMessage {
	if e == nil || e.Origin != own {
		return nil
	}
	var out map[string]json.RawMessage
	for k, v := range e.Extra.Of(own) {
		name, ok := strings.CutPrefix(k, prefix)
		if !ok || name == "" || prefix == "" && strings.HasPrefix(k, BodyMember) {
			continue
		}
		if out == nil {
			out = map[string]json.RawMessage{}
		}
		out[name] = v
	}
	return out
}

// BodyMember is the prefix of the Extra keys a codec keeps the members of an error body beside its error
// object under (Anthropic's request_id), where the error object is not the whole body.
const BodyMember = "/"

// Merge adds kept members to an object a codec writes, leaving the members it set alone.
func Merge(obj map[string]any, kept map[string]json.RawMessage) map[string]any {
	for k, v := range kept {
		if _, set := obj[k]; !set {
			obj[k] = v
		}
	}
	return obj
}

// ExtendError adds members to an encoded error body: into the object under "error" where the body has one
// (the dialects that wrap their error object), else into the body itself; a member the body already has
// is replaced. A server writes members of its own into an error body this way (the neutral reason and
// category of a *neutral.Error, say).
func ExtendError(w *Response, members map[string]any) error {
	if w == nil || len(members) == 0 {
		return nil
	}
	var body map[string]json.RawMessage
	d := json.NewDecoder(bytes.NewReader(w.Body))
	d.UseNumber()
	if err := d.Decode(&body); err != nil || body == nil {
		return errors.New("dialect: the error body is not a JSON object")
	}
	target := body
	var inner map[string]json.RawMessage
	if raw, ok := body["error"]; ok && json.Unmarshal(raw, &inner) == nil && inner != nil {
		target = inner
	}
	keys := make([]string, 0, len(members))
	for k := range members {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b, err := json.Marshal(members[k])
		if err != nil {
			return err
		}
		target[k] = b
	}
	if inner != nil {
		b, err := json.Marshal(inner)
		if err != nil {
			return err
		}
		body["error"] = b
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	w.Body = b
	return nil
}
