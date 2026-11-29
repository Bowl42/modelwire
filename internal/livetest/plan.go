package livetest

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/pricing"
)

// Kind is what a dialect's registered codec does, which decides the checks a target gets.
type Kind string

const (
	Chat          Kind = "chat"
	Image         Kind = "image"
	Video         Kind = "video"
	Speech        Kind = "speech"
	Transcription Kind = "transcription"
	Embedding     Kind = "embedding"
)

// KindOf says what a registered codec does: chat (an endpoint of neutral requests and responses, the
// stream where the codec has one), image, video, speech, transcription or embedding; false for the other
// kinds (files, batches, token counts, prompt revision, model listings), which the suite does not send.
// The kind is the codec's contract, so a dialect registered later is sent as soon as it is registered.
func KindOf(name string) (Kind, bool) {
	if _, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](name); err == nil {
		return Chat, true
	}
	if _, err := wire.CodecOf[wire.ImageCodec](name); err == nil {
		return Image, true
	}
	if _, err := wire.CodecOf[wire.VideoCodec](name); err == nil {
		return Video, true
	}
	if _, err := wire.CodecOf[wire.SpeechCodec](name); err == nil {
		return Speech, true
	}
	if _, err := wire.CodecOf[wire.TranscriptionCodec](name); err == nil {
		return Transcription, true
	}
	if _, err := wire.CodecOf[wire.EmbeddingCodec](name); err == nil {
		return Embedding, true
	}
	return "", false
}

// Target is one dialect of one endpoint of a provider site, at the region the run sends to.
type Target struct {
	Provider *catalog.Provider
	Site     *catalog.Site
	Endpoint catalog.Endpoint
	Dialect  string
	Kind     Kind
	// Region is the region requests name ("" none): the site's run region where the endpoint serves it.
	Region string
	// Scope is the deployment scope the run's account is in (ScopeVar); empty: each candidate is viewed in
	// the scope of the run region it is listed under (Candidate.Scope).
	Scope string
	// Off says why the target is not sent to in this run (the endpoint does not serve the run's region);
	// empty: it is.
	Off string
}

// Name is the target's test name: provider/site/endpoint/dialect.
func (t Target) Name() string {
	return t.Provider.Key + "/" + t.Site.Key + "/" + t.Endpoint.Key + "/" + t.Dialect
}

// Location is where the target's requests go, as catalog conditions and listings see it.
func (t Target) Location() catalog.Location {
	return catalog.Location{Site: t.Site.Key, Region: t.Region, Scope: t.Scope, Endpoint: t.Endpoint.Key}
}

// Targets lists every provider site x endpoint x dialect of the catalog whose codec is of a kind the
// suite sends, by provider, site, endpoint and dialect as the catalog orders them. An endpoint that lists
// regions is sent to only at the site's run region (SiteRegion); one that lists none is sent to with the
// run region where the site would route that region to it, else with none. A dialect a provider service
// carries (a request that names no model) is listed off: the suite sends models.
func Targets(c *catalog.Catalog, env Getenv) []Target {
	keys := make([]string, 0, len(c.Providers))
	for k := range c.Providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []Target
	for _, k := range keys {
		p := c.Providers[k]
		for i := range p.Sites {
			s := &p.Sites[i]
			region, scope := SiteRegion(p, s, env), env(ScopeVar(p, s))
			for _, e := range s.Endpoints {
				for _, d := range e.Dialects {
					kind, ok := KindOf(d)
					if !ok {
						continue
					}
					t := Target{Provider: p, Site: s, Endpoint: e, Dialect: d, Kind: kind, Scope: scope}
					switch {
					case serviceOf(p, d) != "":
						t.Off = fmt.Sprintf("the dialect is the %s service's, whose requests name no model", serviceOf(p, d))
					case len(e.Regions) > 0 && contains(e.Regions, region):
						t.Region = region
					case len(e.Regions) > 0:
						t.Off = fmt.Sprintf("the endpoint serves %s, not the run region %q (set %s)",
							strings.Join(e.Regions, ", "), region, RegionVar(p, s))
					default:
						if r, ok := s.Endpoint(d, region); ok && region != "" && r.BaseURL == e.BaseURL && r.Key == e.Key {
							t.Region = region
						}
					}
					out = append(out, t)
				}
			}
		}
	}
	return out
}

// serviceOf is the key of the provider service whose dialect d is, or "".
func serviceOf(p *catalog.Provider, d string) string {
	for _, s := range p.Services {
		if s.Dialect == d {
			return s.Key
		}
	}
	return ""
}

