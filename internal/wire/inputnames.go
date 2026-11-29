package wire

import (
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/neutral"
)

// InputPath is the path of input i of a media request.
func InputPath(i int) string { return fmt.Sprintf("inputs[%d]", i) }

// UnnamedInputs reports input names (the ids a prompt cites inputs by, as Kling's @image_1) for a dialect
// whose API names no inputs: it has no place for them.
func UnnamedInputs(d *Diagnosis, in []neutral.MediaInput) {
	for i, x := range in {
		if x.Name != "" {
			d.Add(Unrep("input_name_unrepresentable", InputPath(i)+".name", ImpactRemovesMetadata, "the API names no inputs"))
		}
	}
}

// Parts locates a list of parts in a request or response without building its path: a check that
// finds nothing builds none (a path is made only to report an issue).
type Parts struct {
	base   string // the path of the list, or of the messages' list (msg ≥ 0)
	msg    int    // the message whose parts these are; -1: base is the list
	result int    // ≥ 0: the content of the tool result of that part of the list
}

// PartsAt locates a list of parts by its path (system, parts).
func PartsAt(path string) Parts { return Parts{base: path, msg: -1, result: -1} }

// MessageParts locates the parts of message i.
func MessageParts(i int) Parts { return Parts{msg: i, result: -1} }

// String is the list's path.
func (l Parts) String() string {
	s := l.base
	if l.msg >= 0 {
		s = "messages[" + strconv.Itoa(l.msg) + "].parts"
	}
	if l.result >= 0 {
		s += "[" + strconv.Itoa(l.result) + "].tool_result.content"
	}
	return s
}

// Part is the path of part j.
func (l Parts) Part(j int) string { return l.String() + "[" + strconv.Itoa(j) + "]" }

// Content locates the content of the tool result of part j.
func (l Parts) Content(j int) Parts {
	if l.result >= 0 { // a tool result inside a tool result: rare enough to build the path
		return Parts{base: l.Part(j) + ".tool_result.content", msg: -1, result: -1}
	}
	l.result = j
	return l
}
