package pricing

import (
	"fmt"
	"math/big"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Estimate is what a request will bill by the catalog's counting rules (or the profile's), before it runs:
// for admission and quotes, never a call's final billable usage (Settle prefers what the call reports).
type Estimate struct {
	// Quantities are what the request's counting rules give, each BasisMeasured and From FromRequest.
	Quantities []Quantity
	// Missing are the meters the request bills that could not be counted, and why.
	Missing []MissingQuantity
}

// MissingQuantity is a meter a request bills whose quantity could not be counted. The meter's whole
// quantity is missing: a partial count is never offered as a price.
type MissingQuantity struct {
	Meter string
	// Reason is ReasonNoRule, ReasonUnstatedCounting or ReasonUnstatedComponent; from Settle also
	// ReasonUnreadCount.
	Reason Reason
	// Component is the request part whose counting the rule leaves unstated (ReasonUnstatedComponent):
	// "instructions", "ssml" or "turns".
	Component string
	// Unread are the counts of the usage the meter's quantity depends on that could not be read
	// (ReasonUnreadCount): their neutral.UnreadCount.Name.
	Unread []string
}

// The meter EstimateRequest counts a speech request's characters under.
const textInCharacters = "text_in_characters"

// EstimateRequest counts what a request bills from the request alone, by the counting rules the catalog
// states for m (or the profile's, WithProfile), m may be nil.
//
// A *neutral.SpeechRequest bills text_in_characters, counted by m's speech.billed_characters, else by the
// profile's CharacterRule, else Missing (ReasonNoRule). By the rule's fields:
//   - counts: what one character is: a Unicode code point (code_points), a UTF-16 code unit (utf16_units,
//     2 for a character beyond the Basic Multilingual Plane) or a UTF-8 byte (bytes); unstated: Missing
//     (ReasonUnstatedCounting);
//   - weights: each character counts its script's weight times (an ISO 15924 code, resolved with Go's
//     unicode tables; the first listed script the character is in decides), 1 for any other script; a
//     code the library cannot resolve is an error;
//   - ssml, for a request whose Text (and turns' texts) are SSML: text_only counts the text content, an
//     entity or character reference as the one character it stands for, and no markup; markup_counted
//     counts the whole document; unstated is Missing (ReasonUnstatedComponent "ssml");
//   - instructions, for non-empty Instructions: counted adds them, with the same weights; not_counted
//     skips them; unstated is Missing (ReasonUnstatedComponent "instructions");
//   - turns: text_only counts the turns' texts; all_fields adds each turn's speaker label and style;
//     unstated, for more than one turn, is Missing (ReasonUnstatedComponent "turns"); one turn's text
//     counts like Text.
//
// Text and every turn's text are both counted where a request has both. Every Missing component is listed,
// and the meter is then not counted. Other request kinds bill nothing the library can count from the
// request: their estimate is empty.
func EstimateRequest(req any, m *catalog.Model, opts ...Option) (*Estimate, error) {
	var o options
	for _, f := range opts {
		f.apply(&o)
	}
	p := o.profile
	if p == nil {
		p = defaultProfile()
	}
	switch r := req.(type) {
	case *neutral.SpeechRequest:
		if r == nil {
			return nil, fmt.Errorf("pricing: nil speech request")
		}
		rule := p.CharacterRule
		if m != nil && m.Speech != nil && m.Speech.BilledCharacters != nil {
			rule = m.Speech.BilledCharacters
		}
		return estimateSpeech(r, rule)
	}
	return &Estimate{}, nil
}