// Candidate is a catalog model a target can be sent with: its view for the dialect at the target's
// location, the id requests name, and what one probe costs by the catalog's prices.
type Candidate struct {
	Model *catalog.Model
	// ID is the id requests name; InferenceGeo where that id is one of a platform's profiles.
	ID, InferenceGeo string
	// Scope is the deployment scope the model is viewed in: the target's, else the scope of the run region
	// its listing names (the one the site makes default for the model's release first).
	Scope string
	Cost  Cost
	// Media is the request plan of an image or video target.
	Media *MediaPlan
}

// Cost is what a probe costs by the catalog: the price of Meter in Currency for one probe (chat: 1000
// input and 100 output tokens; other kinds: one unit of the first meter of MetersOf priced), or, with Plans, that the site bills it
// from those subscription plans' quota. Neither: the catalog prices it nowhere at the target, and the
// candidate sorts last.
type Cost struct {
	Meter    string
	Currency string
	Amount   *big.Rat
	// Plans are the site plans whose quota the probe draws on (catalog Quote.Plans).
	Plans []string
	// Err is why the catalog's prices could not be evaluated (the candidate sorts as unpriced).
	Err error
}

func (c Cost) String() string {
	if c.Err != nil {
		return "price error: " + c.Err.Error()
	}
	if c.Plans != nil {
		return "plan " + strings.Join(c.Plans, "|")
	}
	if c.Amount == nil {
		return "unpriced"
	}
	return c.Currency + " " + trimRat(c.Amount) + " (" + c.Meter + ")"
}

func trimRat(r *big.Rat) string {
	s := r.FloatString(8)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

// Probe sizes the chat cost of a candidate is computed for.
const (
	ProbeInputTokens  = 1000
	ProbeOutputTokens = 100
)

// Meters a probe of a kind other than chat is priced by, in order: the first the catalog prices at the
// target is the candidate's (registry meters: catalog/registry.json). Speech is billed by the characters
// of its text, the length of the audio made, or tokens; transcription by the length of the audio heard,
// or tokens; embeddings by input tokens.
var (
	ImageMeters         = []string{"images_out", "image_out", "image_tokens", "requests"}
	VideoMeters         = []string{"video_out_seconds", "videos_out", "video_tokens", "video_out", "requests"}
	SpeechMeters        = []string{"text_in_characters", "audio_out_duration", "audio_out", "text_in", "billing_units", "requests"}
	TranscriptionMeters = []string{"audio_in_duration", "audio_in", "text_in", "text_out", "billing_units", "requests"}
	EmbeddingMeters     = []string{"text_in", "billing_units", "requests"}
)

// MetersOf are the meters a probe of kind k is priced by (nil for chat, priced by text_in and text_out).
func MetersOf(k Kind) []string {
	switch k {
	case Image:
		return ImageMeters
	case Video:
		return VideoMeters
	case Speech:
		return SpeechMeters
	case Transcription:
		return TranscriptionMeters
	case Embedding:
		return EmbeddingMeters
	}
	return nil
}

// Candidates lists the catalog models a target can be sent with, cheapest first: the provider's own
// models and its offers (extra adds offers read live, OpenRouter's), each viewed for the target's dialect
// at its location, served there, not retired at now, open to any account, doing the target's kind of
// task, and with a request id for the target. The order is deterministic: priced before billed from a
// plan before unpriced; for other kinds than chat the earlier meter of MetersOf first; then the
// currency most candidates are priced in; then the amount; then the id.
func Candidates(c *catalog.Catalog, t Target, extra []*catalog.Offer, now time.Time) ([]Candidate, Rejections, error) {
	var all []*catalog.Model
	for _, m := range c.Models() {
		if m.Provider == t.Provider && m.Offer == nil {
			all = append(all, m)
		}
	}
	offers := append([]*catalog.Offer(nil), t.Provider.Offers()...)
	for _, o := range extra {
		if o.Provider == t.Provider {
			offers = append(offers, o)
		}
	}
	for _, o := range offers {
		m, err := o.Model()
		if err != nil {
			return nil, nil, fmt.Errorf("offer %s: %w", o.IDs[0].ID, err)
		}
		all = append(all, m)
	}
	var out []Candidate
	rej := Rejections{}
	for _, m := range all {
		cand, why, err := candidate(m, t, now)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", m.ID, err)
		}
		if why != "" {
			rej[why]++
			continue
		}
		out = append(out, cand)
	}
	rank := currencyRank(out)
	sort.SliceStable(out, func(i, j int) bool { return less(out[i], out[j], t.Kind, rank) })
	return out, rej, nil
}

// Rejections count the provider's models and offers that were not candidates, by reason.
type Rejections map[string]int

