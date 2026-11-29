package dsapi

import (
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Gone are the inputs the first actions of the catalog's check (wire.CheckImage, wire.CheckVideo: the
// issues from index n of d) remove, by index: a codec whose rules for an input depend on the others (one
// source image, one frame per field) applies them to the inputs a caller taking those actions sends. Nil
// where there are none.
func Gone(d *wire.Diagnosis, n int) map[int]bool {
	var gone map[int]bool
	for _, is := range d.Issues[n:] {
		if len(is.Actions) == 0 {
			continue
		}
		for _, e := range is.Actions[0].Edits {
			var i int
			if e.Op != wire.OpRemove || !inputIndex(e.Path, &i) {
				continue
			}
			if gone == nil {
				gone = map[int]bool{}
			}
			gone[i] = true
		}
	}
	return gone
}

// inputIndex reads "inputs[i]".
func inputIndex(path string, i *int) bool {
	const pre = "inputs["
	if len(path) < len(pre)+2 || path[:len(pre)] != pre || path[len(path)-1] != ']' {
		return false
	}
	n := 0
	for _, c := range path[len(pre) : len(path)-1] {
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	*i = n
	return true
}

var (
	sentURL  = []string{"url"}
	sentData = []string{"data", "mime_type"}
)

// ByFileID reports whether an input has neither URL nor inline data: DashScope takes no file ids.
func ByFileID(in *neutral.MediaInput) bool { return in.Media.URL == "" && in.Media.Data == nil }

// MediaInput reports what of input i, which goes by URL or inline data, a DashScope request does not
// carry: the fields of its media other than the URL (or the data and its type), and, unless extra (the
// codec writes the input's own Extra fields in its item), those fields.
func MediaInput(d *wire.Diagnosis, dialect string, i int, in *neutral.MediaInput, extra bool) {
	at := func() string { return wire.InputPath(i) }
	sent := sentURL
	if in.Media.URL == "" {
		sent = sentData
	}
	wire.UnsentMedia(d, at, "a DashScope input", &in.Media, sent...)
	if !extra && len(in.Extra) > 0 && len(mediawire.Wire(in.Extra, dialect)) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", at()+".extra["+dialect+"]", wire.ImpactRemovesMetadata, "the input's field carries its URL only"))
	}
}