func estimateSpeech(r *neutral.SpeechRequest, rule *catalog.BilledCharacters) (*Estimate, error) {
	est := &Estimate{}
	missing := func(reason Reason, component string) {
		est.Missing = append(est.Missing, MissingQuantity{Meter: textInCharacters, Reason: reason, Component: component})
	}
	if rule == nil {
		missing(ReasonNoRule, "")
		return est, nil
	}
	var c counter
	switch rule.Counts {
	case "code_points", "utf16_units", "bytes":
		c.counts = rule.Counts
	case "", "unstated":
		missing(ReasonUnstatedCounting, "")
	default:
		return nil, fmt.Errorf("pricing: billed_characters counts %q", rule.Counts)
	}
	for _, w := range rule.Weights {
		tabs, ok := scripts[w.Script]
		if !ok {
			return nil, fmt.Errorf("pricing: billed_characters weight of script %q, which the library cannot resolve", w.Script)
		}
		if w.Weight < 0 {
			return nil, fmt.Errorf("pricing: billed_characters weight %d of %s", w.Weight, w.Script)
		}
		c.weights = append(c.weights, scriptWeight{tabs, int64(w.Weight)})
	}
	for _, x := range [...]struct{ field, value string }{{"instructions", rule.Instructions}, {"ssml", rule.SSML}, {"turns", rule.Turns}} {
		if !validComponent(x.field, x.value) {
			return nil, fmt.Errorf("pricing: billed_characters %s %q", x.field, x.value)
		}
	}
	ssml := r.SSML
	if ssml {
		switch rule.SSML {
		case "text_only":
			c.markup = true
		case "markup_counted":
		default:
			missing(ReasonUnstatedComponent, "ssml")
		}
	}
	text := func(s string) {
		if ssml && c.markup {
			c.addSSML(s)
		} else {
			c.add(s)
		}
	}
	text(r.Text)
	if r.Instructions != "" {
		switch rule.Instructions {
		case "counted":
			c.add(r.Instructions)
		case "not_counted":
		default:
			missing(ReasonUnstatedComponent, "instructions")
		}
	}
	all := false
	switch rule.Turns {
	case "all_fields":
		all = true
	case "text_only":
	default:
		if len(r.Turns) > 1 {
			missing(ReasonUnstatedComponent, "turns")
		}
	}
	for _, t := range r.Turns {
		text(t.Text)
		if all {
			c.add(t.Speaker)
			c.add(t.Style)
		}
	}
	if len(est.Missing) > 0 {
		return est, nil
	}
	if c.n > 0 {
		est.Quantities = append(est.Quantities, Quantity{Meter: textInCharacters, Quantity: new(big.Rat).SetInt64(c.n),
			Basis: BasisMeasured, From: FromRequest})
	}
	return est, nil
}

func validComponent(field, v string) bool {
	switch v {
	case "", "unstated":
		return true
	}
	switch field {
	case "instructions":
		return v == "counted" || v == "not_counted"
	case "ssml":
		return v == "text_only" || v == "markup_counted"
	}
	return v == "text_only" || v == "all_fields"
}

type scriptWeight struct {
	tabs   []*unicode.RangeTable
	weight int64
}

// counter counts characters by a billed_characters rule.
type counter struct {
	counts  string
	weights []scriptWeight
	markup  bool // SSML text_only
	n       int64
}

// rune counts one character: its units (code point, UTF-16 units or bytes) times its script's weight.
func (c *counter) rune(r rune, size int) {
	var u int64 = 1
	switch c.counts {
	case "utf16_units":
		if n := utf16.RuneLen(r); n > 0 {
			u = int64(n)
		}
	case "bytes":
		u = int64(size)
	}
	for _, w := range c.weights {
		if unicode.In(r, w.tabs...) {
			u *= w.weight
			break
		}
	}
	c.n += u
}

func (c *counter) add(s string) {
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		c.rune(r, size)
		s = s[size:]
	}
}

// addSSML counts the text content of an SSML document: no tags, comments, processing instructions or
// declarations; CDATA as its text; a character or predefined entity reference as the one character it
// stands for (its UTF-8 length for bytes). It reads the document in place, allocating nothing.
func (c *counter) addSSML(s string) {
	for len(s) > 0 {
		switch {
		case strings.HasPrefix(s, "<!--"):
			s = after(s[4:], "-->")
		case strings.HasPrefix(s, "<![CDATA["):
			end := strings.Index(s[9:], "]]>")
			if end < 0 {
				c.add(s[9:])
				return
			}
			c.add(s[9 : 9+end])
			s = s[9+end+3:]
		case s[0] == '<':
			s = afterTag(s[1:])
		case s[0] == '&':
			r, n := entity(s)
			if n == 0 {
				c.rune('&', 1)
				s = s[1:]
				continue
			}
			c.rune(r, utf8.RuneLen(r))
			s = s[n:]
		default:
			r, size := utf8.DecodeRuneInString(s)
			c.rune(r, size)
			s = s[size:]
		}
	}
}