func (r Rejections) String() string {
	keys := make([]string, 0, len(r))
	for k := range r {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s: %d", k, r[k]))
	}
	return strings.Join(out, "; ")
}

// Reasons a model or offer is not a candidate.
const (
	rejDialect  = "not on the dialect"
	rejSite     = "not listed at the site, region or endpoint"
	rejRegion   = "not in the region"
	rejRetired  = "retired"
	rejAccess   = "restricted access"
	rejTask     = "another kind of task"
	rejID       = "no id for the region, endpoint or dialect"
	rejNoOutput = "no output mode the suite can request"
)

// candidate views a model file or an offer's view for a target; why says why it is not a candidate.
func candidate(m *catalog.Model, t Target, now time.Time) (Candidate, string, error) {
	if !m.Serves(t.Dialect) {
		return Candidate{}, rejDialect, nil
	}
	loc := t.Location()
	l, listed := m.Listing(loc)
	if !listed && t.Scope == "" {
		for _, sc := range regionScopes(t.Site, t.Region, m.ReleasedAt) {
			loc.Scope = sc
			if l, listed = m.Listing(loc); listed {
				break
			}
		}
		if !listed {
			loc.Scope = ""
		}
	}
	if m.Sites != nil && !listed {
		return Candidate{}, rejSite, nil
	}
	if t.Region != "" && len(m.Regions) > 0 && !contains(m.Regions, t.Region) {
		return Candidate{}, rejRegion, nil
	}
	if label, dates := m.LifecycleIn(loc); label == "retired" || retired(dates, now) {
		return Candidate{}, rejRetired, nil
	}
	v, err := m.For(t.Dialect)
	if err != nil {
		return Candidate{}, "", err
	}
	if v, err = v.At(loc); err != nil {
		return Candidate{}, "", err
	}
	if v.Access == "restricted" || gated(v.AccessConditions) || listed && gated(l.AccessConditions) {
		return Candidate{}, rejAccess, nil
	}
	if !doesKind(v, t.Kind) {
		return Candidate{}, rejTask, nil
	}
	ids := []catalog.OfferID{{ID: m.ID}}
	switch {
	case m.Offer != nil:
		ids = m.Offer.IDs
	case listed && len(l.IDs) > 0:
		ids = l.IDs
	}
	id, ok := pickID(ids, t)
	if !ok {
		return Candidate{}, rejID, nil
	}
	cand := Candidate{Model: v, ID: id.ID, InferenceGeo: id.InferenceGeo, Scope: loc.Scope}
	switch t.Kind {
	case Chat:
		cand.Cost = chatCost(v, Attrs(t, cand))
	case Image, Video:
		plan, ok := PlanMedia(v, t.Kind)
		if !ok {
			return Candidate{}, rejNoOutput, nil
		}
		cand.Media = &plan
		cand.Cost = mediaCost(v, plan, Attrs(t, cand))
	default:
		cand.Cost = unitCost(v, MetersOf(t.Kind), Attrs(t, cand))
	}
	return cand, "", nil
}

// regionScopes are the site's scopes that cover a region, those the site makes default for a model
// released at released first.
func regionScopes(s *catalog.Site, region, released string) []string {
	var def, other []string
	for _, sc := range s.Scopes {
		if region == "" || !contains(sc.Regions, region) {
			continue
		}
		if d := sc.DefaultFor; d != nil && (d.ReleasedFrom == "" || released != "" && released >= d.ReleasedFrom) &&
			(d.ReleasedBefore == "" || released != "" && released < d.ReleasedBefore) {
			def = append(def, sc.Key)
		} else {
			other = append(other, sc.Key)
		}
	}
	return append(def, other...)
}

// retired reports whether the dates say the model no longer serves at now.
func retired(d *catalog.LifecycleDates, now time.Time) bool {
	if d == nil || d.RetiresAt == "" {
		return false
	}
	at, err := catalog.ParseInstant(d.RetiresAt, "", false)
	return err == nil && !now.Before(at)
}

// gated reports whether access conditions hold a model back from accounts the publisher has not admitted.
func gated(cs []catalog.AccessCondition) bool {
	for _, c := range cs {
		switch c.Kind {
		case "allow_listed", "approval_required", "plan_required":
			return true
		}
	}
	return false
}

