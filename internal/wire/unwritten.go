package wire

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Unwritten reports, through opt.Lost (codes response_field, usage_field, usage_unread, foreign_field, stop_detail,
// citations, signature, encrypted_reasoning, audio_field), what of a response the encoder of a dialect does not write: each
// set field of the response and of its usage not among writes (JSON names; usage fields as
// "usage.<name>", and a map the dialect writes for some keys only as "usage.<name>[key]" per key), the
// fields other dialects keep in Extra (the response's, its usage's and its parts'), the stop reason in
// words the encoder did not write (StopDetail, unless writes has "stop_detail": StopDetailWrites), the citations of parts from
// elsewhere (unless writes has "parts.citations": the encoder writes them, and reports what it cannot),
// an audio part's description (Audio) but for the fields writes names as parts.audio.<field>, and, of
// parts from another dialect, their signatures and encrypted reasoning. own are the dialects whose Extra and Origin the
// encoder takes as its own (its name, and the dialect whose body it writes). The parts themselves are
// the encoder's to report.
func Unwritten(own []string, r *neutral.Response, opt ResponseOptions, writes ...string) {
	if opt.Diag == nil || r == nil {
		return
	}
	mine := func(d string) bool {
		for _, o := range own {
			if o == d {
				return true
			}
		}
		return false
	}
	v := reflect.ValueOf(*r)
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		f := v.Field(i)
		switch name {
		case "parts", "origin", "extra":
			continue
		case "usage":
			if r.Usage != nil {
				unwrittenUsage(r.Usage, r.Origin, opt, mine, writes)
			}
			continue
		case "stop_detail":
			// the dialect's own word for the stop is carried where the encoder wrote that word itself
			// (StopDetailWrites); else it is lost, whichever dialect it came from
			switch {
			case r.StopDetail == "" || contains(writes, name):
			case r.Origin != "" && !mine(r.Origin):
				opt.Lost("stop_detail", "stop_detail", "%s is %s's own stop reason; the stop reason is written in this dialect's words", r.StopDetail, r.Origin)
			default:
				opt.Lost("stop_detail", "stop_detail", "%s is not the dialect's word for stop reason %s; the stop reason is written in the word the dialect has for it", r.StopDetail, r.StopReason)
			}
			continue
		}
		if f.IsZero() || contains(writes, name) {
			continue
		}
		if f.Kind() == reflect.Pointer && f.Elem().Kind() == reflect.Struct && hasPrefixed(writes, name+".") {
			// some of its fields are written: the others are reported
			unwrittenFields(name, f.Elem(), opt, writes)
			continue
		}
		opt.Lost("response_field", name, "the dialect's response has no field for it")
	}
	lostExtra("", r.Extra, opt, mine)
	for i, p := range r.Parts {
		path := fmt.Sprintf("parts[%d]", i)
		lostExtra(path, p.Extra, opt, mine)
		if a := p.Audio; a != nil {
			// an audio part's description: what the encoder writes it names in writes (parts.audio.<field>)
			for _, f := range [...]struct {
				set  bool
				name string
			}{{!a.Format.IsZero(), "format"}, {a.Transcript != "", "transcript"}, {len(a.Words) > 0, "words"}, {a.ExpiresAt != 0, "expires_at"}} {
				if f.set && !contains(writes, "parts.audio."+f.name) {
					opt.Lost("audio_field", path+".audio."+f.name, "the dialect's audio has no %s", f.name)
				}
			}
		}
		if len(p.Citations) > 0 && !mine(p.Origin) && !contains(writes, "parts.citations") {
			opt.Lost("citations", path+".citations", "the dialect writes back only the citations it made itself")
		}
		if p.Origin == "" || mine(p.Origin) {
			continue
		}
		if p.Signature != "" {
			opt.Lost("signature", path+".signature", "the signature %s gave the part is valid only there", p.Origin)
		}
		if p.Reasoning != nil && p.Reasoning.Encrypted != "" {
			opt.Lost("encrypted_reasoning", path+".reasoning.encrypted", "reasoning %s returned encrypted is readable only there", p.Origin)
		}
	}
}

// StopDetailWrites is what an encoder that wrote word as a response's stop reason adds to the fields it
// names as written (Unwritten's writes): stop_detail where word is the response's StopDetail itself, the
// upstream's own word carried as it came.
func StopDetailWrites(r *neutral.Response, word string) []string {
	if r.StopDetail != "" && word == r.StopDetail {
		return []string{"stop_detail"}
	}
	return nil
}

func hasPrefixed(l []string, prefix string) bool {
	for _, x := range l {
		if strings.HasPrefix(x, prefix) {
			return true
		}
	}
	return false
}

