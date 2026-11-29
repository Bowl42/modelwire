package textgeneration

import (
	"errors"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// TestDecodeUsageUnread: API.DecodeUsage reads a usage object with a count that is not one as the answer
// decoder does: the count left out and named in Unread, the others read, no error; an object whose only
// stated count is unread is a usage all the same; one that is not an object is a *UsageError.
func TestDecodeUsageUnread(t *testing.T) {
	rep, err := TextGeneration.DecodeUsage([]byte(`{"input_tokens":"800","output_tokens":3,"total_tokens":803,"foo":{"a":"b"}}`))
	if err != nil {
		t.Fatal(err)
	}
	u := rep.Usage
	if u.InputTokens != 0 || u.OutputTokens != 3 || u.Reported != neutral.UsageOutputTokens ||
		len(u.Unread) != 1 || u.Unread[0].Name != "input_tokens" || string(u.Unread[0].Value) != `"800"` {
		t.Errorf("%+v", u)
	}
	if rep, err := TextGeneration.DecodeUsage([]byte(`{"input_tokens":-1}`)); err != nil || len(rep.Usage.Unread) != 1 {
		t.Errorf("only an unread count: %+v %v", rep.Usage, err)
	}
	var ue *dialect.UsageError
	if _, err := TextGeneration.DecodeUsage([]byte(`"x"`)); !errors.As(err, &ue) {
		t.Errorf("not an object: %v", err)
	}
}
