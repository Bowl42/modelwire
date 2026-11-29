package openrouter

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/catalog"
)

// Key is the catalog provider key of OpenRouter.
const Key = "openrouter"

// pathDialects maps the request paths of a model's endpoints to the registry dialects served there.
var pathDialects = map[string][]string{
	"/api/v1/chat/completions": {"openai.chat_completions"},
	"/api/v1/responses":        {"openai.responses"},
	"/api/v1/messages":         {"anthropic.messages"},
	"/api/v1/images":           {"openrouter.images", "openai.images_generations"},
	"/api/v1/videos":           {"openrouter.videos"},
	// the request paths of the embeddings and audio APIs (servers base /api/v1 plus the paths
	// /embeddings, /audio/speech and /audio/transcriptions of https://openrouter.ai/openapi.json)
	"/api/v1/embeddings":           {"openai.embeddings"},
	"/api/v1/audio/speech":         {"openai.audio_speech"},
	"/api/v1/audio/transcriptions": {"openai.audio_transcriptions"},
}

// modalityPaths stands in for endpoints when a model lists none: the paths that serve an output modality.
var modalityPaths = map[string][]string{
	"text":  {"/api/v1/chat/completions", "/api/v1/responses", "/api/v1/messages"},
	"image": {"/api/v1/images"},
	"video": {"/api/v1/videos"},
	// the output modality words of the models API's output_modalities filter
	"embeddings":    {"/api/v1/embeddings"},
	"speech":        {"/api/v1/audio/speech"},
	"transcription": {"/api/v1/audio/transcriptions"},
}

// modalityWords are the catalog's modality words (schema model.schema.json $defs.modalities).
var modalityWords = map[string]bool{"text": true, "image": true, "audio": true, "video": true}

var (
	decimalRE   = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
	fieldNameRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(\.[a-zA-Z][a-zA-Z0-9_]*)*$`)
	dateRE      = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$`)
)

// Offers maps models of the models API into offers of the catalog's openrouter provider, in the order
// given; a model served on no registry dialect is left out. See the package doc for what is mapped.
func Offers(c *catalog.Catalog, ms []Model) ([]*catalog.Offer, error) {
	p, ok := c.Provider(Key)
	if !ok {
		return nil, fmt.Errorf("openrouter: the catalog has no provider %s", Key)
	}
	served := map[string]bool{}
	for _, s := range p.Sites {
		for _, e := range s.Endpoints {
			for _, d := range e.Dialects {
				served[d] = true
			}
		}
	}
	verified := time.Now().UTC().Format(time.RFC3339)
	var out []*catalog.Offer
	for i := range ms {
		doc, ok := offerDoc(c, &ms[i], served, verified)
		if !ok {
			continue
		}
		b, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("openrouter: %s: %w", ms[i].ID, err)
		}
		o, err := c.ParseOffer(p, b)
		if err != nil {
			return nil, fmt.Errorf("openrouter: %s: %w", ms[i].ID, err)
		}
		out = append(out, o)
	}
	return out, nil
}

// Match returns the catalog model an OpenRouter model serves under the package's rule, or nil.
func Match(c *catalog.Catalog, m *Model) *catalog.Model {
	author, slug, ok := strings.Cut(m.ID, "/")
	if !ok || author == "" || slug == "" {
		return nil
	}
	pub, ok := c.Provider(author)
	if !ok || len(pub.Families) == 0 {
		return nil
	}
	names := []string{slug}
	if s, ok := strings.CutPrefix(m.CanonicalSlug, author+"/"); ok && s != "" && s != slug {
		names = append(names, s)
	}
	for _, n := range names {
		if cm, ok := c.Model(n); ok && cm.Publisher != nil && cm.Publisher.Key == author {
			return cm
		}
	}
	return nil
}

func offerDoc(c *catalog.Catalog, m *Model, served map[string]bool, verified string) (map[string]any, bool) {
	dialects := modelDialects(m, served)
	if len(dialects) == 0 {
		return nil, false
	}
	p, _ := c.Provider("openrouter")
	key, ok := p.SourceKey(ModelsURL)
	if !ok {
		return nil, false
	}
	source := map[string]any{"ref": key}
	doc := map[string]any{
		"ids":          []map[string]any{{"id": m.ID}},
		"dialects":     dialects,
		"source":       source,
		"retrieved_at": verified,
	}
	if cm := Match(c, m); cm != nil {
		doc["model"] = map[string]any{"publisher": cm.Publisher.Key, "id": cm.ID}
	}
	if m.Name != "" {
		doc["display_name"] = m.Name
	}
	if m.ExpirationDate != nil && dateRE.MatchString(*m.ExpirationDate) {
		doc["dates"] = map[string]any{"retires_at": *m.ExpirationDate}
	}
	text := map[string]any{}
	if m.ContextLength != nil && *m.ContextLength > 0 {
		text["context_window"] = *m.ContextLength
	}
	if n := m.TopProvider.MaxCompletionTokens; n != nil && *n > 0 {
		text["max_output_tokens"] = *n
	}
	if len(text) > 0 {
		doc["text"] = text
	}
	mod := map[string]any{}
	if in := words(m.Architecture.InputModalities); len(in) > 0 {
		mod["input"] = in
	}
	if o := words(m.Architecture.OutputModalities); len(o) > 0 {
		mod["output"] = o
	}
	if len(mod) > 0 {
		doc["modalities"] = mod
	}
	fields := map[string]bool{}
	for _, f := range m.SupportedParameters {
		if fieldNameRE.MatchString(f) {
			fields[f] = true
		}
	}
	if len(fields) > 0 {
		doc["request_fields"] = fields
	}
	if rules := priceRules(&m.Pricing); len(rules) > 0 {
		book := map[string]any{"currency": "USD", "rules": rules, "source": source}
		if d := discount(&m.Pricing); d != "" {
			book["discount"] = d
		}
		doc["prices"] = []map[string]any{book}
	}
	return doc, true
}

