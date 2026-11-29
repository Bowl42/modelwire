package embedded_test

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
)

// The published bundle loads into the compiled-in catalog, and repeated calls give the same bytes.
func TestBundleRoundTrips(t *testing.T) {
	b, digest, err := embedded.Bundle()
	if err != nil {
		t.Fatal(err)
	}
	if again, d, _ := embedded.Bundle(); !bytes.Equal(again, b) || d != digest {
		t.Fatal("Bundle changed between calls")
	}
	got, err := catalog.LoadBundle(b)
	if err != nil {
		t.Fatal(err)
	}
	want, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("the bundle loads into another catalog than embedded.Catalog")
	}
	if len(got.Models()) == 0 || len(got.Providers) == 0 {
		t.Fatal("empty catalog")
	}
}
