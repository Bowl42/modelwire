package imagegeneration

import (
	"errors"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
)

// TestUsageUnread pins the usage read on its own (API.DecodeUsage) as the answer decoder reads it: unknown
// members are kept, a count that is not one leaves only that count out (named in Unread, the others read,
// no error), and a usage that is no object is an error.
func TestUsageUnread(t *testing.T) {
	r, err := ImageGeneration.DecodeUsage([]byte(`{"image_count":1,"input_tokens":3,"output_tokens":4,"foo":"bar","bar":{"a":"b"}}`))
	if err != nil || len(r.Usage.Unread) != 0 {
		t.Fatalf("unknown members: %v %v", err, r.Usage.Unread)
	}
	r, err = ImageGeneration.DecodeUsage([]byte(`{"image_count":2,"input_tokens":"800","output_tokens":4}`))
	if err != nil {
		t.Fatalf("a count that is not one: %v", err)
	}
	if u := r.Usage; len(u.Unread) != 1 || u.Unread[0].Name != "input_tokens" || u.Units["images_out"] == "" {
		t.Errorf("a count that is not one: %+v", u)
	}
	for _, raw := range []string{`"x"`, `[1]`} {
		var ue *dialect.UsageError
		if _, err := ImageGeneration.DecodeUsage([]byte(raw)); !errors.As(err, &ue) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