func modelDialects(m *Model, served map[string]bool) []string {
	paths := m.Endpoints
	if paths == nil {
		for _, o := range m.Architecture.OutputModalities {
			paths = append(paths, modalityPaths[o]...)
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		for _, d := range pathDialects[p] {
			if served[d] && !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out
}

func words(ms []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, x := range ms {
		if modalityWords[x] && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// meterKey is one price field and the registry meter it prices.
type meterKey struct {
	meter string
	base  func(*Pricing) string
	over  func(*Override) string // nil: overrides never give it
}

func meterKeys(p *Pricing) []meterKey {
	ks := []meterKey{
		{"text_in", func(p *Pricing) string { return p.Prompt }, func(o *Override) string { return o.Prompt }},
		{"text_out", func(p *Pricing) string { return p.Completion }, func(o *Override) string { return o.Completion }},
		{"reasoning_out", func(p *Pricing) string { return p.InternalReasoning }, nil},
		{"cache_read", func(p *Pricing) string { return p.InputCacheRead }, func(o *Override) string { return o.InputCacheRead }},
		{"cache_audio", func(p *Pricing) string { return p.InputAudioCache }, func(o *Override) string { return o.InputAudioCache }},
		{"audio_in", func(p *Pricing) string { return p.Audio }, func(o *Override) string { return o.Audio }},
		{"audio_out", func(p *Pricing) string { return p.AudioOutput }, nil},
		{"images_in", func(p *Pricing) string { return p.Image }, nil},
		{"images_out", func(p *Pricing) string { return p.ImageOutput }, nil},
		{"image_tokens", func(p *Pricing) string { return p.ImageToken }, nil},
		{"requests", func(p *Pricing) string { return p.Request }, nil},
		{"web_search", func(p *Pricing) string { return p.WebSearch }, nil},
	}
	// input_cache_write is the default (5-minute) rate where the provider prices a 1-hour lifetime too;
	// otherwise OpenRouter states no lifetime for it.
	write := func(p *Pricing) string { return p.InputCacheWrite }
	writeOver := func(o *Override) string { return o.InputCacheWrite }
	if p.InputCacheWrite1h != "" || hasOverride(p, func(o *Override) string { return o.InputCacheWrite1h }) {
		ks = append(ks,
			meterKey{"cache_write_5m", write, writeOver},
			meterKey{"cache_write_1h", func(p *Pricing) string { return p.InputCacheWrite1h }, func(o *Override) string { return o.InputCacheWrite1h }})
	} else {
		ks = append(ks, meterKey{"cache_write", write, writeOver})
	}
	return ks
}

func hasOverride(p *Pricing, f func(*Override) string) bool {
	for i := range p.Overrides {
		if f(&p.Overrides[i]) != "" {
			return true
		}
	}
	return false
}

// priceRules states the prices that map exactly; a meter whose overrides cannot be stated is left out.
func priceRules(p *Pricing) []map[string]any {
	var rules []map[string]any
	for _, k := range meterKeys(p) {
		if _, ok := catalog.Vocabulary().Meters[k.meter]; !ok {
			continue
		}
		base := k.base(p)
		var rs []map[string]any
		if price(base) {
			rs = append(rs, rule(k.meter, base, nil))
		}
		if k.over != nil {
			ov, ok := overrideRules(k.meter, p.Overrides, k.over)
			if !ok {
				continue
			}
			rs = append(rs, ov...)
		}
		rules = append(rules, rs...)
	}
	return rules
}

func price(s string) bool { return s != "" && decimalRE.MatchString(s) }

func rule(meter, price string, when []map[string]any) map[string]any {
	r := map[string]any{"meter": meter, "price": price, "per": 1}
	if len(when) > 0 {
		r["when"] = when
	}
	return r
}

// entry is an override giving a meter's price, with its conditions.
type entry struct {
	price     string
	minTokens *big.Rat // nil: no token condition
	minText   string
	time      map[string]any // nil: no time condition
	minutes   []bool         // the week's minutes the time condition covers, Monday 00:00 first
}

// overrideRules turns the overrides that give a meter's price into rules. Later overrides win, so an
// override on prompt tokens alone holds up to the least threshold of the later ones; overrides with time
// windows must not overlap one another. ok false: the overrides cannot be stated exactly.
func overrideRules(meter string, os []Override, get func(*Override) string) ([]map[string]any, bool) {
	var es []entry
	for i := range os {
		v := get(&os[i])
		if v == "" {
			continue
		}
		if !price(v) {
			return nil, false
		}
		e, ok := conditions(&os[i])
		if !ok {
			return nil, false
		}
		e.price = v
		es = append(es, e)
	}
	timed := false
	for _, e := range es {
		if e.time != nil {
			timed = true
		}
	}
	var out []map[string]any
	if !timed {
		for i, e := range es {
			if e.minTokens == nil {
				return nil, false // an override with no condition: it is the base price, stated twice
			}
			var upper *big.Rat
			upperText := ""
			for _, l := range es[i+1:] {
				if upper == nil || l.minTokens.Cmp(upper) < 0 {
					upper, upperText = l.minTokens, l.minText
				}
			}
			if upper != nil && upper.Cmp(e.minTokens) <= 0 {
				continue // a later override always wins
			}
			when := []map[string]any{{"attr": "input_tokens", "op": ">", "number": e.minText}}
			if upper != nil {
				when = append(when, map[string]any{"attr": "input_tokens", "op": "<=", "number": upperText})
			}
			out = append(out, rule(meter, e.price, when))
		}
		return out, true
	}
	for i, e := range es {
		if e.time == nil {
			return nil, false
		}
		for _, l := range es[i+1:] {
			if l.time == nil || overlap(e.minutes, l.minutes) {
				return nil, false
			}
		}
		var when []map[string]any
		if e.minTokens != nil {
			when = append(when, map[string]any{"attr": "input_tokens", "op": ">", "number": e.minText})
		}
		when = append(when, map[string]any{"attr": "time", "op": "within", "time": e.time})
		out = append(out, rule(meter, e.price, when))
	}
	return out, true
}

var weekdays = map[string]int{"monday": 1, "tuesday": 2, "wednesday": 3, "thursday": 4, "friday": 5, "saturday": 6,
	"sunday": 7}

// conditions reads an override's conditions; ok false where one cannot be stated.
func conditions(o *Override) (entry, bool) {
	var e entry
	if o.MinPromptTokens != nil {
		s := o.MinPromptTokens.String()
		if !decimalRE.MatchString(s) {
			return e, false
		}
		e.minTokens, _ = new(big.Rat).SetString(s)
		e.minText = s
	}
	if o.UTCStart == nil && o.UTCEnd == nil && o.UTCDays == nil {
		if e.minTokens == nil {
			return e, false
		}
		return e, true
	}
	days := []int{1, 2, 3, 4, 5, 6, 7}
	if o.UTCDays != nil {
		days = nil
		seen := map[int]bool{}
		for _, d := range o.UTCDays {
			n, ok := weekdays[d]
			if !ok {
				return e, false
			}
			if !seen[n] {
				seen[n] = true
				days = append(days, n)
			}
		}
		if len(days) == 0 {
			return e, false
		}
	}
	type span struct{ from, to int } // minutes of the day, [from, to)
	var spans []span
	switch {
	case o.UTCStart == nil && o.UTCEnd == nil:
		spans = []span{{0, 1440}}
	case o.UTCStart == nil || o.UTCEnd == nil:
		return e, false
	default:
		from, ok1 := clock(*o.UTCStart, false)
		to, ok2 := clock(*o.UTCEnd, true)
		if !ok1 || !ok2 || from == to || from == 1440 {
			return e, false
		}
		if to == 0 {
			to = 1440
		}
		if from < to {
			spans = []span{{from, to}}
		} else {
			spans = []span{{from, 1440}, {0, to}}
		}
	}
	var hours []string
	for _, s := range spans {
		hours = append(hours, hhmm(s.from)+"-"+hhmm(s.to))
	}
	e.time = map[string]any{"time_zone": "UTC", "windows": []map[string]any{{"weekdays": days, "hours": hours}}}
	e.minutes = make([]bool, 7*1440)
	for _, d := range days {
		for _, s := range spans {
			for m := s.from; m < s.to; m++ {
				e.minutes[(d-1)*1440+m] = true
			}
		}
	}
	return e, true
}

// clock reads an HHMM clock number as minutes of the day; 2400 only as an end.
func clock(n json.Number, end bool) (int, bool) {
	v, err := n.Int64()
	if err != nil || v < 0 {
		return 0, false
	}
	h, m := int(v/100), int(v%100)
	if m >= 60 || h > 24 || h == 24 && (m != 0 || !end) {
		return 0, false
	}
	return h*60 + m, true
}

func hhmm(min int) string { return fmt.Sprintf("%02d:%02d", min/60, min%60) }

func overlap(a, b []bool) bool {
	for i := range a {
		if a[i] && b[i] {
			return true
		}
	}
	return false
}

// discount is the book's discount as OpenRouter writes it, when it is a fraction other than 0.
func discount(p *Pricing) string {
	if p.Discount == nil {
		return ""
	}
	d, ok := new(big.Rat).SetString(p.Discount.String())
	if !ok || d.Sign() == 0 {
		return ""
	}
	return p.Discount.String()
}
