// Command catalog-export writes the catalog this repository publishes (package catalog/embedded) as one
// bundle, catalog.json, into a directory: the artifact programs outside this module import or sync. The
// bytes depend on the catalog's files alone, so two runs over the same files write the same file.
//
// Run: go run ./cmd/catalog-export -o <dir>
//
// It validates the bundle first (catalog.LoadBundle with catalog.WithValidation: the schemas, lint's rules and
// Load's checks) and writes nothing for a catalog with a problem. It prints the file's path, size and digest.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
)

func main() {
	out := flag.String("o", "", "directory to write catalog.json into (created if missing)")
	flag.Parse()
	if *out == "" || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: catalog-export -o <dir>")
		os.Exit(2)
	}
	if err := export(*out); err != nil {
		fmt.Fprintln(os.Stderr, "catalog-export:", err)
		os.Exit(1)
	}
}

func export(dir string) error {
	b, digest, err := embedded.Bundle()
	if err != nil {
		return err
	}
	if _, err := catalog.LoadBundle(b, catalog.WithValidation()); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f := filepath.Join(dir, "catalog.json")
	if err := os.WriteFile(f, b, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s %d bytes %s\n", f, len(b), digest)
	return nil
}
