// Package dsspeech holds what DashScope's two speech dialects share (dashscope.speech_synthesizer and
// dashscope.qwen_tts): the answer {"request_id", "output": {"finish_reason", "audio": {"data", "url",
// "id", "expires_at"}, ...}, "usage": {...}}, read whole or as server-sent events (X-DashScope-SSE:
// enable), written back, forwarded with a patch, and read as it arrives (wire.AudioBodies).
//
// Both pages state the same answer: a whole answer carries the audio by URL (output.audio.data is the
// empty string, url the complete file, valid 24 hours, expires_at its Unix expiry, id the audio's id); a
// stream's events carry base64 audio in output.audio.data and its last event (finish_reason "stop")
// carries the URL of the whole audio with data empty. finish_reason is the string "null" while synthesis
// runs. usage counts what is billed: characters (Units text_in_characters), input_tokens and output_tokens
// where the model is billed by tokens (with Reported); total_tokens and anything else stay in the usage's
// Extra.
//
// The SpeechSynthesizer stream also names each event's sub-event in output.type (sentence-begin,
// sentence-synthesis, sentence-end) with output.original_text (the sentence's text) and output.sentence
// {index, words[{text, begin_index, end_index, begin_time, end_time}]}: which of the events carries the
// words is not documented, so every event whose sentence lists words gives a timing event of those words
// (times in milliseconds, read as seconds; the word's begin_index and end_index kept in its Extra); a
// sentence-end event also gives the sentence (ID its index, Text its original_text, or that of the
// sentence-begin of the same index).
package dsspeech

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Extra keys of a decoded answer, under the dialect: the request id; the output's members the codec does
// not read, as one object; the audio object's members it does not read (id, expires_at, an empty data),
// as one object. Other top-level members are kept by name.
const (
	keyRequestID = "request_id"
	keyOutput    = "output"
	keyAudio     = "audio"
)

// DecodeResponse reads a whole answer.
func DecodeResponse(name string, body []byte) (*neutral.SpeechResponse, error) {
	if err := truncatedJSON(name, body); err != nil {
		return nil, err
	}
	r, err := dsapi.ParseResponse(name, body)
	if err != nil {
		return nil, err
	}
	if _, ok := r.Top["code"]; ok && r.Output == nil {
		var code string
		_ = json.Unmarshal(r.Top["code"], &code)
		if code != "" {
			return nil, dsapi.DecodeError(name, &wire.Response{Body: body})
		}
	}
	resp := &neutral.SpeechResponse{Origin: name}
	if r.Output != nil {
		if raw, ok := r.Output.TakeRaw("audio"); ok && !jsonIsNull(raw) {
			a, err := wirejson.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("%s response: audio: %w", name, err)
			}
			if err := takeAudio(name, a, &resp.Audio); err != nil {
				return nil, err
			}
			if len(a) > 0 {
				resp.Extra.Set(name, keyAudio, mustObject(a))
			}
		}
		if len(r.Output) > 0 {
			resp.Extra.Set(name, keyOutput, mustObject(r.Output))
		}
	}
	if r.Usage != nil {
		resp.Usage = Usage(name, r.Usage, r.UsageRaw)
	}
	if r.RequestID != "" {
		resp.Extra.Set(name, keyRequestID, mediawire.JSON(r.RequestID))
	}
	mediawire.Keep(&resp.Extra, name, r.Top.Rest())
	return resp, nil
}

// takeAudio reads the audio object's url and data (decoded; an empty data stays in the object, so that it
// is written back).
func takeAudio(name string, a wirejson.Object, m *neutral.Media) error {
	m.URL = a.String("url")
	if raw, ok := a["data"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return fmt.Errorf("%s response: audio.data: %w", name, err)
		}
		if s != "" {
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return fmt.Errorf("%s response: audio.data: %w", name, err)
			}
			m.Data = b
			delete(a, "data")
		}
	}
	return nil
}

// DecodeUsage reads a usage object on its own as the response and stream decoders read one (Usage); only
// an object that cannot be read at all is an error.
func DecodeUsage(name string, raw []byte) (*neutral.Usage, error) {
	o, err := dsapi.ParseUsage(name, raw)
	if err != nil {
		return nil, err
	}
	return Usage(name, o, raw), nil
}