// doesKind reports whether a model does the target's kind of task: chat for chat dialects (a model whose
// tasks the catalog does not list counts, as does one whose modalities it does not state), generation or
// edit for image and video, text_to_speech for speech, speech_to_text or speech_translation for
// transcription, embedding (of text, where the catalog states the input modalities) for embeddings.
func doesKind(v *catalog.Model, k Kind) bool {
	switch k {
	case Chat:
		if len(v.Tasks) > 0 && !contains(v.Tasks, "chat") {
			return false
		}
		if v.Modalities != nil {
			if len(v.Modalities.Input) > 0 && !contains(v.Modalities.Input, "text") {
				return false
			}
			if len(v.Modalities.Output) > 0 && !contains(v.Modalities.Output, "text") {
				return false
			}
		}
		return true
	case Image:
		return len(v.Tasks) == 0 || contains(v.Tasks, "image_generation") || contains(v.Tasks, "image_edit")
	case Video:
		return len(v.Tasks) == 0 || contains(v.Tasks, "video_generation")
	case Speech:
		return len(v.Tasks) == 0 || contains(v.Tasks, "text_to_speech")
	case Transcription:
		return len(v.Tasks) == 0 || contains(v.Tasks, "speech_to_text") || contains(v.Tasks, "speech_translation")
	case Embedding:
		if len(v.Tasks) > 0 && !contains(v.Tasks, "embedding") {
			return false
		}
		return v.Modalities == nil || len(v.Modalities.Input) == 0 || contains(v.Modalities.Input, "text")
	}
	return false
}

// pickID is the first id that the target's region, endpoint and dialect may name.
func pickID(ids []catalog.OfferID, t Target) (catalog.OfferID, bool) {
	for _, id := range ids {
		if len(id.Regions) > 0 && (t.Region == "" || !contains(id.Regions, t.Region)) {
			continue
		}
		if len(id.Endpoints) > 0 && !contains(id.Endpoints, t.Endpoint.Key) {
			continue
		}
		if len(id.Dialects) > 0 && !contains(id.Dialects, t.Dialect) {
			continue
		}
		return id, true
	}
	return catalog.OfferID{}, false
}

// Attrs are the request attributes price conditions see for a candidate of a target: where it goes, and
// the modalities of its probe: text in and out for chat, text in and audio out for speech, audio in and
// text out for transcription, text in and embedding out for embeddings; a media plan adds its own
// (MediaPlan.Attrs).
func Attrs(t Target, c Candidate) catalog.Attrs {
	s := map[string]string{"site": t.Site.Key, "dialect": t.Dialect}
	if t.Region != "" {
		s["region"] = t.Region
	}
	if c.Scope != "" {
		s["scope"] = c.Scope
	}
	if t.Endpoint.Key != "" {
		s["endpoint"] = t.Endpoint.Key
	}
	if c.InferenceGeo != "" {
		s["inference_geo"] = c.InferenceGeo
	}
	in, out := []string{"text"}, []string{"text"}
	switch t.Kind {
	case Speech:
		out = []string{"audio"}
	case Transcription:
		in = []string{"audio"}
	case Embedding:
		out = []string{"embedding"}
	}
	sets := map[string][]string{"input_modalities": in, "output_modalities": out}
	return catalog.Attrs{Strings: s, Sets: sets, Numbers: map[string]*big.Rat{}}
}

// UnitPrice is the price of one unit of a meter at the attributes, by currency (the first tier: from
// zero); a currency whose tier is unpriced is left out. plans, where set, are the site plans whose quota
// the use draws on instead (no price then).
func UnitPrice(v *catalog.Model, meter string, a catalog.Attrs) (prices map[string]*big.Rat, plans []string, err error) {
	qs, err := v.Price(meter, a)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]*big.Rat{}
	for _, q := range qs {
		if q.Plans != nil {
			return nil, q.Plans, nil
		}
		if len(q.Tiers) == 0 || q.Tiers[0].Unpriced || q.Tiers[0].Price == nil {
			continue
		}
		per, ok := Per(string(q.Tiers[0].Per))
		if !ok {
			return nil, nil, fmt.Errorf("%s: per %q is neither a number nor a duration", meter, q.Tiers[0].Per)
		}
		out[q.Currency] = new(big.Rat).Quo(q.Tiers[0].Price, per)
	}
	return out, nil, nil
}

// Charge is what usage costs by the catalog: per currency priced for every meter given, the sum of
// quantity x unit price; Meters with quantity 0 are not needed priced. Where the site bills the use from
// plans, plans names them and nothing is summed or unpriced.
func Charge(v *catalog.Model, a catalog.Attrs, quantities map[string]float64) (sum map[string]*big.Rat, unpriced, plans []string, err error) {
	if plans, ok := v.Provider.BilledByPlan(a); ok {
		return nil, nil, plans, nil
	}
	meters := make([]string, 0, len(quantities))
	for m := range quantities {
		meters = append(meters, m)
	}
	sort.Strings(meters)
	for _, m := range meters {
		q := quantities[m]
		if q == 0 {
			continue
		}
		ps, _, err := UnitPrice(v, m, a)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(ps) == 0 {
			unpriced = append(unpriced, m)
			continue
		}
		qr := new(big.Rat)
		qr.SetFloat64(q)
		next := map[string]*big.Rat{}
		for cur, p := range ps {
			if sum != nil && sum[cur] == nil {
				continue
			}
			base := new(big.Rat)
			if sum != nil {
				base = sum[cur]
			}
			next[cur] = new(big.Rat).Add(base, new(big.Rat).Mul(p, qr))
		}
		sum = next
	}
	return sum, unpriced, nil, nil
}

