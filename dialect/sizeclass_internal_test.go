package dialect

import (
	"testing"
	"unsafe"
)

// A RawStream is allocated for every stream, its scanner in it: it stays within the allocator's 1536-byte
// size class, the next being 1792 (a quarter more to allocate and clear for every stream). A field that
// takes it over is placed where it fills padding, or the fields are packed (bools together).
func TestRawStreamSizeClass(t *testing.T) {
	if n := unsafe.Sizeof(RawStream{}); n > 1536 {
		t.Errorf("RawStream is %d bytes, over the 1536-byte size class", n)
	}
}

// A JSON request patched is one splicedAlloc: it stays within 512 bytes, the largest size class whose
// objects with pointers need no header, the next costing about half as much again to allocate.
func TestSplicedAllocSizeClass(t *testing.T) {
	if n := unsafe.Sizeof(splicedAlloc{}); n > 512 {
		t.Errorf("splicedAlloc is %d bytes, over 512", n)
	}
}
