//go:build race

package crosstest

// raceEnabled: the race detector is on; allocations and times are not what they are without it.
const raceEnabled = true