// Per is a price's per as a number of units: a count (1000000), or an ISO 8601 duration in seconds
// (PT1S, PT20M, PT1H) for meters counted in seconds.
func Per(s string) (*big.Rat, bool) {
	if r, ok := new(big.Rat).SetString(s); ok {
		return r, r.Sign() > 0
	}
	d, ok := strings.CutPrefix(s, "PT")
	if !ok || len(d) < 2 {
		return nil, false
	}
	unit := map[byte]int64{'S': 1, 'M': 60, 'H': 3600}[d[len(d)-1]]
	n, ok := new(big.Rat).SetString(d[:len(d)-1])
	if unit == 0 || !ok || n.Sign() <= 0 {
		return nil, false
	}
	return n.Mul(n, big.NewRat(unit, 1)), true
}

func chatCost(v *catalog.Model, a catalog.Attrs) Cost {
	a.Numbers["input_tokens"], a.Numbers["output_tokens"] = big.NewRat(ProbeInputTokens, 1), big.NewRat(ProbeOutputTokens, 1)
	sum, unpriced, plans, err := Charge(v, a, map[string]float64{"text_in": ProbeInputTokens, "text_out": ProbeOutputTokens})
	if plans != nil {
		return Cost{Meter: "text_in+text_out", Plans: plans}
	}
	if err != nil || len(unpriced) > 0 || len(sum) == 0 {
		return Cost{Meter: "text_in+text_out", Err: err}
	}
	cur := firstKey(sum)
	return Cost{Meter: "text_in+text_out", Currency: cur, Amount: sum[cur]}
}

func mediaCost(v *catalog.Model, p MediaPlan, a catalog.Attrs) Cost {
	return unitCost(v, MetersOf(p.Kind), p.Attrs(v, a))
}

// unitCost is the price of one unit of the first of meters the catalog prices at a.
func unitCost(v *catalog.Model, meters []string, a catalog.Attrs) Cost {
	for _, m := range meters {
		ps, plans, err := UnitPrice(v, m, a)
		if err != nil {
			return Cost{Meter: m, Err: err}
		}
		if plans != nil {
			return Cost{Meter: m, Plans: plans}
		}
		if len(ps) > 0 {
			cur := firstKey(ps)
			return Cost{Meter: m, Currency: cur, Amount: ps[cur]}
		}
	}
	return Cost{Meter: strings.Join(meters, "|")}
}

func firstKey(m map[string]*big.Rat) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys[0]
}

// currencyRank orders currencies by how many candidates are priced in them, most first, then by name.
func currencyRank(cs []Candidate) map[string]int {
	n := map[string]int{}
	for _, c := range cs {
		if c.Cost.Amount != nil {
			n[c.Cost.Currency]++
		}
	}
	curs := make([]string, 0, len(n))
	for c := range n {
		curs = append(curs, c)
	}
	sort.Slice(curs, func(i, j int) bool {
		if n[curs[i]] != n[curs[j]] {
			return n[curs[i]] > n[curs[j]]
		}
		return curs[i] < curs[j]
	})
	out := map[string]int{}
	for i, c := range curs {
		out[c] = i
	}
	return out
}

func less(a, b Candidate, k Kind, rank map[string]int) bool {
	if (a.Cost.Amount == nil) != (b.Cost.Amount == nil) {
		return a.Cost.Amount != nil
	}
	if (a.Cost.Plans == nil) != (b.Cost.Plans == nil) {
		return a.Cost.Plans != nil
	}
	if a.Cost.Amount != nil {
		if meters := MetersOf(k); meters != nil {
			if ia, ib := index(meters, a.Cost.Meter), index(meters, b.Cost.Meter); ia != ib {
				return ia < ib
			}
		}
		if ra, rb := rank[a.Cost.Currency], rank[b.Cost.Currency]; ra != rb {
			return ra < rb
		}
		if c := a.Cost.Amount.Cmp(b.Cost.Amount); c != 0 {
			return c < 0
		}
	}
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	return a.Model.ID < b.Model.ID
}

func index(l []string, s string) int {
	for i, x := range l {
		if x == s {
			return i
		}
	}
	return len(l)
}

