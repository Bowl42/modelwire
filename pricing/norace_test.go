//go:build !race

package pricing

// race reports whether the race detector is on, which changes allocation counts.
const race = false
