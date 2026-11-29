package asyncbatchembed

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

// TestUsageUnread reads each result line's usageMetadata (embedwire.ReadUsage) count by count: a line
// whose promptTokenCount is no count does not fail the file; its count is left out and named in its
// usage's Unread, and the batch's usage (the sum) is partial, the other lines' counts in it. A member
// not read as a count is kept; a usageMetadata that is no object fails the line as before.
func TestUsageUnread(t *testing.T) {
	file := `{"embedding":{"values":[0.5,1]},"usageMetadata":{"promptTokenCount":3,"future":"x"}}
{"key":"request-2","response":{"embedding":{"values":[2,3]},"usageMetadata":{"promptTokenCount":"4"}}}
`
	r, err := codec{}.ReadResultFile(strings.NewReader(file), http.Header{}, wire.BodyLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Parts) != 2 || len(r.Parts[0].Unread) != 0 || r.Parts[0].InputTokens != 3 ||
		len(r.Parts[1].Unread) != 1 || r.Parts[1].Unread[0].Name != "promptTokenCount" || string(r.Parts[1].Unread[0].Value) != `"4"` {
		t.Fatalf("%+v", r.Parts)
	}
	if len(r.Usage.Unread) != 1 || r.Usage.Unread[0].Name != "promptTokenCount" {
		t.Errorf("sum %+v", r.Usage)
	}
	u, _, err := codec{}.DecodeUsage([]byte(`{"promptTokenCount":-4}`))
	if err != nil || len(u.Unread) != 1 || u.Reported != 0 {
		t.Errorf("DecodeUsage %+v %v", u, err)
	}
	bad := `{"embedding":{"values":[0.5]},"usageMetadata":[1]}` + "\n"
	if _, err := (codec{}).ReadResultFile(strings.NewReader(bad), http.Header{}, wire.BodyLimits{}); err == nil {
		t.Error("a usageMetadata that is no object read")
	}
}