func contains(l []string, s string) bool { return index(l, s) < len(l) }

// MediaPlan is the smallest image or video request the catalog says a model makes: its size, resolution,
// aspect ratio and length, and whether it needs an input image (an edit-only image model, an
// image-to-video mode).
type MediaPlan struct {
	Kind                          Kind
	Size, Resolution, AspectRatio string
	Seconds                       *float64
	// Input is the role an input image plays; empty: the request carries none.
	Input neutral.MediaRole
	// InputURLOnly: the catalog lists the model's input forms and base64 is not among them.
	InputURLOnly bool
}

// Attrs are the price attributes of the plan's request for model v added to a: its output resolution
// (and the priced request parameter of v whose values name it), length, and modalities (text and the
// input image in; the image or video out).
func (p MediaPlan) Attrs(v *catalog.Model, a catalog.Attrs) catalog.Attrs {
	if p.Resolution != "" {
		a.Strings["output_resolution"] = p.Resolution
		for _, x := range v.Parameters {
			if x.Priced != nil && *x.Priced && contains(x.Values, p.Resolution) {
				a.Strings["parameters."+x.Name] = p.Resolution
			}
		}
	}
	if p.Seconds != nil {
		a.Numbers["seconds"] = new(big.Rat).SetFloat64(*p.Seconds)
	}
	in := []string{"text"}
	if p.Input != "" {
		in = append(in, "image")
	}
	a.Sets = map[string][]string{"input_modalities": in, "output_modalities": {string(p.Kind)}}
	return a
}

func (p MediaPlan) String() string {
	var parts []string
	for _, x := range []string{p.Size, p.Resolution, p.AspectRatio} {
		if x != "" {
			parts = append(parts, x)
		}
	}
	if p.Seconds != nil {
		parts = append(parts, strconv.FormatFloat(*p.Seconds, 'f', -1, 64)+"s")
	}
	if p.Input != "" {
		parts = append(parts, "input "+string(p.Input))
	}
	return strings.Join(parts, " ")
}

// PlanMedia picks the smallest output the catalog states for an image or video model. Image: the output
// with the fewest pixels (a WIDTHxHEIGHT size, else the smallest resolution word), else the smallest
// square the output size rule allows, else the API's default. Video: a generate mode from text (else from
// an image, with one as the first frame) of the smallest resolution, at its shortest length (the API's
// default where the mode states none). False: no mode the suite can send.
func PlanMedia(v *catalog.Model, k Kind) (MediaPlan, bool) {
	p := MediaPlan{Kind: k}
	switch k {
	case Image:
		if v.Image != nil {
			best := -1
			for i, o := range v.Image.Outputs {
				if best < 0 || outputPixels(o.Size, o.Resolution) < outputPixels(v.Image.Outputs[best].Size, v.Image.Outputs[best].Resolution) {
					best = i
				}
			}
			if best >= 0 {
				o := v.Image.Outputs[best]
				if _, ok := sizePixels(o.Size); ok {
					p.Size = o.Size
				}
				p.Resolution, p.AspectRatio = o.Resolution, o.AspectRatio
			} else if r := v.Image.OutputSizeRule; r != nil {
				p.Size = ruleSquare(r)
			}
			p.InputURLOnly = len(v.Image.InputForms) > 0 && !contains(v.Image.InputForms, "base64")
		}
		if len(v.Tasks) > 0 && !contains(v.Tasks, "image_generation") {
			p.Input = neutral.RoleSource
		}
		return p, true
	case Video:
		if v.Video == nil {
			return p, false
		}
		var best *catalog.VideoMode
		var bestSecs float64
		for i := range v.Video.OutputModes {
			m := &v.Video.OutputModes[i]
			if m.Operation != "" && m.Operation != "generate" || m.InputType != "text" && m.InputType != "image" ||
				m.UpscaledFrom != "" || len(m.FollowsInput) > 0 {
				continue
			}
			secs, ok := shortest(m)
			if !ok {
				secs = math.MaxFloat64 // the mode states no length: the API's default, ordered last
			}
			if best == nil || videoLess(m, secs, best, bestSecs) {
				best, bestSecs = m, secs
			}
		}
		if best == nil {
			return p, false
		}
		p.Resolution, p.AspectRatio = best.Resolution, best.AspectRatio
		if bestSecs != math.MaxFloat64 {
			p.Seconds = &bestSecs
		}
		if _, ok := sizePixels(best.Size); ok {
			p.Size = best.Size
		}
		if best.InputType == "image" {
			p.Input = neutral.RoleFirstFrame
			p.InputURLOnly = len(v.Video.InputForms) > 0 && !contains(v.Video.InputForms, "base64")
		}
		return p, true
	}
	return p, false
}

