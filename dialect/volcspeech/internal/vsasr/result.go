package vsasr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	markAudioInfo = "@audio_info"
	markResult    = "@result"
)

// resultSpec tells a recognition result body: it carries audio_info or result.
var resultSpec = &patch.Spec{Identity: []patch.Ident{patch.AnyOf("audio_info", "result")}}

// ScanResult tells a recognition result body from one that is not (wire.BodyPatcher.ScanBody): it
// carries audio_info or result, read in one pass over its top-level members that stops at the first; it
// reports no usage and names no model. The audio's length, as Result reads it: one that is no count of
// milliseconds is named in the usage's Unread.
func ScanResult(b []byte) (wire.BodyScan, error) {
	bs, err := resultSpec.ScanBody(b)
	if err != nil {
		return bs, err
	}
	if v, ok := vsapi.LastPath(b, "audio_info", "duration"); ok && !jsonscan.IsNull(v) {
		if v = bytes.TrimSpace(v); !durationOK(v) {
			bs.AddUnread(durationName, v, neutral.UsageCount{})
		}
	}
	return bs, nil
}

// durationName is where the audio's length is (neutral.UnreadCount.Name). It stands for the answer's
// Seconds, no count of the usage: its unread entry names no count (the zero neutral.UsageCount).
const durationName = "audio_info.duration"

// durationOK reports whether v, audio_info.duration (the audio's length), is an integer count of
// milliseconds, 0 or more.
func durationOK(v []byte) bool {
	n, ok := jsonscan.Int(v)
	return ok && n >= 0
}

// Result reads a recognition result body into r.
func (x Dialect) Result(b []byte, r *neutral.TranscriptionResponse) error {
	o, err := vsapi.ParseLax(b)
	if err != nil {
		return err
	}
	if raw, ok := o.TakeRaw("audio_info"); ok && !jsonscan.IsNull(raw) {
		info, err := vsapi.ParseLax(raw)
		if err != nil {
			return fmt.Errorf("audio_info: %w", err)
		}
		if v, ok := info["duration"]; ok && !jsonscan.IsNull(v) {
			// the audio's length (Seconds), which a call is billed by: one that is no count of
			// milliseconds is left out (no Seconds), named in the usage's Unread and kept as it came
			if durationOK(v) {
				s := neutral.Decimal(mediawire.Shift(string(v), -3))
				r.Seconds = &s
				delete(info, "duration")
			} else {
				if r.Usage == nil {
					r.Usage = &neutral.Usage{}
				}
				r.Usage.AddUnread(durationName, v, neutral.UsageCount{})
			}
		}
		keep(&r.Extra, x.Name, markAudioInfo, info)
	}
	if raw, ok := o.TakeRaw("result"); ok && !jsonscan.IsNull(raw) {
		res, err := vsapi.ParseLax(raw)
		if err != nil {
			return fmt.Errorf("result: %w", err)
		}
		if _, err := res.Take("text", &r.Text); err != nil {
			return fmt.Errorf("result.text: %w", err)
		}
		if raw, ok := res.TakeRaw("utterances"); ok && !jsonscan.IsNull(raw) {
			if err := x.utterances(raw, r); err != nil {
				return fmt.Errorf("result.utterances: %w", err)
			}
		}
		keep(&r.Extra, x.Name, markResult, res)
	}
	mediawire.Keep(&r.Extra, x.Name, o.Rest())
	return nil
}

// ms reads a time in milliseconds as seconds (a presentation value).
func ms(raw json.RawMessage) (float64, error) {
	f, err := strconv.ParseFloat(string(raw), 64)
	return f / 1000, err
}

