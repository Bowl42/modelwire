package dialect_test

import (
	"errors"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
)

// DecodeJobStart reads a start's id through the API; a dialect that runs no jobs says it does not.
func TestDecodeJobStart(t *testing.T) {
	or, _ := dialect.Lookup[*dialect.Videos]("openrouter.videos")
	j, err := or.DecodeJobStart(nil, []byte(`{"id":"j1","status":"pending","usage":"x"}`))
	if err != nil || j.ID != "j1" {
		t.Fatalf("%+v %v", j, err)
	}
	fal, _ := dialect.Lookup[*dialect.Videos]("fal.queue_videos")
	if _, err := fal.DecodeJobStart(nil, []byte(`{"request_id":"r"}`)); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("fal: %v", err)
	}
}
