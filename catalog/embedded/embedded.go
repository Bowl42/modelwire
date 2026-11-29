// Package embedded is the catalog this repository publishes, compiled in: the provider, model and offer files
// in this directory (<provider>/provider.json, <provider>/models, <provider>/offers). Only programs that import
// it carry the data; package catalog parses it and holds the registry its names come from.
package embedded

import (
	"embed"
	"sync"

	"github.com/Bowl42/modelwire/catalog"
)

//go:embed */provider.json */sources.json */models/*.json */offers/*/*.json
var files embed.FS

// Catalog returns the catalog compiled into this package, loaded on first use.
func Catalog() (*catalog.Catalog, error) { return load() }

var load = sync.OnceValues(func() (*catalog.Catalog, error) { return catalog.Load(files) })

// Bundle returns the catalog compiled into this package as a bundle (catalog.Bundle: one JSON document with
// the registry, every provider, model, offer and source table) and its digest ("sha256:<hex>"), made on
// first use. A gateway serves the bytes as they are, with the digest as their ETag. The bytes are shared:
// do not modify them.
func Bundle() (b []byte, digest string, err error) {
	r := bundle()
	return r.b, r.digest, r.err
}

var bundle = sync.OnceValue(func() (r struct {
	b      []byte
	digest string
	err    error
}) {
	r.b, r.digest, r.err = catalog.Bundle(files)
	return r
})
