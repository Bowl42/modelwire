package crosstest

import (
	"bytes"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A count the upstream reported as 0 is a report (Usage.Reported; a map's key present with 0): written
// back, it is written as 0, never left out, wherever the dialect has a field for the count. Each
// dialect's own samples, whole and streamed, are encoded with a usage of counts that are not zero: the
// counts that read back are those the dialect has a field for. Encoded again with the same counts
// reported as 0, each of those must read back reported.

// usageCounts is a usage reporting every scalar count and a cache write of no stated lifetime, each n
// times a distinct factor (0: all reported zeros), the totals holding their parts.
func usageCounts(n int) *neutral.Usage {
	return &neutral.Usage{InputTokens: 100 * n, CacheReadTokens: 10 * n, CacheWriteTokens: map[string]int{"": 7 * n},
		ToolInputTokens: 3 * n, OutputTokens: 50 * n, ReasoningTokens: 20 * n,
		Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens |
			neutral.UsageReasoningTokens | neutral.UsageToolInputTokens}
}

// usageOf is the Usage of a response or an event (its own, else its Response's); nil where it has none.
func usageOf(v reflect.Value) *neutral.Usage {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil
	}
	if f := v.FieldByName("Usage"); f.IsValid() && f.Type() == reflect.TypeOf((*neutral.Usage)(nil)) && !f.IsNil() {
		return f.Interface().(*neutral.Usage)
	}
	if f := v.FieldByName("Response"); f.IsValid() && f.Kind() == reflect.Pointer {
		return usageOf(f)
	}
	return nil
}

// withUsage sets every Usage a response or an event carries (its own, its Response's) to a copy of u; it
// reports whether there was one. v is a pointer to the value.
func withUsage(v reflect.Value, u *neutral.Usage) bool {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return false
	}
	set := false
	if f := v.FieldByName("Usage"); f.IsValid() && f.Type() == reflect.TypeOf((*neutral.Usage)(nil)) && !f.IsNil() {
		c := *u
		c.CacheWriteTokens = map[string]int{}
		for k, n := range u.CacheWriteTokens {
			c.CacheWriteTokens[k] = n
		}
		f.Set(reflect.ValueOf(&c))
		set = true
	}
	if f := v.FieldByName("Response"); f.IsValid() && f.Kind() == reflect.Pointer && !f.IsNil() {
		r := reflect.New(f.Type().Elem())
		r.Elem().Set(f.Elem())
		if withUsage(r, u) {
			f.Set(r)
			set = true
		}
	}
	return set
}

// counted lists what of a usage read back is reported: its scalar counts, and its cache write keys.
func counted(u *neutral.Usage) (neutral.UsageFields, []string) {
	if u == nil {
		return 0, nil
	}
	return u.Reported, wire.SortedKeys(u.CacheWriteTokens)
}

// zeroCheck compares what a usage of counts read back (some) with what its reported zeros did (zero).
func zeroCheck(t *testing.T, what string, some, zero *neutral.Usage) {
	t.Helper()
	fs, keys := counted(some)
	zfs, zkeys := counted(zero)
	if !zfs.Has(fs) {
		t.Errorf("%s: the counts %v read back, but of the same counts reported as 0 only %v", what, fs, zfs)
	}
	for _, k := range keys {
		if !containsString(zkeys, k) {
			t.Errorf("%s: cache writes [%s] read back, but not when reported as 0", what, k)
		}
	}
}

