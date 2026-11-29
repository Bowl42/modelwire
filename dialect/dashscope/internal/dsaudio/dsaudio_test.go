package dsaudio

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

func TestCheckDuplicates(t *testing.T) {
	for _, tc := range []struct {
		body string
		dup  bool
	}{
		{`{"model":"a","input":{"text":"x"}}`, false},
		{`{"model":"a","model":"b"}`, true},
		{`{"input":{"text":"x","text":"y"}}`, true},
		{`{"a":[{"k":1},{"k":2}],"b":{"k":1}}`, false},
		{`{"a":[{"k":1,"k":2}]}`, true},
		{`{"model":"a","model":"b"}`, true},
	} {
		if err := CheckDuplicates("d", []byte(tc.body)); (err != nil) != tc.dup {
			t.Errorf("%s: %v", tc.body, err)
		}
	}
}

func TestMillis(t *testing.T) {
	for ms, want := range map[int64]neutral.Decimal{0: "0", 1000: "1", 3834: "3.834", 1500: "1.5", 5: "0.005", -1250: "-1.25"} {
		if got := Millis(ms); got != want {
			t.Errorf("%d: %s, want %s", ms, got, want)
		}
	}
	if MillisOf(0.32) != 320 || MillisOf(3.8) != 3800 {
		t.Error(MillisOf(0.32), MillisOf(3.8))
	}
}

func TestMediaBody(t *testing.T) {
	js := []byte(`{"a":"` + "\\u0000modelwire-media\\u0000" + `","b":1}`)
	b := MediaBody(js, neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF")})
	if got := string(b.Flat()); got != `{"a":"data:audio/wav;base64,UklGRg==","b":1}` {
		t.Error(got)
	}
	if b.Len() != int64(len(b.Flat())) {
		t.Error("length")
	}
	b = MediaBody(js, neutral.Media{URL: "https://x/a.wav"})
	if got := string(b.Flat()); got != `{"a":"https://x/a.wav","b":1}` {
		t.Error(got)
	}
	var w bytes.Buffer
	s := NewWriter(&w)
	_ = s.Result([]byte(`{"x":1}`))
	if w.String() != "id:1\nevent:result\n:HTTP_STATUS/200\ndata:{\"x\":1}\n\n" {
		t.Errorf("%q", w.String())
	}
}
