package catalog

import "github.com/Bowl42/modelwire/internal/jsonscan"

// uniqueMembers reports an object in b, valid JSON, naming a member twice: keys compared unescaped, so
// "a" and "\u0061" are the same name (jsonscan.UniqueMembers). Decoders disagree on such a document (Go's
// merges or keeps the last, JavaScript's keeps the last), so one digest could stand for two catalogs; the
// catalog has none.
func uniqueMembers(b []byte) error { return jsonscan.UniqueMembers(b) }
