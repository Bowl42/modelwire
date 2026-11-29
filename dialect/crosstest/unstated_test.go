package crosstest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// An encoder writes no count its usage does not state: a count the upstream stated that no reader could
// read (Usage.Unread) is left out, never written as 0 or another figure; no total is made from counts it
// does not have; no count is written negative. Every dialect's whole answers are read with each count of
// their usage object written as a string, by the dialect's own decoder, and written by the dialect's
// encoder and read back; the chat dialects' answers so read are written by every other chat dialect too.

// totalMember is a usage total as the dialects write one.
var totalMember = regexp.MustCompile(`"(total_tokens|totalTokens|totalTokenCount|total_token_count|total_count)"\s*:\s*(-?[0-9]+)`)

// negativeCount is a member whose name says it counts, written negative.
var negativeCount = regexp.MustCompile(`"[A-Za-z_]*(?:tokens|Tokens|Count|count|seconds|characters)"\s*:\s*-[0-9]`)

// statedCounts are the counts a usage states, each its own: its scalar counts reported and its maps' keys.
func statedCounts(u *neutral.Usage) []neutral.UsageCount {
	var out []neutral.UsageCount
	for _, f := range []neutral.UsageFields{neutral.UsageInputTokens, neutral.UsageOutputTokens, neutral.UsageCacheReadTokens,
		neutral.UsageReasoningTokens, neutral.UsageToolInputTokens} {
		if u.Reported.Has(f) {
			out = append(out, neutral.CountOf(f))
		}
	}
	for _, m := range []struct {
		m neutral.UsageMap
		v map[string]int
	}{{neutral.UsageCacheWrites, u.CacheWriteTokens}, {neutral.UsageInputByModality, u.InputByModality},
		{neutral.UsageCacheReadByModality, u.CacheReadByModality}, {neutral.UsageToolUses, u.ToolUses},
		{neutral.UsageOutputByModality, u.OutputByModality}} {
		for _, k := range sortedMapKeys(m.v) {
			out = append(out, neutral.CountIn(m.m, k))
		}
	}
	for _, k := range sortedMapKeys(u.Units) {
		out = append(out, neutral.CountIn(neutral.UsageUnits, k))
	}
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// negativeIn names a count of u that is negative; "" where none is.
func negativeIn(u *neutral.Usage) string {
	for _, c := range statedCounts(u) {
		var n int
		switch c.Map {
		case "":
			for f, v := range map[neutral.UsageFields]int{neutral.UsageInputTokens: u.InputTokens, neutral.UsageOutputTokens: u.OutputTokens,
				neutral.UsageCacheReadTokens: u.CacheReadTokens, neutral.UsageReasoningTokens: u.ReasoningTokens, neutral.UsageToolInputTokens: u.ToolInputTokens} {
				if f == c.Field {
					n = v
				}
			}
		case neutral.UsageUnits:
			if u.Units[c.Key].Sign() < 0 {
				return fmt.Sprintf("%+v", c)
			}
		default:
			n = map[neutral.UsageMap]map[string]int{neutral.UsageCacheWrites: u.CacheWriteTokens, neutral.UsageInputByModality: u.InputByModality,
				neutral.UsageCacheReadByModality: u.CacheReadByModality, neutral.UsageToolUses: u.ToolUses, neutral.UsageOutputByModality: u.OutputByModality}[c.Map][c.Key]
		}
		if n < 0 {
			return fmt.Sprintf("%+v", c)
		}
	}
	return ""
}

// madeUpTotal names a total written that is neither the answer's as it came nor the sum of the input and
// output the usage states; "" where none is.
func madeUpTotal(written, came []byte, u *neutral.Usage) string {
	have := map[string]bool{}
	if u != nil && u.States(neutral.CountOf(neutral.UsageInputTokens)) && u.States(neutral.CountOf(neutral.UsageOutputTokens)) {
		for _, m := range []string{"total_tokens", "totalTokens", "totalTokenCount", "total_token_count", "total_count"} {
			have[m+"="+strconv.Itoa(u.InputTokens+u.OutputTokens)] = true
		}
	}
	for _, m := range totalMember.FindAllSubmatch(came, -1) {
		have[string(m[1])+"="+string(m[2])] = true
	}
	for _, m := range totalMember.FindAllSubmatch(written, -1) {
		if k := string(m[1]) + "=" + string(m[2]); !have[k] {
			return k
		}
	}
	return ""
}

// answerUsage is the usage of a decoded answer (its Usage field); nil where it has none.
func answerUsage(r reflect.Value) *neutral.Usage {
	for r.Kind() == reflect.Pointer && !r.IsNil() {
		r = r.Elem()
	}
	if r.Kind() != reflect.Struct {
		return nil
	}
	if f := r.FieldByName("Usage"); f.IsValid() && f.Kind() == reflect.Pointer && !f.IsNil() {
		u, _ := f.Interface().(*neutral.Usage)
		return u
	}
	return nil
}

// encoded is the body a dialect's encoder writes of an answer, the losses a usage from elsewhere has
// allowed; ok false where it refuses.
func encoded(name string, r reflect.Value) ([]byte, bool) {
	d, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		return nil, false
	}
	m := reflect.ValueOf(d).MethodByName("EncodeResponse")
	if !m.IsValid() {
		return nil, false
	}
	loss := dialect.WithResponseLoss("usage_unread", "usage_field", "foreign_field", "response_field")
	out := m.Call([]reflect.Value{reflect.ValueOf(http.Header{}), r, reflect.ValueOf(loss)})
	if !out[2].IsNil() {
		return nil, false
	}
	return out[0].Bytes(), true
}

