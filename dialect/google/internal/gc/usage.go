package gc

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

// Modalities are the API's modality names in the order the encoder writes them.
var Modalities = []string{"TEXT", "IMAGE", "VIDEO", "AUDIO", "DOCUMENT"}

// ModalityCounts reads a list of ModalityTokenCount ([{modality, tokenCount}]), the member named name of a
// usage object, as counts by modality in lower case, the counts of the map m of a Usage; null is no
// counts. Each entry is read on its own: an entry whose tokenCount is no count (a string, a fraction, a
// negative number) is left out and recorded in u.Unread (u nil: not recorded) as name.i.tokenCount,
// standing for its modality's key of m; one stating it as null, or leaving it out, states no count (its
// modality's key is absent, never 0: the API's reference does not say a count left out is 0); members of
// an entry other than modality and tokenCount are not read. A modality named twice is left out. A value
// that is not a list is no counts, recorded in u.Unread as name. exact is false where the list is not
// read as it came (an entry left out, a member not read): the caller keeps it raw so that the writer can
// write it again.
func ModalityCounts(u *neutral.Usage, name string, raw []byte, m neutral.UsageMap) (counts map[string]int, exact bool) {
	counts, exact = modalityCounts(u, name, raw, m)
	return known(counts), exact
}

// modalityCounts is ModalityCounts with a modality whose count is not known (an entry left out, a
// modality named twice) kept as -1, so that a sum of two lists leaves it out too.
func modalityCounts(u *neutral.Usage, name string, raw []byte, m neutral.UsageMap) (map[string]int, bool) {
	raw = bytes.TrimSpace(raw)
	if jsonscan.IsNull(raw) {
		return map[string]int{}, true
	}
	if len(raw) == 0 || raw[0] != '[' {
		unread(u, name, raw)
		return nil, false
	}
	out := map[string]int{}
	exact := true
	i := -1
	_, err := jsonscan.Elements(raw, 0, func(s, e int) bool {
		i++
		k, n, known, read, ok := modalityEntry(u, name, i, raw[s:e], m)
		exact = exact && read
		if !ok {
			return true
		}
		if _, dup := out[k]; dup || !known {
			exact = false
			n = -1
		}
		out[k] = n
		return true
	})
	if err != nil {
		unread(u, name, raw)
		return nil, false
	}
	return out, exact
}

// modalityEntry reads entry i of the list named name (ModalityCounts), el: its modality's key and its
// count, known where it is stated and a count; read is false where the entry is not read as it came,
// ok false where it names no modality. It is a function of its own so that its iterator is not in the
// frame the counts are added up in.
func modalityEntry(u *neutral.Usage, name string, i int, el []byte, cm neutral.UsageMap) (k string, n int, known, read, ok bool) {
	if el[0] != '{' {
		return "", 0, false, false, false
	}
	var mod, quoted, bad []byte
	var badM jsonscan.Member
	// a tokenCount left out, like one stated as null, states no count: the modality's count is not
	// stated (not 0), and a sum holding it is not stated either (modalityCounts' -1)
	read = true
	it := jsonscan.Open(el)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		v := el[m.Start:m.End]
		switch {
		case m.Is("modality"):
			if len(v) < 2 || v[0] != '"' {
				read = false
				continue
			}
			mod, quoted = v[1:len(v)-1], v
		case m.Is("tokenCount"), m.Is("token_count"):
			x, stated, ok := jsonscan.Count(v)
			if !ok {
				bad, badM = v, m // recorded once its modality is known
			}
			n, known = x, stated && ok
		default:
			read = false
		}
	}
	ok = it.Err() == nil && len(mod) > 0
	if ok && bytes.IndexByte(mod, '\\') >= 0 { // a name with escapes, read as encoding/json reads one
		q, good := jsonscan.String(quoted)
		ok = good && q != ""
		mod = []byte(q)
	}
	if ok {
		k = ModalityKey(mod)
	}
	if bad != nil {
		// standing for the modality's count; for none apart where the entry names no modality
		var c neutral.UsageCount
		if ok {
			c = neutral.CountIn(cm, k)
		}
		unreadEntry(u, name, i, badM, bad, c)
	}
	if !ok {
		return "", 0, false, false, false
	}
	return k, n, known, read, true
}

// unread records a value that could not be read in u (nil: not recorded), standing for no count apart
// (a modality list that is no list).
func unread(u *neutral.Usage, name string, v []byte) {
	if u != nil {
		u.AddUnread(name, v, neutral.UsageCount{})
	}
}

// unreadEntry records the count member m of entry i of the list named list that could not be read, in u
// (nil: not recorded), as list.i.member standing for c. It is not inlined: the name's buffers stay out of the list
// walk's frame, which a stream's usage is read on.
//
//go:noinline
func unreadEntry(u *neutral.Usage, list string, i int, m jsonscan.Member, v []byte, c neutral.UsageCount) {
	if u != nil {
		u.AddUnread(list+"."+strconv.Itoa(i)+"."+m.Name(), v, c)
	}
}

// ModalityKey is a modality's name in lower case, without allocating for the API's own.
func ModalityKey(mod []byte) string {
	switch string(mod) {
	case "TEXT":
		return "text"
	case "IMAGE":
		return "image"
	case "AUDIO":
		return "audio"
	case "VIDEO":
		return "video"
	case "DOCUMENT":
		return "document"
	}
	return strings.ToLower(string(mod))
}

