package tts

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// usageLoss decides by what the usage states (neutral.Usage.States): a token count stated (non-zero, or a
// reported 0) has no place in the usage object; one left out for being unread is not stated.
func TestUsageLossStates(t *testing.T) {
	chars := map[string]neutral.Decimal{"text_in_characters": "7"}
	unread := []neutral.UnreadCount{{Name: "x", Value: []byte(`"5"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}
	for _, c := range []struct {
		name string
		u    neutral.Usage
		lost bool
	}{
		{"characters only", neutral.Usage{Units: chars}, false},
		{"input unread", neutral.Usage{Units: chars, Unread: unread}, false},
		{"input stated", neutral.Usage{Units: chars, InputTokens: 5, Reported: neutral.UsageInputTokens}, true},
		{"reported zero", neutral.Usage{Units: chars, Reported: neutral.UsageOutputTokens}, true},
	} {
		var lost []string
		_ = usageLoss(func(code, path, format string, a ...any) error {
			lost = append(lost, path)
			return nil
		}, &c.u)
		if (len(lost) > 0) != c.lost {
			t.Errorf("%s: lost %v", c.name, lost)
		}
	}
}
