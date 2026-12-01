package jsonscan

import (
	"fmt"
	"strings"
	"testing"
)

func TestUniqueMembers(t *testing.T) {
	for doc, ok := range map[string]bool{
		`{}`: true,
		`{"a":1,"b":{"a":2},"c":[{"a":1},{"a":2}]}`: true,
		`{"a":1,"a":2}`:                   false,
		`{ "a" : 1 , "a" : 2 }`:           false,
		`{"a":1,"\u0061":2}`:              false,
		`{"a\"":1,"a":2}`:                 true,
		`{"x":{"a":1,"b":2,"a":3}}`:       false,
		`[{"a":1},{"a":1}]`:               true,
		`{"a":"a","b":"a"}`:               true,
		`{"k":["a","a"]}`:                 true,
		`{"s":"{\"a\":1,\"a\":2}"}`:       true,
		`{"a":{"b":1},"b":{"a":1},"a":0}`: false,
	} {
		if err := UniqueMembers([]byte(doc)); (err == nil) != ok {
			t.Errorf("%s: %v", doc, err)
		}
	}
	// an object past 32 names, its later names in a set
	var big strings.Builder
	big.WriteString("{")
	for i := range 100 {
		fmt.Fprintf(&big, `"k%d":%d,`, i, i)
	}
	if err := UniqueMembers([]byte(big.String() + `"z":{"k1":1}}`)); err != nil {
		t.Error(err)
	}
	if err := UniqueMembers([]byte(big.String() + `"k7":0}`)); err == nil {
		t.Error("a name of a big object named twice")
	}
}

// A usage object is checked without allocating.
func TestUniqueMembersAllocs(t *testing.T) {
	b := []byte(`{"input_tokens":120,"cache_creation_input_tokens":2000,"cache_read_input_tokens":3000,` +
		`"cache_creation":{"ephemeral_5m_input_tokens":500,"ephemeral_1h_input_tokens":1500},"output_tokens":85,` +
		`"server_tool_use":{"web_search_requests":2},"service_tier":"standard","inference_geo":"global"}`)
	if n := testing.AllocsPerRun(100, func() {
		if err := UniqueMembers(b); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

func BenchmarkUniqueMembers(b *testing.B) {
	doc := []byte(`{"prompt_tokens":82,"completion_tokens":117,"total_tokens":199,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},` +
		`"completion_tokens_details":{"reasoning_tokens":64,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}}`)
	b.SetBytes(int64(len(doc)))
	b.ReportAllocs()
	for b.Loop() {
		if err := UniqueMembers(doc); err != nil {
			b.Fatal(err)
		}
	}
}

// EscapedNames tells an escape in a name from one in a value, at any depth.
func TestEscapedNames(t *testing.T) {
	for _, c := range []struct {
		b    string
		want bool
	}{
		{`{"a":1}`, false},
		{`{"a":"x\"y"}`, false},
		{`["\/"]`, false},
		{`{"a\/b":1}`, true},
		{`{"a":[{"b":{"c\n" : 2}}]}`, true},
		{`{"a":"\\","b":1}`, false},
	} {
		if got := EscapedNames([]byte(c.b)); got != c.want {
			t.Errorf("%s: %v", c.b, got)
		}
	}
}