// ModalityList writes token counts by modality as [{modality, tokenCount}], known modalities first.
func ModalityList(counts map[string]int) []map[string]any {
	var list []map[string]any
	known := map[string]bool{}
	for _, m := range Modalities {
		known[strings.ToLower(m)] = true
		if n, ok := counts[strings.ToLower(m)]; ok {
			list = append(list, map[string]any{"modality": m, "tokenCount": n})
		}
	}
	var other []string
	for k := range counts {
		if !known[k] {
			other = append(other, k)
		}
	}
	sort.Strings(other)
	for _, k := range other {
		list = append(list, map[string]any{"modality": strings.ToUpper(k), "tokenCount": counts[k]})
	}
	return list
}

// CountList names a list of counted entries of a usage object ([{modality, tokenCount}], [{type,
// count}]): its member name, its entries' key and count members, the count map of a Usage its counts
// are (Map), and Of, the key of an entry's key member.
type CountList struct {
	Name, Key, Count string
	Map              neutral.UsageMap
	Of               func([]byte) string
}

// UnstatedLists is the members kept of a usage object (kept) with its count lists written for u: an
// entry whose count stands for a key of the list's map that u names unread (neutral.Usage.Unstated) has
// its count member written as the value that came unread (neutral.Usage.UnreadValue), never a readable
// value from before; an entry whose count is no count already is left as it is, and so is every entry of
// a key one of the lists of its map carries as no count (the count is not stated from them). It is kept
// itself where no list is changed, else a copy.
func UnstatedLists(u *neutral.Usage, kept map[string]json.RawMessage, lists ...CountList) map[string]json.RawMessage {
	if len(u.Unread) == 0 || len(kept) == 0 {
		return kept
	}
	var carry []neutral.UsageCount // the counts the kept lists carry as none
	for _, l := range lists {
		if raw, ok := kept[l.Name]; ok {
			eachEntry(raw, l, func(k string, v []byte) {
				if _, _, good := jsonscan.Count(v); !good {
					carry = append(carry, neutral.CountIn(l.Map, k))
				}
			})
		}
	}
	out, cloned := kept, false
	for _, l := range lists {
		raw, ok := kept[l.Name]
		if !ok {
			continue
		}
		if b := unstatedList(u, raw, l, carry); b != nil {
			if !cloned {
				out, cloned = maps.Clone(kept), true
			}
			out[l.Name] = b
		}
	}
	return out
}

// eachEntry calls f with the key (l.Of) and the count value of each entry of the list raw that has a
// key.
func eachEntry(raw []byte, l CountList, f func(k string, v []byte)) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '[' {
		return
	}
	_, _ = jsonscan.Elements(t, 0, func(s, e int) bool {
		if k, v, _, ok := entryOf(t[s:e], l); ok {
			f(k, v)
		}
		return true
	})
}

// entryOf is an entry's key (l.Of of its key member's string), its count value and the spelling of its
// count member (l.Count where it has none); ok is false where it has no key.
func entryOf(el []byte, l CountList) (k string, v []byte, spelled string, ok bool) {
	var kv []byte
	spelled = l.Count
	it := jsonscan.Open(el)
	for {
		mb, more := it.Next()
		if !more {
			break
		}
		switch {
		case mb.Is(l.Key):
			kv = el[mb.Start:mb.End]
		case mb.Is(l.Count) || Camel(mb.Name()) == l.Count:
			v, spelled = el[mb.Start:mb.End], mb.Name()
		}
	}
	s, good := jsonscan.String(bytes.TrimSpace(kv))
	if it.Err() != nil || !good {
		return "", nil, "", false
	}
	return l.Of([]byte(s)), v, spelled, true
}

// unstatedList is the list raw written for u (UnstatedLists); nil where no entry is changed.
func unstatedList(u *neutral.Usage, raw []byte, l CountList, carry []neutral.UsageCount) []byte {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '[' {
		return nil
	}
	var out []byte
	changed := false
	_, err := jsonscan.Elements(t, 0, func(s, e int) bool {
		el := t[s:e]
		if out == nil {
			out = []byte{'['}
		} else {
			out = append(out, ',')
		}
		k, v, spelled, ok := entryOf(el, l)
		var x json.RawMessage
		if ok {
			c := neutral.CountIn(l.Map, k)
			if _, _, good := jsonscan.Count(v); good && !slices.Contains(carry, c) {
				x, ok = u.UnreadValue(c)
			} else {
				ok = false
			}
		}
		if !ok {
			out = append(out, el...)
			return true
		}
		changed = true
		out = append(out, '{')
		first := true
		it := jsonscan.Open(el)
		for {
			mb, more := it.Next()
			if !more {
				break
			}
			if mb.Is(l.Count) || Camel(mb.Name()) == l.Count {
				continue
			}
			if !first {
				out = append(out, ',')
			}
			first = false
			out = append(out, el[mb.From:mb.To]...)
		}
		if !first {
			out = append(out, ',')
		}
		out = strconv.AppendQuote(out, spelled)
		out = append(append(out, ':'), x...)
		out = append(out, '}')
		return true
	})
	if err != nil || !changed {
		return nil
	}
	return append(out, ']')
}
