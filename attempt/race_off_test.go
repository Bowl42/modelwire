//go:build !race

package attempt_test

// raceOn: the race detector is on, sync.Pool then dropping some of what it is given.
const raceOn = false
