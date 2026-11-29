// Package schema holds the catalog's JSON Schemas (the *.schema.json files in this directory), compiled in for
// programs that check catalog documents against them: package catalog's Validate does.
package schema

import "embed"

// Files are the JSON Schemas, by file name (model.schema.json, ...).
//
//go:embed *.schema.json
var Files embed.FS
