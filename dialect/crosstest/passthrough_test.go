package crosstest

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
)

// Every chat dialect forwards its own responses with a patch: every sample body, and every sample stream
// of a dialect that streams.
func TestPassthroughEveryChatDialect(t *testing.T) {
	for _, d := range chats(t) {
		t.Run(d.name, func(t *testing.T) {
			c, ok := d.c.(wire.Codec)
			if _, isBody := d.c.(wire.BodyPatcher); !isBody {
				t.Fatalf("%s does not implement wire.BodyPatcher", d.name)
			}
			for _, f := range d.responses {
				t.Run(f, func(t *testing.T) { dialecttest.PatchedBody(t, d.c, read(t, f)) })
			}
			if len(d.chatDialect.streams) == 0 {
				return
			}
			if !ok {
				t.Fatalf("%s streams but is not a wire.Codec", d.name)
			}
			for _, s := range d.chatDialect.streams {
				t.Run(s.file, func(t *testing.T) { dialecttest.PatchedStream(t, c, streamBytes(t, s)) })
			}
		})
	}
}