// unreadBodies are an answer's versions with one count of its usage object written as a string, each as
// the dialect's decoder reads it: the answer, its usage (with an unread count), and the count's path.
type unreadBody struct {
	body []byte
	r    reflect.Value
	u    *neutral.Usage
	path string
}

func unreadBodies(t *testing.T, name string, body []byte, r reflect.Value) []unreadBody {
	u := answerUsage(r)
	if u == nil || len(u.Raw) == 0 || len(u.Unread) > 0 {
		return nil
	}
	at := bytes.Index(body, u.Raw)
	if at < 0 {
		return nil
	}
	raw := bytes.Clone(u.Raw)
	var o any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&o) != nil {
		return nil
	}
	var paths [][]any
	numberPaths(o, nil, &paths)
	var out []unreadBody
	for _, p := range paths {
		q := edited(t, raw, p, true)
		b := append(append(append([]byte(nil), body[:at]...), q...), body[at+len(raw):]...)
		gr, ok := decodedResponse(name, b)
		if gu := answerUsage(gr); ok && gu != nil && len(gu.Unread) > 0 {
			out = append(out, unreadBody{b, gr, gu, pathName(p)})
		}
	}
	return out
}

// invented names a scalar count back states that src does not; "" where there is none.
func inventedCount(src, back *neutral.Usage) string {
	for _, f := range []neutral.UsageFields{neutral.UsageInputTokens, neutral.UsageOutputTokens, neutral.UsageCacheReadTokens,
		neutral.UsageReasoningTokens, neutral.UsageToolInputTokens} {
		if back.States(neutral.CountOf(f)) && !src.States(neutral.CountOf(f)) {
			b, _ := f.MarshalJSON()
			return string(b)
		}
	}
	for _, c := range src.Unread {
		if c.Count != (neutral.UsageCount{}) && back.States(c.Count) && !src.States(c.Count) {
			return fmt.Sprintf("%+v", c.Count)
		}
	}
	return ""
}

