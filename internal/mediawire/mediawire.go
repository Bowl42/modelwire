// Package mediawire holds what the media codecs share: Extra handling, form values as JSON, file names
// for uploads, and SSE event writing.
package mediawire

import (
	"bytes"
	"encoding/json"
	"mime"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Wire returns a dialect's Extra fields without the codec's private markers.
func Wire(x neutral.Extra, dialect string) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for k, v := range x.Of(dialect) {
		if wirejson.Private(k) {
			continue
		}
		if out == nil {
			out = map[string]json.RawMessage{}
		}
		out[k] = v
	}
	return out
}

// Mark returns a codec's private marker ("@name") as a string; "" when absent.
func Mark(x neutral.Extra, dialect, name string) string {
	var s string
	_ = json.Unmarshal(x.Of(dialect)["@"+name], &s)
	return s
}

// SetMark sets a codec's private marker.
func SetMark(x *neutral.Extra, dialect, name, value string) { x.Set(dialect, "@"+name, JSON(value)) }

// Keep stores the fields a decoder did not take in Extra.
func Keep(x *neutral.Extra, dialect string, rest map[string]json.RawMessage) {
	for k, v := range rest {
		x.Set(dialect, k, v)
	}
}

// JSON marshals a value that cannot fail to marshal.
func JSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// FormValue renders a JSON value as a form field value: strings unquoted, the rest as JSON text.
func FormValue(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// FormJSON reads a form field value as the JSON value it stands for: a number or boolean as such, any
// other text as a string.
func FormJSON(v string) json.RawMessage {
	if v == "true" || v == "false" {
		return json.RawMessage(v)
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil && json.Valid([]byte(v)) {
		return json.RawMessage(v)
	}
	return JSON(v)
}

// FileName is the name to upload media under: its own, else base plus the extension of its MIME type.
func FileName(m neutral.Media, base string) string {
	if m.Filename != "" {
		return m.Filename
	}
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif",
		"audio/mpeg": ".mp3", "audio/mp3": ".mp3", "audio/wav": ".wav", "audio/x-wav": ".wav", "audio/flac": ".flac",
		"audio/ogg": ".ogg", "audio/webm": ".webm", "audio/mp4": ".m4a", "audio/m4a": ".m4a", "video/mp4": ".mp4",
		"video/webm": ".webm"}[strings.ToLower(m.MIMEType)]
	if ext == "" {
		if exts, _ := mime.ExtensionsByType(m.MIMEType); len(exts) > 0 {
			ext = exts[0]
		}
	}
	return base + ext
}

// Keys lists a JSON object's keys in the order written.
func Keys(b []byte) []string {
	d := json.NewDecoder(bytes.NewReader(b))
	var keys []string
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return keys
		}
		keys = append(keys, t.(string))
		var skip json.RawMessage
		if d.Decode(&skip) != nil {
			return keys
		}
	}
	return keys
}

// Shift moves the decimal point of a non-negative decimal string by places (left when negative), exactly:
// Shift("2000000", -10) is "0.0002".
func Shift(dec string, places int) string {
	intPart, frac, _ := strings.Cut(dec, ".")
	digits := intPart + frac
	point := len(intPart) + places
	for point <= 0 {
		digits, point = "0"+digits, point+1
	}
	for point > len(digits) {
		digits += "0"
	}
	i, f := strings.TrimLeft(digits[:point], "0"), strings.TrimRight(digits[point:], "0")
	if i == "" {
		i = "0"
	}
	if f == "" {
		return i
	}
	return i + "." + f
}

// SortedKeys lists a map's keys in order.
func SortedKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
