// Package dsfittest holds what the DashScope codecs' tests share to check requests against real catalog models.
package dsfittest

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
)

// Model returns the catalog model id as the dialect serves it.
func Model(t *testing.T, id, dialectName string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatalf("%s is not in the catalog", id)
	}
	v, err := m.For(dialectName)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Options are the encoding options with the model.
func Options(t *testing.T, id, dialectName string) wire.EncodeOptions {
	t.Helper()
	return wire.EncodeOptions{Model: Model(t, id, dialectName)}
}

// Check fails unless the issues of a check are exactly one per path in want, in order (prefix match;
// none when want is empty).
func Check(t *testing.T, what string, d *wire.Diagnosis, want ...string) {
	t.Helper()
	if len(d.Issues) != len(want) {
		t.Fatalf("%s: issues %v, want on %v", what, d.Issues, want)
	}
	for i, is := range d.Issues {
		if !strings.HasPrefix(is.Path, want[i]) {
			t.Errorf("%s: issue %v, want on %s", what, is, want[i])
		}
	}
}