func containsString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// zeroUsage runs a dialect's samples (TestSameDialectRoundTrip's) through its encoders with a usage of
// counts and with the same counts reported as 0. It returns how many samples carried a usage.
func zeroUsage[Req, Resp, E any](t *testing.T, s ownSamples[Req, Resp, E]) int {
	t.Helper()
	a, err := dialect.Lookup[*dialect.API[Req, Resp, E]](s.name)
	if err != nil {
		t.Fatal(err)
	}
	c, err := wire.CodecOf[wire.Endpoint[Req, Resp]](s.name)
	if err != nil {
		t.Fatal(err)
	}
	opt := func() wire.ResponseOptions { return wire.ResponseOptions{Diag: &wire.Diagnosis{}, ListLoss: true} }
	checked := 0
	whole := func(resp *Resp, u *neutral.Usage) (*neutral.Usage, error) {
		r := reflect.New(reflect.TypeOf(*resp))
		r.Elem().Set(reflect.ValueOf(*resp))
		if f := r.Elem().FieldByName("Usage"); f.IsValid() && f.Type() == reflect.TypeOf(u) {
			c := *u // an answer of a kind with a usage gets one, whether the sample had one or not
			f.Set(reflect.ValueOf(&c))
		}
		w, err := c.EncodeResponse(r.Interface().(*Resp), opt())
		if err != nil {
			return nil, err
		}
		back, err := c.DecodeResponse(w)
		if err != nil {
			return nil, err
		}
		return usageOf(reflect.ValueOf(back)), nil
	}
	for _, f := range s.responses {
		resp, err := a.DecodeResponse(http.Header{}, read(t, f))
		if err != nil {
			continue // not this dialect's answer
		}
		if f := reflect.ValueOf(resp).Elem().FieldByName("Usage"); !f.IsValid() {
			continue // a kind of answer without usage
		}
		some, err := whole(resp, usageCounts(1))
		if err != nil {
			t.Errorf("%s (%s): %v", s.name, f, err)
			continue
		}
		zero, err := whole(resp, usageCounts(0))
		if err != nil {
			t.Errorf("%s (%s): %v", s.name, f, err)
			continue
		}
		checked++
		zeroCheck(t, fmt.Sprintf("%s (%s) answer", s.name, f), some, zero)
	}
	sc, _ := c.(wire.Streams[E])
	for _, sm := range s.streams {
		req := s.streamReq()
		st := a.ReadStream(&http.Response{StatusCode: 200, Header: http.Header{}, Body: nopCloser{bytes.NewReader(streamBytes(t, sm))}},
			dialect.ForRequest(req))
		var start *E
		if first, err := st.Start(); err == nil {
			start = &first
		}
		var es []E
		for st.Next() {
			es = append(es, st.Event())
		}
		if st.Err() != nil || sc == nil {
			continue
		}
		d, err := a.DescribeStream(req, start)
		if err != nil {
			continue
		}
		stream := func(u *neutral.Usage) (*neutral.Usage, bool, error) {
			var buf bytes.Buffer
			enc := sc.NewEventEncoder(&buf, opt(), d)
			carried := false
			for _, e := range es {
				x := reflect.New(reflect.TypeOf(e))
				x.Elem().Set(reflect.ValueOf(e))
				carried = withUsage(x, u) || carried
				if err := enc.Write(x.Elem().Interface().(E)); err != nil {
					return nil, false, err
				}
			}
			if err := enc.Close(); err != nil {
				return nil, false, err
			}
			back := sc.NewEventDecoder(bytes.NewReader(buf.Bytes()), wire.StreamContext{Framing: d.Resolved, Request: req})
			var last *neutral.Usage
			for {
				e, err := back.Next()
				if err != nil {
					break
				}
				if u := usageOf(reflect.ValueOf(&e)); u != nil {
					last = u // the last usage an event reports wins
				}
			}
			return last, carried, nil
		}
		some, carried, err := stream(usageCounts(1))
		if err != nil {
			t.Errorf("%s (%s): %v", s.name, sm.file, err)
			continue
		}
		if !carried {
			continue
		}
		zero, _, err := stream(usageCounts(0))
		if err != nil {
			t.Errorf("%s (%s): %v", s.name, sm.file, err)
			continue
		}
		checked++
		zeroCheck(t, fmt.Sprintf("%s (%s) stream", s.name, sm.file), some, zero)
	}
	return checked
}

func TestReportedZerosWritten(t *testing.T) {
	total := 0
	var none []string
	sweep(t, func(k kind) {
		n := k.zero(t)
		if n == 0 {
			none = append(none, k.name)
		}
		total += n
	})
	t.Logf("no sample with a usage: %v", none)
	if total == 0 {
		t.Fatal("no sample carried a usage")
	}
	t.Logf("%d samples with a usage encoded with counts and with reported zeros", total)
}
