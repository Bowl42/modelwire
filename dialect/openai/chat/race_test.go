//go:build race

package chat

// raceEnabled: the race detector is on; allocation counts are not what they are without it.
const raceEnabled = true