// after is s beyond the first end, or "" without one.
func after(s, end string) string {
	if i := strings.Index(s, end); i >= 0 {
		return s[i+len(end):]
	}
	return ""
}

// afterTag is s beyond the '>' closing a tag, attribute values quoted with ' or " skipped.
func afterTag(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		switch b := s[i]; {
		case quote != 0:
			if b == quote {
				quote = 0
			}
		case b == '"' || b == '\'':
			quote = b
		case b == '>':
			return s[i+1:]
		}
	}
	return ""
}

// entity reads a reference at the start of s ("&amp;", "&#20013;", "&#x4E2D;"): the character and the
// reference's length; 0 where s does not start with a well-formed predefined or character reference.
func entity(s string) (rune, int) {
	end := strings.IndexByte(s, ';')
	if end < 2 || end > 12 {
		return 0, 0
	}
	name := s[1:end]
	switch name {
	case "amp":
		return '&', end + 1
	case "lt":
		return '<', end + 1
	case "gt":
		return '>', end + 1
	case "quot":
		return '"', end + 1
	case "apos":
		return '\'', end + 1
	}
	if name[0] != '#' || len(name) < 2 {
		return 0, 0
	}
	digits, base := name[1:], 10
	if digits[0] == 'x' || digits[0] == 'X' {
		digits, base = digits[1:], 16
	}
	if digits == "" {
		return 0, 0
	}
	var v rune
	for i := 0; i < len(digits); i++ {
		d := rune(-1)
		switch b := digits[i]; {
		case b >= '0' && b <= '9':
			d = rune(b - '0')
		case base == 16 && b >= 'a' && b <= 'f':
			d = rune(b-'a') + 10
		case base == 16 && b >= 'A' && b <= 'F':
			d = rune(b-'A') + 10
		}
		if d < 0 {
			return 0, 0
		}
		v = v*rune(base) + d
		if v > unicode.MaxRune {
			return 0, 0
		}
	}
	if !utf8.ValidRune(v) {
		return 0, 0
	}
	return v, end + 1
}

// scripts are the ISO 15924 codes a catalog's billed_characters weights may name, with the unicode tables
// of the characters they cover. Hrkt, Jpan and Kore are the standard's unions. Han's variants (Hans, Hant)
// are not resolvable: Unicode does not tell simplified from traditional characters.
var scripts = map[string][]*unicode.RangeTable{
	"Arab": {unicode.Arabic},
	"Armn": {unicode.Armenian},
	"Beng": {unicode.Bengali},
	"Bopo": {unicode.Bopomofo},
	"Cyrl": {unicode.Cyrillic},
	"Deva": {unicode.Devanagari},
	"Ethi": {unicode.Ethiopic},
	"Geor": {unicode.Georgian},
	"Grek": {unicode.Greek},
	"Gujr": {unicode.Gujarati},
	"Guru": {unicode.Gurmukhi},
	"Hang": {unicode.Hangul},
	"Hani": {unicode.Han},
	"Hebr": {unicode.Hebrew},
	"Hira": {unicode.Hiragana},
	"Hrkt": {unicode.Hiragana, unicode.Katakana},
	"Jpan": {unicode.Han, unicode.Hiragana, unicode.Katakana},
	"Kana": {unicode.Katakana},
	"Khmr": {unicode.Khmer},
	"Knda": {unicode.Kannada},
	"Kore": {unicode.Hangul, unicode.Han},
	"Laoo": {unicode.Lao},
	"Latn": {unicode.Latin},
	"Mlym": {unicode.Malayalam},
	"Mong": {unicode.Mongolian},
	"Mymr": {unicode.Myanmar},
	"Orya": {unicode.Oriya},
	"Sinh": {unicode.Sinhala},
	"Taml": {unicode.Tamil},
	"Telu": {unicode.Telugu},
	"Thaa": {unicode.Thaana},
	"Thai": {unicode.Thai},
	"Tibt": {unicode.Tibetan},
	"Zinh": {unicode.Inherited},
	"Zyyy": {unicode.Common},
}
