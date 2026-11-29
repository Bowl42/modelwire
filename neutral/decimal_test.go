package neutral

import (
	"encoding/json"
	"testing"
)

func TestDecimal(t *testing.T) {
	for _, s := range []string{"0", "-0", "5", "5.2", "0.1", "1e3", "1E+3", "2.5e-3", "12345678901234567.0000001", "-7"} {
		if _, err := ParseDecimal(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "01", "1.", ".5", "+1", "1e", "1e1001", "0x10", " 1", "1.5.2", "NaN", `"1"`} {
		if _, err := ParseDecimal(s); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
	for s, want := range map[Decimal]int{"": 0, "0": 0, "-0.0": 0, "0e5": 0, "0.001": 1, "-2": -1, "-0.01e2": -1} {
		if got := s.Sign(); got != want {
			t.Errorf("Sign(%q) = %d, want %d", s, got, want)
		}
	}
	if Decimal("0.1").Cmp("1e-1") != 0 || Decimal("5.2").Cmp("5.19999999999999999999") <= 0 || Decimal("").Cmp("0") != 0 {
		t.Error("Cmp")
	}
	if n, ok := Decimal("1.2e3").Int(); !ok || n != 1200 {
		t.Errorf("Int 1.2e3 = %d %v", n, ok)
	}
	if _, ok := Decimal("2.5").Int(); ok {
		t.Error("Int 2.5")
	}
	if got := Decimal("0.30000000000000000001").Rat().FloatString(20); got != "0.30000000000000000001" {
		t.Errorf("Rat lost precision: %s", got)
	}
	// marshalled as a number, text kept
	var u Usage
	if err := json.Unmarshal([]byte(`{"units":{"video_out_seconds":5.20,"images_out":null}}`), &u); err != nil {
		t.Fatal(err)
	}
	if u.Units["video_out_seconds"] != "5.20" {
		t.Errorf("units %v", u.Units)
	}
	b, err := json.Marshal(Usage{Units: map[string]Decimal{"images_out": IntDecimal(2), "videos_out": ""}})
	if err != nil || string(b) != `{"input_tokens":0,"output_tokens":0,"units":{"images_out":2,"videos_out":0}}` {
		t.Errorf("%s %v", b, err)
	}
	if err := json.Unmarshal([]byte(`{"units":{"images_out":"2"}}`), &u); err == nil {
		t.Error("a string is not a number")
	}
}

func TestMergeUnits(t *testing.T) {
	a := &Usage{Units: map[string]Decimal{"video_out_seconds": "5.2", "images_out": "1"}}
	b := &Usage{Units: map[string]Decimal{"video_out_seconds": "5.19999999999999999999", "images_out": "2", "videos_out": "1"}}
	got := Merge(a, b).Units
	if got["video_out_seconds"] != "5.2" || got["images_out"] != "2" || got["videos_out"] != "1" {
		t.Errorf("%v", got)
	}
}
