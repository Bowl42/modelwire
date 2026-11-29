// Package apis makes the API values the dialect packages export: an API is built from a codec, whose
// contract (package internal/wire) only this module's packages can implement.
package apis

import (
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
)

// New builds the API of a codec and registers it, and the codec, under the codec's catalog dialect name
// (dialect.Lookup, wire.CodecOf). It panics when the name is registered already.
func New[Req, Resp, E any](c wire.Endpoint[Req, Resp]) *dialect.API[Req, Resp, E] {
	a := new(dialect.API[Req, Resp, E])
	wire.SetupAPI(a, c, true)
	return a
}

// Unregistered builds the API of a codec without registering it: for a codec configured otherwise than
// the registered one of its dialect (one given a catalog to decode with), and for tests.
func Unregistered[Req, Resp, E any](c wire.Endpoint[Req, Resp]) *dialect.API[Req, Resp, E] {
	a := new(dialect.API[Req, Resp, E])
	wire.SetupAPI(a, c, false)
	return a
}

// MemosHeld is the number of shape memos the streams of the process hold (taken from the library's pool
// and not given back): for tests of what a stream holds while it waits.
func MemosHeld() int64 { return wire.MemosHeld() }

// SetReapPause has the reaper run f as it takes a stream's shapes back, just before the stream may run
// again (nil for none): for tests of what a stream does in that window.
func SetReapPause(f func()) { wire.SetReapPause(f) }

// SetReapManual has the reaper look only when Reap asks (true), not on its timer: for tests measuring what
// parked streams hold at a fixed number of looks, whatever the scheduler does.
func SetReapManual(on bool) { wire.SetReapManual(on) }

// Reap has the reaper look at the streams it lists once, now: a stream parked at two looks in a row, in
// the same read, gives its shapes back at the second.
func Reap() { wire.Reap() }

// FullScan is the read option that has ReadRaw scan and patch every event in full, never taking an event
// of the shape of the one before it for what that one was: for tests checking that the shortcut changes
// nothing.
func FullScan() dialect.ReadOption { return wire.FullScan.(dialect.ReadOption) }
