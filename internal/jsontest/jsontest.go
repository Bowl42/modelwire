// Package jsontest compares JSON in tests by value: numbers as float64, so 0.0 equals 0.
package jsontest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/Bowl42/modelwire/internal/wire"
	"io"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/internal/sse"
)

// Equal reports whether two JSON texts hold the same value.
func Equal(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// Same fails the test when two JSON texts differ.
func Same(t testing.TB, what string, want, got []byte) {
	t.Helper()
	if !Equal(want, got) {
		t.Errorf("%s differs\nwant %s\ngot  %s", what, want, got)
	}
}

// SameEvents fails the test when two server-sent event streams differ: event names, and data compared
// as JSON (or as text where it is not JSON).
func SameEvents(t testing.TB, want, got []byte) {
	t.Helper()
	a, b := events(t, want), events(t, got)
	if len(a) != len(b) {
		t.Fatalf("%d events, want %d\nwant %s\ngot  %s", len(b), len(a), want, got)
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			t.Errorf("event %d: name %q, want %q", i, b[i].Name, a[i].Name)
		}
		if json.Valid(a[i].Data) {
			Same(t, fmt.Sprintf("event %d", i), a[i].Data, b[i].Data)
		} else if !bytes.Equal(a[i].Data, b[i].Data) {
			t.Errorf("event %d: data %s, want %s", i, b[i].Data, a[i].Data)
		}
	}
}

func events(t testing.TB, b []byte) []sse.Event {
	t.Helper()
	r := sse.NewReader(bytes.NewReader(b), wire.Buffers{})
	var out []sse.Event
	for {
		e, err := r.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
}