// unwrittenFields reports the set fields of a struct (embedded structs' fields as its own) not among
// writes, as path.<name>.
func unwrittenFields(path string, v reflect.Value, opt ResponseOptions, writes []string) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).Anonymous {
			unwrittenFields(path, v.Field(i), opt, writes)
			continue
		}
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		p := path + "." + name
		if !v.Field(i).IsZero() && !contains(writes, p) {
			opt.Lost("response_field", p, "the dialect's response has no field for it")
		}
	}
}

func unwrittenUsage(u *neutral.Usage, origin string, opt ResponseOptions, mine func(string) bool, writes []string) {
	// a count the upstream stated that no reader could read: its own dialect writes it as it came; any
	// other has no count to write (it leaves the member out, never a 0 or another figure in its place)
	if origin == "" || !mine(origin) {
		for _, c := range u.Unread {
			opt.Lost("usage_unread", "usage.unread["+c.Name+"]", "%s came as %s, which no reader could read: no count is written for it", c.Name, c.Value)
		}
	}
	v := reflect.ValueOf(*u)
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := v.Field(i)
		if f.IsZero() {
			continue // most counts are: no path is made for them
		}
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		// Raw (json "-") is what the usage was read from, not usage to write, Marks a dialect's notes of
		// how; Reported and InputSplit are
		// what the wire it was read from stated, not counts: each dialect's wire states its own; Unread are
		// counts that wire stated and no reader could read, which no writer has a count to write for
		if name == "extra" || name == "marks" || name == "-" || name == "reported" || name == "input_split" || name == "unread" {
			continue
		}
		path := "usage." + name
		if contains(writes, path) {
			continue
		}
		if f.Kind() == reflect.Map {
			for _, k := range f.MapKeys() {
				key := fmt.Sprintf("%s[%v]", path, k.Interface())
				if !contains(writes, key) {
					opt.Lost("usage_field", key, "the dialect's usage has no field for it")
				}
			}
			continue
		}
		opt.Lost("usage_field", path, "the dialect's usage has no field for it")
	}
	lostExtra("usage", u.Extra, opt, mine)
}

func lostExtra(path string, x neutral.Extra, opt ResponseOptions, mine func(string) bool) {
	for _, d := range SortedKeys(x) {
		if mine(d) {
			continue
		}
		for _, k := range SortedKeys(x[d]) {
			if wirejson.Private(k) {
				continue
			}
			p := fmt.Sprintf("extra[%s][%s]", d, k)
			if path != "" {
				p = path + "." + p
			}
			opt.Lost("foreign_field", p, "%s is a field of %s", k, d)
		}
	}
}

// UnwrittenText reports, through opt.Lost, what an answer that is one text (a completion, a generation)
// loses of a response's parts: parts other than text, the citations of text, and every text after the
// first, which is joined to it. what names the dialect's answer ("a completion").
func UnwrittenText(r *neutral.Response, opt ResponseOptions, what string) {
	first := ""
	for i, p := range r.Parts {
		path := fmt.Sprintf("parts[%d]", i)
		if p.Type != neutral.PartText {
			opt.Lost("part_"+string(p.Type), path, "%s is one text; it has no %s part", what, p.Type)
			continue
		}
		if len(p.Citations) > 0 {
			opt.Lost("citations", path+".citations", "%s's text has no citations", what)
		}
		if first == "" {
			first = path
		} else {
			opt.Lost("text_joined", path, "%s is one text; the part is joined to %s", what, first)
			opt.Lost("text_joined", first+".text", "%s is one text; %s is joined to it", what, path)
		}
	}
}

// SummedCacheWrites reports, through opt.Lost, the cache writes of a usage a dialect writes as one total
// with only some lifetimes counted apart (kept; "" is the count of no stated lifetime): each other
// lifetime's count, and the count of no stated lifetime, which reads back as the rest of the total.
func SummedCacheWrites(u *neutral.Usage, opt ResponseOptions, what string, kept ...string) {
	if u == nil {
		return
	}
	summed := false
	for _, k := range SortedKeys(u.CacheWriteTokens) {
		if k != "" && !contains(kept, k) {
			opt.Lost("usage_field", "usage.cache_write_tokens["+k+"]", "%s counts no cache writes of lifetime %s apart; they are written in the total", what, k)
			summed = true
		}
	}
	if _, ok := u.CacheWriteTokens[""]; ok && summed {
		opt.Lost("usage_field", "usage.cache_write_tokens[]", "%s's total of cache writes holds the counts of other lifetimes too; it reads back as this count", what)
	}
}
