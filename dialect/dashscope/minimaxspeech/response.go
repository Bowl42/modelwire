package minimaxspeech

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Extra keys of a decoded answer, under the dialect: the members of output.data, output.extra_info and
// output the codec does not read (each as one object), the usage object's other members, and the other
// top-level members by name (request_id among them).
const (
	keyData   = "@data"
	keyInfo   = "@extra_info"
	keyOutput = "@output"
	keyUsage  = "@usage"
)

// ---------------------------------------------------------------- errors

// kinds are the kinds of the base_resp status codes the page lists.
var kinds = map[int]neutral.ErrorKind{
	1000: neutral.ErrServer, 1001: neutral.ErrTimeout, 1002: neutral.ErrRateLimit, 1004: neutral.ErrAuthentication,
	1039: neutral.ErrRateLimit, 1042: neutral.ErrInvalidRequest, 2013: neutral.ErrInvalidRequest,
}

// codes are the base_resp status codes written for an error's kind.
var codes = map[neutral.ErrorKind]int{
	neutral.ErrServer: 1000, neutral.ErrTimeout: 1001, neutral.ErrRateLimit: 1002, neutral.ErrAuthentication: 1004,
	neutral.ErrInvalidRequest: 2013,
}

// baseError is a base_resp reporting an error (status_code other than 0); nil for none.
func baseError(status int, raw []byte) *neutral.Error {
	if len(raw) == 0 || jsonscan.IsNull(raw) {
		return nil
	}
	var b struct {
		Code int    `json:"status_code"`
		Msg  string `json:"status_msg"`
	}
	if json.Unmarshal(raw, &b) != nil || b.Code == 0 {
		return nil
	}
	return fromCode(status, b.Code, b.Msg)
}

func fromCode(status, code int, msg string) *neutral.Error {
	e := &neutral.Error{Status: status, Code: strconv.Itoa(code), Message: msg, Origin: Name, Kind: neutral.ErrOther}
	if k, ok := kinds[code]; ok {
		e.Kind = k
	}
	return e
}

// baseOf is the base_resp written for an error (nil: success).
func baseOf(e *neutral.Error) json.RawMessage {
	if e == nil {
		return json.RawMessage(`{"status_code":0,"status_msg":"success"}`)
	}
	code := 1000
	if e.Origin == Name {
		if n, err := strconv.Atoi(e.Code); err == nil && n != 0 {
			code = n
		}
	} else if n, ok := codes[e.Kind]; ok {
		code = n
	}
	var b wirejson.Builder
	b.Set("status_code", code)
	b.Set("status_msg", e.Message)
	return b.Bytes()
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	if w.Status < 400 {
		if raw, ok := jsonscan.Find(w.Body, "output"); ok {
			if b, ok := jsonscan.Find(raw, "base_resp"); ok {
				if e := baseError(w.Status, b); e != nil {
					return e
				}
			}
		}
	}
	return dsapi.DecodeError(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }

// ---------------------------------------------------------------- whole answers

// hexString is the text of a JSON string that is all hex digits (an even number of them); ok false for any
// other value.
func hexString(v []byte) ([]byte, bool) {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return nil, false
	}
	h := v[1 : len(v)-1]
	if len(h)%2 != 0 {
		return nil, false
	}
	for _, c := range h {
		if unhex(c) < 0 {
			return nil, false
		}
	}
	return h, true
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return decodeResponse(w.Status, w.Body)
}

// decodeResponse reads a whole answer; a DashScope error body or a base_resp reporting an error is
// returned as the error.
func decodeResponse(status int, body []byte) (*neutral.SpeechResponse, error) {
	if !json.Valid(body) {
		if err := truncated(body); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s response: not a JSON object", Name)
	}
	r, err := dsapi.ParseResponse(Name, body)
	if err != nil {
		return nil, err
	}
	var badLength json.RawMessage // an audio_length that is no count of milliseconds
	if r.Output == nil {
		if code, ok := r.Top["code"]; ok && string(code) != `""` && string(code) != "null" {
			return nil, dsapi.DecodeError(Name, &wire.Response{Status: status, Body: body})
		}
	}
	resp := &neutral.SpeechResponse{Origin: Name}
	if r.Output != nil {
		if e := baseError(status, r.Output["base_resp"]); e != nil {
			return nil, e
		}
		if raw, ok := r.Output.TakeRaw("data"); ok && !jsonscan.IsNull(raw) {
			do, err := wirejson.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("%s response: data: %w", Name, err)
			}
			if a, ok := do["audio"]; ok {
				if h, ok := hexString(a); ok && len(h) > 0 {
					if resp.Audio.Data, err = hex.AppendDecode(nil, h); err != nil {
						return nil, fmt.Errorf("%s response: data.audio: %w", Name, err)
					}
					delete(do, "audio")
				}
			}
			resp.Extra.Set(Name, keyData, mediawire.JSON(map[string]json.RawMessage(do)))
		}
		if raw, ok := r.Output.TakeRaw("extra_info"); ok && !jsonscan.IsNull(raw) {
			f, secs, bad, rest, err := readInfo(raw)
			if err != nil {
				return nil, fmt.Errorf("%s response: extra_info: %w", Name, err)
			}
			resp.Format, resp.Seconds, badLength = f, secs, bad
			resp.Extra.Set(Name, keyInfo, mediawire.JSON(rest))
		}
		if len(r.Output) > 0 {
			resp.Extra.Set(Name, keyOutput, mediawire.JSON(map[string]json.RawMessage(r.Output)))
		}
	}
	if r.Usage != nil {
		resp.Usage = readUsage(r.Usage, r.UsageRaw)
	}
	resp.Usage = unreadLength(resp.Usage, badLength)
	if r.RequestID != "" {
		resp.Extra.Set(Name, "request_id", mediawire.JSON(r.RequestID))
	}
	mediawire.Keep(&resp.Extra, Name, r.Top.Rest())
	return resp, nil
}