func (x Dialect) utterances(raw []byte, r *neutral.TranscriptionResponse) error {
	var us []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &us); err != nil {
		return err
	}
	for i, u := range us {
		seg := neutral.Segment{ID: "s" + strconv.Itoa(i)}
		if v, ok := u["text"]; ok {
			if err := json.Unmarshal(v, &seg.Text); err != nil {
				return fmt.Errorf("text: %w", err)
			}
			delete(u, "text")
		}
		var err error
		for _, f := range [...]struct {
			name string
			v    *float64
		}{{"start_time", &seg.Start}, {"end_time", &seg.End}} {
			if v, ok := u[f.name]; ok {
				if *f.v, err = ms(v); err != nil {
					return fmt.Errorf("%s: %w", f.name, err)
				}
				delete(u, f.name)
			}
		}
		if v, ok := u["words"]; ok && !jsonscan.IsNull(v) {
			var ws []map[string]json.RawMessage
			if err := json.Unmarshal(v, &ws); err != nil {
				return fmt.Errorf("words: %w", err)
			}
			for _, w := range ws {
				word := neutral.Word{SegmentID: seg.ID}
				if v, ok := w["text"]; ok {
					if err := json.Unmarshal(v, &word.Text); err != nil {
						return fmt.Errorf("words.text: %w", err)
					}
					delete(w, "text")
				}
				for _, f := range [...]struct {
					name string
					v    *float64
				}{{"start_time", &word.Start}, {"end_time", &word.End}} {
					if v, ok := w[f.name]; ok {
						if *f.v, err = ms(v); err != nil {
							return fmt.Errorf("words.%s: %w", f.name, err)
						}
						delete(w, f.name)
					}
				}
				for _, k := range wire.SortedKeys(w) {
					word.Extra.Set(x.Name, k, w[k])
				}
				r.Words = append(r.Words, word)
			}
			delete(u, "words")
		}
		for _, k := range wire.SortedKeys(u) {
			seg.Extra.Set(x.Name, k, u[k])
		}
		r.Segments = append(r.Segments, seg)
	}
	return nil
}

// HasResult reports whether a response carries a result to write.
func (x Dialect) HasResult(r *neutral.TranscriptionResponse) bool {
	kept := r.Extra.Of(x.Name)
	return r.Text != "" || len(r.Segments) > 0 || len(r.Words) > 0 || r.Seconds != nil || kept[markResult] != nil || kept[markAudioInfo] != nil
}

// millis is a time in seconds as whole milliseconds.
func millis(s float64) json.RawMessage {
	return json.RawMessage(strconv.FormatInt(int64(math.Round(s*1000)), 10))
}

// object writes the members of m in name order.
func appendObject(b []byte, m map[string]json.RawMessage) []byte {
	b = append(b, '{')
	for i, k := range wire.SortedKeys(m) {
		if i > 0 {
			b = append(b, ',')
		}
		n, _ := json.Marshal(k)
		b = append(append(append(b, n...), ':'), m[k]...)
	}
	return append(b, '}')
}

// with is a copy of kept members with more set.
func with(kept map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(kept)+4)
	for k, v := range kept {
		out[k] = v
	}
	return out
}

func marshal(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// ResultBody writes a response's result body (members in name order, as the pages' examples have them).
func (x Dialect) ResultBody(r *neutral.TranscriptionResponse) []byte {
	top := with(nil)
	for k, v := range mediawire.Wire(r.Extra, x.Name) {
		top[k] = v
	}
	info := with(object(r.Extra, x.Name, markAudioInfo))
	if r.Seconds != nil {
		info["duration"] = json.RawMessage(neutral.RatDecimal(new(big.Rat).Mul(r.Seconds.Rat(), big.NewRat(1000, 1))))
	}
	if len(info) > 0 {
		top["audio_info"] = appendObject(nil, info)
	}
	res := with(object(r.Extra, x.Name, markResult))
	res["text"] = marshal(r.Text)
	if len(r.Segments) > 0 {
		b := []byte{'['}
		for i := range r.Segments {
			s := &r.Segments[i]
			if i > 0 {
				b = append(b, ',')
			}
			u := with(s.Extra.Of(x.Name))
			u["text"], u["start_time"], u["end_time"] = marshal(s.Text), millis(s.Start), millis(s.End)
			var ws []byte
			for _, w := range r.Words {
				if w.SegmentID != s.ID && !(len(r.Segments) == 1 && w.SegmentID == "") {
					continue
				}
				m := with(w.Extra.Of(x.Name))
				m["text"], m["start_time"], m["end_time"] = marshal(w.Text), millis(w.Start), millis(w.End)
				if ws == nil {
					ws = []byte{'['}
				} else {
					ws = append(ws, ',')
				}
				ws = appendObject(ws, m)
			}
			if ws != nil {
				u["words"] = append(ws, ']')
			}
			b = appendObject(b, u)
		}
		res["utterances"] = append(b, ']')
	}
	top["result"] = appendObject(nil, res)
	return appendObject(nil, top)
}
