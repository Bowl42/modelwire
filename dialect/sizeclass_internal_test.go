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
