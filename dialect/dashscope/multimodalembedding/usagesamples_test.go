package multimodalembedding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
)

// TestUsageSamples encodes each sample answer back in its own dialect: its usage comes back as it came, and
// no usage member is reported unstated (wire.LossUsageUnstated).
func TestUsageSamples(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.json")
	for _, f := range files {
		if strings.Contains(f, "request") || strings.HasSuffix(f, "error.json") {
			continue
		}
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		var d wire.Diagnosis
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: &d})
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, is := range d.Issues {
			if is.Code == wire.LossUsageUnstated {
				t.Errorf("%s: %+v", f, is)
			}
		}
		var in, out map[string]json.RawMessage
		if json.Unmarshal(body, &in) != nil || json.Unmarshal(w.Body, &out) != nil {
			t.Fatalf("%s: not an object", f)
		}
		if in["usage"] != nil && !wirejson.Equal(in["usage"], out["usage"]) {
			t.Errorf("%s: usage %s, came as %s", f, out["usage"], in["usage"])
		}
	}
}
