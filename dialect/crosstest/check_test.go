package crosstest

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// conversation is a plain chat of n turns, with a cap on its output: what every chat dialect carries.
func conversation(n int) *neutral.Request {
	max := 256
	r := &neutral.Request{Model: "m", MaxOutputTokens: &max}
	for i := 0; i < n; i++ {
		r.Messages = append(r.Messages,
			neutral.Message{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "What is the weather in Paris?"}}},
			neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Sunny."}}})
	}
	r.Messages = append(r.Messages, neutral.Message{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Thanks."}}})
	return r
}

// A check walks the request and copies none of it: for every chat dialect, with its model, what checking
// a conversation of 200 turns allocates is what checking one of 2 turns does, when the check finds the same.
func TestCheckDoesNotGrowWithHistory(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocations")
	}
	short, long := conversation(2), conversation(200)
	for _, c := range chats(t) {
		opt := wire.EncodeOptions{Model: model(t, c.model, c.name)}
		run := func(r *neutral.Request) (float64, int) {
			n := 0
			a := testing.AllocsPerRun(10, func() {
				d := &wire.Diagnosis{Check: true}
				c.c.CheckRequest(r, opt, d)
				n = len(d.Issues) + len(d.Notes)
			})
			return a, n
		}
		a, na := run(short)
		b, nb := run(long)
		if na == nb && b > a {
			t.Errorf("%s: a check of 2 turns allocates %v times, of 200 turns %v", c.name, a, b)
		}
	}
}