// truncated reports a body cut short (valid JSON up to its end) as truncated; nil for another fault.
func truncated(body []byte) error {
	var v any
	err := json.Unmarshal(body, &v)
	if se, ok := err.(*json.SyntaxError); ok && se.Offset >= int64(len(strings.TrimRight(string(body), " \t\r\n"))) {
		return wire.Truncated(Name, "the end of the answer")
	}
	if err != nil && err.Error() == "unexpected end of JSON input" {
		return wire.Truncated(Name, "the end of the answer")
	}
	return nil
}

// readUsage reads the usage object: characters as Units text_in_characters, count as Units voices_created;
// the other members in the usage's Extra. Both are integers on the page
// (https://help.aliyun.com/zh/model-studio/minimax-synchronous-speech-synthesis-api: characters
// "integer", count "integer"): a value that is no integer count (a string, a fraction, 5.0 too, a
// negative number) is left out and named in Unread as standing for its unit, kept in Extra as it came.
func readUsage(o wirejson.Object, raw json.RawMessage) *neutral.Usage {
	u := &neutral.Usage{Raw: raw}
	for _, x := range [...][2]string{{"characters", "text_in_characters"}, {"count", "voices_created"}} {
		var n int
		if dsapi.ReadCount(u, o, x[0], &n, neutral.CountIn(neutral.UsageUnits, x[1])) {
			if u.Units == nil {
				u.Units = map[string]neutral.Decimal{}
			}
			u.Units[x[1]] = neutral.Decimal(strconv.Itoa(n))
		}
	}
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u
}

// unreadLength records an audio_length extra_info states that is no count of milliseconds (v; nil for
// none) in u's Unread as output.extra_info.audio_length: the audio the call is billed by is of no length
// read. It stands for no count of the usage (the length is the answer's Seconds). A usage is made for it
// where the answer carries none (nil); u is returned.
func unreadLength(u *neutral.Usage, v []byte) *neutral.Usage {
	if v == nil {
		return u
	}
	if u == nil {
		u = &neutral.Usage{}
	}
	u.AddUnread(lengthName, v, neutral.UsageCount{})
	return u
}

// lengthName is where the audio's length is, from the answer's top.
const lengthName = "output.extra_info.audio_length"

// usageObject writes a usage object: characters and count where the usage states them (never a negative
// one), and the members its Extra keeps (an unread count as it came). No member is required: the page
// (https://help.aliyun.com/zh/model-studio/minimax-synchronous-speech-synthesis-api, checked 2026-11-22)
// marks none of the usage object's members required (count "可选", characters unmarked), so a usage that
// states neither writes neither.
func usageObject(u *neutral.Usage) json.RawMessage {
	var o wirejson.Builder
	for _, x := range [...][2]string{{"characters", "text_in_characters"}, {"count", "voices_created"}} {
		if n := u.Units[x[1]]; u.States(neutral.CountIn(neutral.UsageUnits, x[1])) && n.Sign() >= 0 {
			o.Set(x[0], json.RawMessage(n))
		}
	}
	o.Merge(u.Extra.Of(Name))
	return o.Bytes()
}

// infoFormat reads what extra_info says of the audio: audio_format through the table, audio_sample_rate,
// audio_channel and bitrate (the table filling what audio_format fixes and extra_info leaves unstated).
func infoFormat(info []byte) neutral.AudioFormat {
	var f, table neutral.AudioFormat
	_, _ = jsonscan.Each(info, 0, func(m jsonscan.Member) bool {
		v := info[m.Start:m.End]
		switch {
		case m.Is("audio_format"):
			if s, ok := jsonscan.String(v); ok {
				table, _ = formatOf(s)
			}
		case m.Is("audio_sample_rate"):
			if n, ok := jsonscan.Int(v); ok {
				f.SampleRate = &n
			}
		case m.Is("audio_channel"):
			if n, ok := jsonscan.Int(v); ok {
				f.Channels = &n
			}
		case m.Is("bitrate"):
			if n, ok := jsonscan.Int(v); ok {
				f.Bitrate = &n
			}
		}
		return true
	})
	return f.Fill(table)
}