func TestEncodersWriteOnlyStatedCounts(t *testing.T) {
	covered := 0
	dialects := map[string]bool{}
	for _, c := range bodyCases(t) {
		body := read(t, c.sample.file)
		r, ok := decodedResponse(c.dialect, body)
		if !ok {
			continue
		}
		what := fmt.Sprintf("%s (%s)", c.dialect, filepath.Base(c.sample.file))
		for _, x := range unreadBodies(t, c.dialect, body, r) {
			w, ok := encoded(c.dialect, x.r)
			if !ok {
				t.Errorf("%s: %s unread: its own encoder refuses the answer", what, x.path)
				continue
			}
			back, ok := decodedResponse(c.dialect, w)
			if !ok {
				t.Errorf("%s: %s unread: the written answer does not read back:\n%s", what, x.path, w)
				continue
			}
			if d := checkWritten(x.u, answerUsage(back), w, x.body); d != "" {
				t.Errorf("%s: %s unread: %s:\n%s", what, x.path, d, w)
			}
			covered++
			dialects[c.dialect] = true
		}
	}
	t.Logf("%d answers with a count unread written back, by %d dialects' encoders", covered, len(dialects))
}

// checkWritten says what an answer written of a usage src (w, read back as back; came, the answer src was
// read from) gets wrong: a count src does not state written as one, a negative count, a total made up;
// "" where none.
func checkWritten(src, back *neutral.Usage, w, came []byte) string {
	switch {
	case back != nil && inventedCount(src, back) != "":
		return "a count it does not state is written: " + inventedCount(src, back)
	case back != nil && negativeIn(back) != "", negativeCount.Match(w):
		return "a negative count"
	case madeUpTotal(w, came, src) != "":
		return "a total made up: " + madeUpTotal(w, came, src)
	}
	return ""
}

// Every chat dialect's answers, read with a count unread by their own decoder, written by every other
// chat dialect, as a whole answer and as a stream: no count the usage does not state is written.
func TestCrossEncodersWriteOnlyStatedCounts(t *testing.T) {
	cs := chats(t)
	covered := 0
	for _, from := range cs {
		for _, f := range from.responses {
			body := read(t, f)
			r, ok := decodedResponse(from.name, body)
			if !ok {
				continue
			}
			for _, x := range unreadBodies(t, from.name, body, r) {
				src := x.r.Interface().(*neutral.Response)
				for _, to := range cs {
					if to.name == from.name {
						continue
					}
					what := fmt.Sprintf("%s (%s, %s unread) -> %s", from.name, filepath.Base(f), x.path, to.name)
					opt := wire.ResponseOptions{Model: model(t, to.model, to.name), Diag: &wire.Diagnosis{}, ListLoss: true}
					if w, err := to.c.EncodeResponse(src, opt); err == nil {
						back, err := to.c.DecodeResponse(w)
						switch {
						case err != nil:
							t.Errorf("%s: the answer does not read back: %v", what, err)
						case checkWritten(src.Usage, back.Usage, w.Body, x.body) != "":
							t.Errorf("%s: %s:\n%s", what, checkWritten(src.Usage, back.Usage, w.Body, x.body), w.Body)
						}
						covered++
					}
					if to.streams == nil {
						continue
					}
					var buf bytes.Buffer
					enc := to.streams.NewEventEncoder(&buf, opt, wire.Events)
					failed := false
					for _, e := range streamOf(src) {
						if enc.Write(e) != nil {
							failed = true
							break
						}
					}
					if failed || enc.Close() != nil {
						continue
					}
					es, err := events(to.streams.NewEventDecoder(bytes.NewReader(buf.Bytes()), wire.StreamContext{}))
					if err != nil {
						t.Errorf("%s: the stream does not read back: %v", what, err)
						continue
					}
					got, err := accumulate(es)
					if err != nil {
						t.Errorf("%s: %v", what, err)
						continue
					}
					if d := checkWritten(src.Usage, got.Usage, buf.Bytes(), x.body); d != "" {
						t.Errorf("%s (stream): %s:\n%s", what, d, buf.Bytes())
					}
				}
			}
		}
	}
	t.Logf("%d answers with a count unread written by another chat dialect", covered)
}