// Usage reads a usage object: characters as Units text_in_characters, input_tokens and output_tokens
// with Reported; the rest in the usage's Extra. The pages type all three as integers
// (https://www.alibabacloud.com/help/en/model-studio/qwen-tts-api,
// https://help.aliyun.com/en/model-studio/cosyvoice-tts-http-api): one that is not (a string, a fraction,
// a negative number) is left out and named in Unread, kept in Extra as it came.
func Usage(name string, o wirejson.Object, raw json.RawMessage) *neutral.Usage {
	u := &neutral.Usage{Raw: raw}
	var chars int
	if dsapi.ReadCount(u, o, "characters", &chars, neutral.CountIn(neutral.UsageUnits, "text_in_characters")) {
		u.Units = map[string]neutral.Decimal{"text_in_characters": neutral.Decimal(strconv.Itoa(chars))}
	}
	dsapi.ReadCount(u, o, "input_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	dsapi.ReadCount(u, o, "output_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	mediawire.Keep(&u.Extra, name, o.Rest())
	return u
}

// AppendUsage appends a usage object's members (after `{`): characters, input_tokens and output_tokens
// where the usage states them (neutral.Usage.States; never a count it does not state, nor a negative
// one), and the members its Extra keeps for name (a count that could not be read, as it came). The pages
// mark no member of the answer required (the answer's parameter tables have no such column:
// https://www.alibabacloud.com/help/en/model-studio/qwen-tts-api,
// https://help.aliyun.com/en/model-studio/cosyvoice-tts-http-api,
// https://help.aliyun.com/en/model-studio/qwen-audio-tts-http-api, checked 2026-11-22), so a count left
// out is no loss.
func AppendUsage(b []byte, name string, u *neutral.Usage) []byte {
	var o wirejson.Builder
	if c := u.Units["text_in_characters"]; u.States(neutral.CountIn(neutral.UsageUnits, "text_in_characters")) && c.Sign() >= 0 {
		o.Set("characters", json.RawMessage(c))
	}
	if n := u.InputTokens; u.States(neutral.CountOf(neutral.UsageInputTokens)) && n >= 0 {
		o.Set("input_tokens", n)
	}
	if n := u.OutputTokens; u.States(neutral.CountOf(neutral.UsageOutputTokens)) && n >= 0 {
		o.Set("output_tokens", n)
	}
	o.Merge(u.Extra.Of(name))
	return append(b, o.Bytes()...)
}

// EncodeResponse writes a whole answer: the request id kept, output (the audio, then the output members
// kept), usage, and the other members kept.
func EncodeResponse(name string, r *neutral.SpeechResponse) []byte {
	kept := r.Extra.Of(name)
	var out wirejson.Builder
	if raw, ok := kept[keyRequestID]; ok {
		out.Set("request_id", raw)
	}
	var a wirejson.Builder
	if r.Audio.Data != nil {
		a.Set("data", base64.StdEncoding.EncodeToString(r.Audio.Data))
	}
	if r.Audio.URL != "" {
		a.Set("url", r.Audio.URL)
	}
	if raw, ok := kept[keyAudio]; ok {
		if o, err := wirejson.Parse(raw); err == nil {
			a.Merge(o)
		}
	}
	var o wirejson.Builder
	if raw, ok := kept[keyOutput]; ok {
		if p, err := wirejson.Parse(raw); err == nil {
			o.Merge(p)
		}
	}
	if len(a.Bytes()) > 2 || r.Audio.URL != "" {
		o.Set("audio", json.RawMessage(a.Bytes()))
	}
	out.Set("output", json.RawMessage(o.Bytes()))
	if r.Usage != nil {
		out.Set("usage", json.RawMessage(AppendUsage(nil, name, r.Usage)))
	}
	rest := map[string]json.RawMessage{}
	for k, v := range kept {
		if k != keyRequestID && k != keyOutput && k != keyAudio {
			rest[k] = v
		}
	}
	out.Merge(rest)
	return out.Bytes()
}

func mustObject(o wirejson.Object) json.RawMessage {
	b, err := json.Marshal(map[string]json.RawMessage(o))
	if err != nil {
		panic(err)
	}
	return b
}

func jsonIsNull(b []byte) bool {
	return len(bytes.TrimSpace(b)) == 0 || string(bytes.TrimSpace(b)) == "null"
}

// truncatedJSON reports a body cut short (valid JSON up to its end, then nothing) as truncated.
func truncatedJSON(name string, body []byte) error {
	if json.Valid(body) {
		return nil
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		if se, ok := err.(*json.SyntaxError); ok && se.Offset >= int64(len(bytes.TrimRight(body, " \t\r\n"))) {
			return wire.Truncated(name, "the end of the answer")
		}
		if err.Error() == "unexpected end of JSON input" {
			return wire.Truncated(name, "the end of the answer")
		}
		return fmt.Errorf("%s response: %w", name, err)
	}
	return nil
}

// ---------------------------------------------------------------- words

// wireWord is a word of SpeechSynthesizer's sentence.words.
type wireWord struct {
	Text       string `json:"text"`
	BeginIndex *int   `json:"begin_index"`
	EndIndex   *int   `json:"end_index"`
	BeginTime  int64  `json:"begin_time"`
	EndTime    int64  `json:"end_time"`
}

// Words reads a sentence's words; segment is the sentence's index in decimal.
func Words(name string, raw []byte, segment string) ([]neutral.Word, error) {
	var ws []json.RawMessage
	if err := json.Unmarshal(raw, &ws); err != nil {
		return nil, fmt.Errorf("%s: sentence.words: %w", name, err)
	}
	if len(ws) == 0 {
		return nil, nil
	}
	out := make([]neutral.Word, len(ws))
	for i, w := range ws {
		o, err := wirejson.Parse(w)
		if err != nil {
			return nil, fmt.Errorf("%s: sentence.words: %w", name, err)
		}
		nw := neutral.Word{Text: o.String("text"), SegmentID: segment}
		var ms int64
		if ok, _ := o.Take("begin_time", &ms); ok {
			nw.Start = dsaudio.Seconds(ms)
		}
		if ok, _ := o.Take("end_time", &ms); ok {
			nw.End = dsaudio.Seconds(ms)
		}
		mediawire.Keep(&nw.Extra, name, o.Rest())
		out[i] = nw
	}
	return out, nil
}

// AppendWords appends words as sentence.words.
func AppendWords(b []byte, name string, ws []neutral.Word) []byte {
	b = append(b, '[')
	for i, w := range ws {
		if i > 0 {
			b = append(b, ',')
		}
		var o wirejson.Builder
		o.Set("text", w.Text)
		o.Set("begin_time", dsaudio.MillisOf(w.Start))
		o.Set("end_time", dsaudio.MillisOf(w.End))
		o.Merge(w.Extra.Of(name))
		b = append(b, o.Bytes()...)
	}
	return append(b, ']')
}

// segmentIndex reads a segment id written as a sentence index.
func segmentIndex(id string) (int, bool) {
	n, err := strconv.Atoi(id)
	return n, err == nil && n >= 0
}