// readInfo reads extra_info: the format, audio_length as exact seconds, and the members left; an
// audio_length that is no count of milliseconds (bad, as it came) stays with them, and secs is nil.
func readInfo(raw []byte) (f neutral.AudioFormat, secs *neutral.Decimal, bad json.RawMessage, rest map[string]json.RawMessage, err error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.AudioFormat{}, nil, nil, nil, err
	}
	f = infoFormat(raw)
	for _, k := range []string{"audio_sample_rate", "audio_channel", "bitrate"} {
		if _, ok := jsonscan.Int(o[k]); ok {
			delete(o, k)
		}
	}
	if v, ok := o["audio_format"]; ok {
		if s, ok := jsonscan.String(v); ok {
			if _, known := formatOf(s); known {
				delete(o, "audio_format")
			}
		}
	}
	if v, ok := o["audio_length"]; ok && string(v) != "null" {
		if s, ok := millis(v); ok {
			secs = &s
			delete(o, "audio_length")
		} else {
			bad = v
		}
	}
	return f, secs, bad, o.Rest(), nil
}

// millis is audio_length, an integer count of milliseconds (a JSON number literal; "integer" on
// https://help.aliyun.com/zh/model-studio/minimax-synchronous-speech-synthesis-api), as exact decimal
// seconds; ok false for anything else (a fraction too).
func millis(raw []byte) (neutral.Decimal, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return "", false
	}
	return neutral.Decimal(mediawire.Shift(s, -3)), true
}

// millisOf is exact seconds as an integer count of milliseconds; ok false where the seconds are not a whole
// number of milliseconds (or negative).
func millisOf(d neutral.Decimal) (string, bool) {
	s := string(d)
	if s == "" || s[0] == '-' || strings.Trim(s, "0123456789.") != "" || strings.Count(s, ".") > 1 {
		return "", false
	}
	ms := mediawire.Shift(s, 3)
	if strings.Contains(ms, ".") {
		return "", false
	}
	return ms, true
}

// formatWord is the audio_format word extra_info names a format with: the table's value whose description
// states the format's container and codec exactly; "" for none.
func formatWord(f neutral.AudioFormat) string {
	g := neutral.AudioFormat{Container: f.Container, Codec: f.Codec, PCM: f.PCM}
	if g.IsZero() {
		return ""
	}
	for _, x := range Formats {
		if wire.FitAudioFormat(g, parts(x.Format)) == wire.AudioFitExact {
			return x.Value
		}
	}
	return ""
}

// infoObject writes extra_info from what the answer states: the format, Seconds and the kept members.
func infoObject(f neutral.AudioFormat, secs *neutral.Decimal, rest map[string]json.RawMessage) json.RawMessage {
	var b wirejson.Builder
	if secs != nil {
		if ms, ok := millisOf(*secs); ok {
			b.Set("audio_length", json.RawMessage(ms))
		}
	}
	if f.SampleRate != nil {
		b.Set("audio_sample_rate", *f.SampleRate)
	}
	if f.Bitrate != nil {
		b.Set("bitrate", *f.Bitrate)
	}
	if w := formatWord(f); w != "" {
		b.Set("audio_format", w)
	}
	if f.Channels != nil {
		b.Set("audio_channel", *f.Channels)
	}
	b.Merge(rest)
	return b.Bytes()
}

// EncodeResponse writes a whole answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w := wire.JSONResponse(encodeResponse(r))
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func encodeResponse(r *neutral.SpeechResponse) []byte {
	x := r.Extra.Of(Name)
	var out wirejson.Builder
	var d wirejson.Builder
	if r.Audio.Data != nil {
		d.Set("audio", json.RawMessage(appendHexString(nil, r.Audio.Data)))
	}
	d.Merge(object(x[keyData]))
	if !d.Has("status") {
		d.Set("status", 2)
	}
	var o wirejson.Builder
	orest := object(x[keyOutput])
	if _, ok := orest["base_resp"]; !ok {
		o.Set("base_resp", baseOf(nil))
	}
	o.Set("data", json.RawMessage(d.Bytes()))
	if rest := object(x[keyInfo]); rest != nil || !r.Format.IsZero() || r.Seconds != nil {
		o.Set("extra_info", infoObject(r.Format, r.Seconds, rest))
	}
	o.Merge(orest)
	out.Set("output", json.RawMessage(o.Bytes()))
	if r.Usage != nil {
		out.Set("usage", usageObject(r.Usage))
	}
	out.Merge(mediawire.Wire(r.Extra, Name))
	return out.Bytes()
}

// appendHexString appends data as a JSON string of hex digits.
func appendHexString(dst, data []byte) []byte {
	dst = append(dst, '"')
	dst = hex.AppendEncode(dst, data)
	return append(dst, '"')
}