func videoLess(a *catalog.VideoMode, as float64, b *catalog.VideoMode, bs float64) bool {
	if (a.InputType == "text") != (b.InputType == "text") {
		return a.InputType == "text"
	}
	pa, pb := outputPixels(a.Size, a.Resolution), outputPixels(b.Size, b.Resolution)
	if pa != pb {
		return pa < pb
	}
	return as < bs
}

// shortest is a mode's shortest length: its smallest listed length, else its range's minimum.
func shortest(m *catalog.VideoMode) (float64, bool) {
	if len(m.Seconds) > 0 {
		min := m.Seconds[0]
		for _, s := range m.Seconds {
			if s < min {
				min = s
			}
		}
		return float64(min), true
	}
	if m.SecondsRange != nil {
		if f, err := strconv.ParseFloat(m.SecondsRange.Min, 64); err == nil && f > 0 {
			if m.SecondsRange.MinExclusive {
				f = float64(int(f) + 1)
			}
			return f, true
		}
	}
	return 0, false
}

// outputPixels orders outputs by size: a WIDTHxHEIGHT size's pixels, else a resolution word's (480p,
// 720P, 1K, 2k, 4K) as its number squared, else the most.
func outputPixels(size, resolution string) int {
	if n, ok := sizePixels(size); ok {
		return n
	}
	r := strings.ToLower(strings.TrimSpace(resolution))
	if r == "" {
		return 1 << 62
	}
	mult := 1
	switch {
	case strings.HasSuffix(r, "k"):
		mult, r = 1000, strings.TrimSuffix(r, "k")
	case strings.HasSuffix(r, "p"):
		r = strings.TrimSuffix(r, "p")
	}
	f, err := strconv.ParseFloat(r, 64)
	if err != nil {
		return 1<<62 - 1
	}
	n := int(f * float64(mult))
	return n * n
}

func sizePixels(size string) (int, bool) {
	w, h, ok := strings.Cut(strings.ToLower(size), "x")
	if !ok {
		w, h, ok = strings.Cut(size, "*")
	}
	if !ok {
		return 0, false
	}
	wi, err1 := strconv.Atoi(strings.TrimSpace(w))
	hi, err2 := strconv.Atoi(strings.TrimSpace(h))
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return wi * hi, true
}

// ruleSquare is the smallest square size a size rule allows, or "" where it states no lower bound.
func ruleSquare(r *catalog.SizeRule) string {
	side := 0
	if r.MinPixels != nil {
		for side*side < *r.MinPixels {
			side++
		}
	}
	if r.MinEdgePx != nil && *r.MinEdgePx > side {
		side = *r.MinEdgePx
	}
	if side == 0 {
		return ""
	}
	if r.MultipleOfPx != nil && *r.MultipleOfPx > 0 {
		m := *r.MultipleOfPx
		side = (side + m - 1) / m * m
	}
	return fmt.Sprintf("%dx%d", side, side)
}

// Call is one request a probe sent and what its answer says it used: the request (what EstimateRequest
// counts: a speech request's characters), the answer (its stated length: a speech or transcription
// response; nil for others) and its usage (nil: the answer reported none).
type Call struct {
	Request  any
	Response any
	Usage    *neutral.Usage
}

// Bill is what a probe's calls cost through package pricing.
type Bill struct {
	// Assessment prices the quantities; nil where the site bills the calls from a plan (Plans) or nothing
	// was measured.
	Assessment *pricing.Assessment
	// Quantities are the settled quantities of every call (pricing.Settle, then Combine).
	Quantities []pricing.Quantity
	// Uncounted are meters the catalog prices whose quantity neither the answer reports nor the request
	// counts (a speech request without the catalog's billed_characters rule).
	Uncounted []pricing.MissingQuantity
	// Unmeasured: no call reported or counted anything, while the catalog prices these meters of the kind.
	Unmeasured []string
	// Plans are the site plans whose quota the calls draw on.
	Plans []string
}

// BillProfile is the suite's reading of the tariff (pricing.Profile): the library's default, and a
// duration meter the answer does not report billed from the length the response states.
func BillProfile() pricing.Profile {
	p := pricing.DefaultProfile()
	p.DurationFromResponse = true
	return p
}

