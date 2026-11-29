// Package arkusage reads the counts of Ark's usage objects (images, video tasks, multimodal
// embeddings): only the members the neutral form holds are read as counts; one that is not a count is
// left out, named in neutral.Usage.Unread, and stays in the object's rest as it came.
package arkusage

import (
	"encoding/json"
	"strconv"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Count takes the count member name of o into n, the count c of the usage (wire.ReadCount), and reports
// whether it was read. A count that is not one is unread and stays in o, as it came; null is taken,
// stating none. at is the member's path in the usage object.
func Count(u *neutral.Usage, o wirejson.Object, at, name string, n *int, c neutral.UsageCount) bool {
	raw, ok := o[name]
	if !ok {
		return false
	}
	read := wire.ReadCount(u, at, raw, n, c)
	if read || jsonscan.IsNull(raw) {
		delete(o, name)
	}
	return read
}

// Unit takes the member name of o, a number of a billing unit, into u.Units[unit]. Ark types the units
// it bills by as integers (generated_images, input_images: image-generation-api.md, checked 2026-11-22):
// a value that is not an integer of 0 or more (5.0 too) is unread (named name) and stays in o, as it
// came; null is taken, stating none.
func Unit(u *neutral.Usage, o wirejson.Object, name, unit string) {
	raw, ok := o[name]
	if !ok {
		return
	}
	n, stated, isCount := jsonscan.Count(raw)
	switch {
	case !isCount:
		u.AddUnread(name, raw, neutral.CountIn(neutral.UsageUnits, unit))
		return
	case stated:
		if u.Units == nil {
			u.Units = map[string]neutral.Decimal{}
		}
		u.Units[unit] = neutral.IntDecimal(n)
	}
	delete(o, name)
}

// Tools takes the member name of o, an object of tool counts by tool, into u.ToolUses. A tool's count
// that is not one is unread ("name.tool") and kept, with the null ones, in the object returned (nil
// where none is), to be written back with the counts (WriteTools). A value that is not an object holds
// no count that can be read: it is unread itself and stays in o, as it came.
func Tools(u *neutral.Usage, o wirejson.Object, name string) json.RawMessage {
	raw, ok := o[name]
	if !ok {
		return nil
	}
	if jsonscan.IsNull(raw) {
		delete(o, name)
		return nil
	}
	if raw[0] != '{' {
		u.AddUnread(name, raw, neutral.UsageCount{}) // stands for no count apart
		return nil
	}
	tools := map[string]int{}
	var kept map[string]json.RawMessage
	it := jsonscan.Open(raw)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		k, v := m.Name(), raw[m.Start:m.End]
		delete(tools, k) // a member named twice is its last value, as encoding/json reads it
		delete(kept, k)
		var n int
		if !wire.ReadCountIn(u, name, k, v, &n, neutral.CountIn(neutral.UsageToolUses, k)) {
			if kept == nil {
				kept = map[string]json.RawMessage{}
			}
			kept[k] = v
			continue
		}
		tools[k] = n
	}
	if it.Err() != nil {
		u.AddUnread(name, raw, neutral.UsageCount{})
		return nil
	}
	delete(o, name)
	u.ToolUses = tools
	if kept == nil {
		return nil
	}
	b, _ := json.Marshal(kept)
	return b
}

// WriteTools writes the tool counts back, with the members kept as they came (Tools); nil where there is
// neither.
// A negative count (another dialect's) is no count: left out.
func WriteTools(tools map[string]int, kept json.RawMessage) json.RawMessage {
	if tools == nil && kept == nil {
		return nil
	}
	all := map[string]json.RawMessage{}
	_ = json.Unmarshal(kept, &all)
	dropped := false
	for k, v := range tools {
		if v < 0 {
			dropped = true
			continue
		}
		all[k] = json.RawMessage(strconv.Itoa(v))
	}
	if dropped && len(all) == 0 {
		return nil
	}
	b, _ := json.Marshal(all)
	return b
}

// Stated is the scalar count n of the usage (its field f) where the usage states it
// (neutral.Usage.States) and it is a count: never a negative one. An encoder writes no other.
func Stated(u *neutral.Usage, n int, f neutral.UsageFields) (int, bool) {
	return n, n >= 0 && u.States(neutral.CountOf(f))
}

// UnitCount is the usage's unit meter as the integer Ark writes it, where it states one: never a
// fraction or a negative number.
func UnitCount(u *neutral.Usage, meter string) (int, bool) {
	d, ok := u.Units[meter]
	if !ok {
		return 0, false
	}
	n, whole := d.Int()
	return n, whole && n >= 0
}