// BillCalls prices a probe's calls of kind k with model v at attributes a, in currency where it is not
// empty: per call, the estimate of its request (pricing.EstimateRequest), settled with its usage and the
// length its answer states (pricing.Settle under BillProfile), and one request where the catalog prices
// requests and the call reports none; the calls combined (pricing.Combine) and assessed (pricing.Assess).
// A counting rule missing for a meter the catalog does not price at a is not Uncounted.
func BillCalls(v *catalog.Model, k Kind, a catalog.Attrs, currency string, calls []Call) (*Bill, error) {
	b := &Bill{}
	if plans, ok := v.Provider.BilledByPlan(a); ok {
		b.Plans = plans
		return b, nil
	}
	priced := func(meter string) bool {
		ps, plans, err := UnitPrice(v, meter, a)
		return err == nil && (len(ps) > 0 || plans != nil)
	}
	prof := pricing.WithProfile(BillProfile())
	lists := make([][]pricing.Quantity, 0, len(calls))
	for _, c := range calls {
		est, err := pricing.EstimateRequest(c.Request, v, prof)
		if err != nil {
			return nil, err
		}
		var u neutral.Usage
		if c.Usage != nil {
			u = *c.Usage
		}
		opts := []pricing.Option{prof}
		switch r := c.Response.(type) {
		case *neutral.SpeechResponse, *neutral.TranscriptionResponse:
			opts = append(opts, pricing.WithResponse(r))
		}
		qs, miss, err := pricing.Settle(est, u, v, opts...)
		if err != nil {
			return nil, err
		}
		for _, m := range miss {
			if priced(m.Meter) {
				b.Uncounted = append(b.Uncounted, m)
			}
		}
		if len(qs) > 0 && priced("requests") && !hasMeter(qs, "requests") {
			qs = append(qs, pricing.Quantity{Meter: "requests", Quantity: big.NewRat(1, 1), Basis: pricing.BasisMeasured, From: pricing.FromRequest})
		}
		lists = append(lists, qs)
	}
	qs, err := pricing.Combine(lists...)
	if err != nil {
		return nil, err
	}
	b.Quantities = qs
	if len(qs) == 0 {
		for _, m := range MetersOf(k) {
			if priced(m) {
				b.Unmeasured = append(b.Unmeasured, m)
			}
		}
		return b, nil
	}
	attrs := a
	if len(calls) == 1 && calls[0].Usage != nil {
		attrs = pricing.UsageAttrs(*calls[0].Usage, a)
	}
	opts := []pricing.Option{prof}
	if currency != "" {
		opts = append(opts, pricing.WithCurrency(currency))
	}
	if b.Assessment, err = pricing.Assess(v, qs, attrs, opts...); err != nil {
		return nil, err
	}
	return b, nil
}

func hasMeter(qs []pricing.Quantity, meter string) bool {
	for _, q := range qs {
		if q.Meter == meter {
			return true
		}
	}
	return false
}

// UsageGaps are the counts of a usage a decoder left without their Reported bit: a non-zero count is one
// the wire stated, and Reported says so (neutral.Usage.Reported).
func UsageGaps(u *neutral.Usage) []string {
	if u == nil {
		return nil
	}
	var out []string
	for _, c := range []struct {
		name string
		n    int
		bit  neutral.UsageFields
	}{{"input_tokens", u.InputTokens, neutral.UsageInputTokens}, {"output_tokens", u.OutputTokens, neutral.UsageOutputTokens},
		{"cache_read_tokens", u.CacheReadTokens, neutral.UsageCacheReadTokens}, {"reasoning_tokens", u.ReasoningTokens, neutral.UsageReasoningTokens},
		{"tool_input_tokens", u.ToolInputTokens, neutral.UsageToolInputTokens}} {
		if c.n != 0 && !u.Reported.Has(c.bit) {
			out = append(out, fmt.Sprintf("%s %d is not marked reported", c.name, c.n))
		}
	}
	return out
}

// DescribeUsage says what a usage reports: its Reported counts and its Units, by meter.
func DescribeUsage(u *neutral.Usage) string {
	if u == nil {
		return "none"
	}
	var parts []string
	for _, c := range []struct {
		name string
		n    int
		bit  neutral.UsageFields
	}{{"in", u.InputTokens, neutral.UsageInputTokens}, {"out", u.OutputTokens, neutral.UsageOutputTokens}} {
		if u.Reported.Has(c.bit) {
			parts = append(parts, fmt.Sprintf("%s=%d", c.name, c.n))
		}
	}
	keys := make([]string, 0, len(u.Units))
	for k := range u.Units {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, k+"="+string(u.Units[k]))
	}
	for _, m := range []map[string]int{u.InputByModality, u.OutputByModality} {
		ks := make([]string, 0, len(m))
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			parts = append(parts, fmt.Sprintf("%s:%d", k, m[k]))
		}
	}
	if len(parts) == 0 {
		return "no counts"
	}
	return strings.Join(parts, " ")
}
