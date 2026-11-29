package upstream_test

import (
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/upstream"
)

// BaseRoot: one relay root, each dialect at its own documented base path, merged with what the root ends
// with and listed in Changes.
func TestBaseRoot(t *testing.T) {
	cat := load(t)
	const r = "https://relay.example.com"
	bearer := []catalog.Auth{{Kind: "bearer"}}
	u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: r + "/", Mode: upstream.BaseRoot, Preset: upstream.NativeAuth,
		Dialects: []string{"openai.chat_completions", "google.generate_content", "anthropic.messages", "ark.tasks",
			"newapi.videos", "openrouter.images", "zhipu.images", "openai.models"},
		Auth: map[string][]catalog.Auth{"newapi.videos": bearer}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"openai.chat_completions": r + "/v1", "google.generate_content": r, "anthropic.messages": r,
		"ark.tasks": r + "/api/v3", "newapi.videos": r + "/v1", "openrouter.images": r + "/api/v1", "zhipu.images": r + "/api/paas/v4",
		"openai.models": r + "/v1"}
	for _, d := range u.Dialects {
		if d.BaseURL != want[d.Name] {
			t.Errorf("%s: %s, want %s", d.Name, d.BaseURL, want[d.Name])
		}
		added := ""
		if len(d.Changes) == 1 {
			added = d.Changes[0].Added
		}
		if wantAdded := want[d.Name][len(r):]; added != wantAdded || (wantAdded == "") != (len(d.Changes) == 0) {
			t.Errorf("%s: changes %v", d.Name, d.Changes)
		}
	}
	for _, tc := range []struct {
		base, dialect, want string
		reason              upstream.Reason
	}{
		{r + "/team", "openai.chat_completions", r + "/team/v1", ""},
		{r + "/v1", "openai.chat_completions", r + "/v1", ""},     // the root already ends with it
		{r + "/api", "openrouter.images", r + "/api/v1", ""},      // merged, not /api/api/v1
		{r + "/api/paas", "zhipu.images", r + "/api/paas/v4", ""}, // merged
		{r + "/v1", "anthropic.messages", "", upstream.ReasonCorrection},
		{r + "/v1", "ark.tasks", "", upstream.ReasonVersionConflict},
		{r + "/v1/team", "openai.chat_completions", "", upstream.ReasonVersionConflict},
		{r, "volcspeech.asr_file", "", upstream.ReasonSeveralBases},
		{r, "google.predict_long_running", "", upstream.ReasonNoDocumentedBase},
	} {
		u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: tc.base, Mode: upstream.BaseRoot, Preset: upstream.NativeAuth,
			Dialects: []string{tc.dialect}})
		var e *upstream.Error
		switch {
		case tc.reason != "":
			if !errors.As(err, &e) || e.Err != upstream.ErrAmbiguousBase || e.Reason != tc.reason {
				t.Errorf("%s %s: %v", tc.base, tc.dialect, err)
			}
		case err != nil || u.Dialects[0].BaseURL != tc.want:
			t.Errorf("%s %s: %v %v", tc.base, tc.dialect, u, err)
		}
	}
}

// Under BaseRoot, a dialect's own base is complete, read as BaseChecked: an account-specific base for a
// dialect whose documented base path holds account values, beside dialects completed from the root.
func TestBaseRootWithOwnBase(t *testing.T) {
	cat := load(t)
	const r = "https://relay.example.com"
	agent := r + "/vertex/v1/projects/p-1/locations/us-central1"
	u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: r, Mode: upstream.BaseRoot, Preset: upstream.NativeAuth,
		Dialects: []string{"openai.chat_completions", "google.predict_long_running", "volcspeech.asr_file"},
		Bases:    map[string]upstream.DialectBase{"google.predict_long_running": {URL: agent}, "volcspeech.asr_file": {URL: r + "/api/v3/auc/bigmodel/idle"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{r + "/v1", agent, r + "/api/v3/auc/bigmodel/idle"}
	for i, d := range u.Dialects {
		if d.BaseURL != want[i] || (i > 0) != (len(d.Changes) == 0) {
			t.Errorf("%s: %s %v", d.Name, d.BaseURL, d.Changes)
		}
	}
	// read as BaseChecked: an own base that needs a correction or names another version is still refused
	for _, own := range []string{r + "/v1/projects/p-1/locations/us-central1/publishers/google/models/veo:predictLongRunning", r + "/v2/projects/p/locations/l"} {
		_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: r, Mode: upstream.BaseRoot, Preset: upstream.NativeAuth,
			Dialects: []string{"google.predict_long_running"}, Bases: map[string]upstream.DialectBase{"google.predict_long_running": {URL: own}}})
		if !errors.Is(err, upstream.ErrAmbiguousBase) {
			t.Errorf("%s: %v", own, err)
		}
	}
}

// A dialect's own base URL replaces the target's, read the same way.
func TestBaseURLs(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1", Preset: upstream.NativeAuth,
		Dialects: []string{"openai.chat_completions", "google.generate_content"},
		Bases:    map[string]upstream.DialectBase{"google.generate_content": {URL: "https://relay.example.com/gemini"}}})
	if err != nil || u.Dialects[0].BaseURL != "https://relay.example.com/v1" || u.Dialects[1].BaseURL != "https://relay.example.com/gemini" {
		t.Errorf("%v %v", u, err)
	}
	_, err = upstream.Resolve(cat, upstream.ManualTarget{Preset: upstream.NativeAuth, Dialects: []string{"openai.chat_completions"},
		Bases: map[string]upstream.DialectBase{"openai.responses": {URL: "https://relay.example.com/v1"}}})
	if !errors.Is(err, upstream.ErrInvalidTarget) || !errors.Is(err, upstream.ErrInvalidBase) {
		t.Errorf("a base for an unused dialect, and none for a used one: %v", err)
	}
}

func TestLookup(t *testing.T) {
	cat := load(t)
	type want struct {
		site, endpoint string
		kind           upstream.MatchKind
		region         string
		vars           map[string]string
	}
	for _, tc := range []struct {
		url  string
		want []want // the matches ranked first, in order; nil: none
	}{
		{"https://open.bigmodel.cn/api/coding/paas/v4/chat/completions", []want{{"cn", "coding", upstream.MatchOperation, "", nil}}},
		{"https://open.bigmodel.cn/api/paas/v4", []want{{"cn", "standard", upstream.MatchExact, "", nil}}},
		{"HTTPS://OPEN.BIGMODEL.CN/api/paas/v4", []want{{"cn", "standard", upstream.MatchExact, "", nil}}},
		// unversioned bases, as gateways store them
		{"https://open.bigmodel.cn/api/coding/paas", []want{{"cn", "coding", upstream.MatchUnversioned, "", nil}}},
		{"https://open.bigmodel.cn/api/paas", []want{{"cn", "standard", upstream.MatchUnversioned, "", nil}}},
		{"https://api.openai.com", []want{{"api", "api", upstream.MatchUnversioned, "", nil}}},
		{"https://ark.cn-beijing.volces.com", []want{{"ark", "api", upstream.MatchPrefix, "", nil}, {"ark", "compatible", upstream.MatchPrefix, "", nil}}},
		{"https://openrouter.ai/api", []want{{"api", "anthropic", upstream.MatchExact, "", nil}, {"api", "api", upstream.MatchUnversioned, "", nil}}},
		// the path is compared exactly: an upper-case path matches the host only
		{"https://open.bigmodel.cn/API/CODING/PAAS/V4", []want{{"cn", "standard", upstream.MatchHost, "", nil}}},
		// within a kind, the longest base first: coding_v3 (/api/coding/v3) before coding (/api/coding),
		// though the catalog lists coding first
		{"https://ark.cn-beijing.volces.com/api/coding/v3/chat/completions", []want{{"ark", "coding_v3", upstream.MatchOperation, "", nil},
			{"ark", "coding", upstream.MatchOperation, "", nil}}},
		// and the longest matched path first among prefixes
		{"https://us-central1-aiplatform.googleapis.com/v1/projects/p", []want{{"agent_platform", "api", upstream.MatchPrefix, "us-central1", map[string]string{"project": "p"}}}},
		{"https://ark.cn-beijing.volces.com/api/coding/v3/", []want{{"ark", "coding_v3", upstream.MatchExact, "", nil}, {"ark", "coding", upstream.MatchOperation, "", nil}}},
		{"https://bedrock-runtime.us-west-2.amazonaws.com/model/m/converse", []want{{"bedrock", "runtime", upstream.MatchOperation, "us-west-2", nil}}},
		{"https://BEDROCK-MANTLE.eu-west-1.api.aws/openai/v1/responses", []want{{"bedrock", "mantle_openai", upstream.MatchOperation, "eu-west-1", nil}}},
		{"https://ws-123.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", []want{
			{"cn", "workspace_openai_ap-southeast-1", upstream.MatchExact, "ap-southeast-1", map[string]string{"workspace_id": "ws-123"}},
			{"intl", "workspace_openai_ap-southeast-1", upstream.MatchExact, "ap-southeast-1", map[string]string{"workspace_id": "ws-123"}}}},
		{"https://us-central1-aiplatform.googleapis.com/v1/projects/p-1/locations/us-central1/publishers/google/models/veo:predictLongRunning",
			[]want{{"agent_platform", "api", upstream.MatchOperation, "us-central1", map[string]string{"project": "p-1"}}}},
		{"https://api.deepseek.com/chat/completions?x=1", []want{{"api", "api", upstream.MatchOperation, "", nil}}},
		{"https://relay.example.com/v1", nil},
	} {
		got, err := upstream.Lookup(cat, tc.url)
		if err != nil || (tc.want == nil) != (len(got) == 0) || len(got) < len(tc.want) {
			t.Errorf("Lookup(%s) = %v %v", tc.url, got, err)
			continue
		}
		for i, w := range tc.want {
			g := got[i]
			if g.Target.Site != w.site || g.Endpoint != w.endpoint || g.Kind != w.kind || g.Target.Region != w.region ||
				!reflect.DeepEqual(g.Target.Variables, w.vars) || len(g.Missing) > 0 {
				t.Errorf("Lookup(%s)[%d] = %v, want %+v", tc.url, i, g, w)
			}
		}
	}
	if _, err := upstream.Lookup(cat, "https://user:s3cr3t@api.openai.com/v1"); !errors.Is(err, upstream.ErrInvalidBase) {
		t.Errorf("credentials: %v", err)
	}
}

// A looked-up official line serves every face of its site: the endpoint it matched is a hint for its own
// dialects, the others resolve on their own (OpenRouter's /api is its Anthropic endpoint's base, and its
// OpenAI-shaped and media dialects are at /api/v1; DeepSeek's root serves its Anthropic face at
// /anthropic); a base stored without its version finds the endpoint it is the base of.
func TestLookupMultiFace(t *testing.T) {
	cat := load(t)
	for _, tc := range []struct {
		url  string
		want map[string]string
	}{
		{"https://openrouter.ai/api", map[string]string{"anthropic.messages": "https://openrouter.ai/api",
			"openai.chat_completions": "https://openrouter.ai/api/v1", "openrouter.images": "https://openrouter.ai/api/v1",
			"openai.audio_speech": "https://openrouter.ai/api/v1", "openrouter.videos": "https://openrouter.ai/api/v1"}},
		{"https://api.deepseek.com", map[string]string{"openai.chat_completions": "https://api.deepseek.com",
			"anthropic.messages": "https://api.deepseek.com/anthropic", "openai.models": "https://api.deepseek.com"}},
		{"https://open.bigmodel.cn/api/coding/paas", map[string]string{"openai.chat_completions": "https://open.bigmodel.cn/api/coding/paas/v4",
			"anthropic.messages": "https://open.bigmodel.cn/api/anthropic", "zhipu.images": "https://open.bigmodel.cn/api/paas/v4"}},
		{"https://open.bigmodel.cn/api/paas", map[string]string{"openai.chat_completions": "https://open.bigmodel.cn/api/paas/v4"}},
		// the host alone hints api's dialects; Ark's Anthropic face is served at compatible and at the
		// Coding Plan's base, which bills apart: a choice the target must make (TestPlanEndpointsAreAChoice)
		{"https://ark.cn-beijing.volces.com", map[string]string{"openai.chat_completions": "https://ark.cn-beijing.volces.com/api/v3",
			"ark.images": "https://ark.cn-beijing.volces.com/api/v3"}},
		{"https://api.openai.com", map[string]string{"openai.chat_completions": "https://api.openai.com/v1"}},
	} {
		ms, err := upstream.Lookup(cat, tc.url)
		if err != nil || len(ms) == 0 {
			t.Fatalf("%s: %v", tc.url, err)
		}
		target := ms[0].Target
		target.Dialects = sortedKeys(tc.want)
		u, err := upstream.Resolve(cat, target)
		if err != nil {
			t.Errorf("%s: %v", tc.url, err)
			continue
		}
		for _, d := range u.Dialects {
			if d.BaseURL != tc.want[d.Name] {
				t.Errorf("%s %s: %s, want %s", tc.url, d.Name, d.BaseURL, tc.want[d.Name])
			}
		}
	}
}

func sortedKeys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A manual base on an official host whose base has path placeholders the URL does not give: the match says
// which are missing (and nothing panics).
func TestOfficialHostMissing(t *testing.T) {
	cat := load(t)
	for _, base := range []string{"https://us-central1-aiplatform.googleapis.com", "https://us-central1-aiplatform.googleapis.com/v1/projects"} {
		_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: base, Dialects: []string{"google.predict_long_running"},
			Preset: upstream.NativeAuth})
		var e *upstream.Error
		if !errors.As(err, &e) || e.Err != upstream.ErrOfficialEndpoint || len(e.Matches) != 1 || e.Matches[0].Kind != upstream.MatchPrefix ||
			e.Matches[0].Target.Region != "us-central1" || !slices.Equal(e.Matches[0].Missing, []string{"project"}) {
			t.Errorf("%s: %v %+v", base, err, e)
		}
	}
}

// Lookup and the official-host check never panic: every catalog endpoint's host alone, with every prefix
// of its path (placeholders filled or left as written), and with random paths.
func TestLookupNoPanic(t *testing.T) {
	cat := load(t)
	var urls []string
	for _, p := range cat.Providers {
		for _, s := range p.Sites {
			for _, e := range s.Endpoints {
				base := e.BaseURL
				for _, fill := range []string{"", "x", "us-east-1"} {
					b := base
					if fill != "" {
						b = placeholderRE.ReplaceAllString(base, fill)
					}
					origin, path := b, ""
					if i := strings.Index(b[8:], "/"); i >= 0 {
						origin, path = b[:8+i], b[8+i:]
					}
					urls = append(urls, origin, origin+"/", origin+"/zz", origin+"//", origin+"/%2F")
					segs := strings.Split(strings.Trim(path, "/"), "/")
					for k := range segs {
						urls = append(urls, origin+"/"+strings.Join(segs[:k+1], "/"), origin+"/"+strings.Join(segs[:k+1], "/")+"/extra/path")
					}
				}
			}
		}
	}
	for _, u := range urls {
		for _, d := range []string{"openai.chat_completions", "google.predict_long_running", "anthropic.messages"} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("%s %s: panic %v", u, d, r)
					}
				}()
				upstream.Lookup(cat, u)
				upstream.Resolve(cat, upstream.ManualTarget{BaseURL: u, Dialects: []string{d}, Preset: upstream.NativeAuth})
			}()
		}
	}
	if len(urls) < 1000 {
		t.Errorf("only %d URLs", len(urls))
	}
}

var placeholderRE = regexp.MustCompile(`\{[a-z_]+\}`)

// FuzzLookup: no URL makes Lookup or a manual target's official-host check panic.
func FuzzLookup(f *testing.F) {
	for _, s := range []string{"https://us-central1-aiplatform.googleapis.com", "https://bedrock-runtime.us-east-1.amazonaws.com/x",
		"https://ws.cn-beijing.maas.aliyuncs.com/apps/anthropic", "https://open.bigmodel.cn/API", "http://h/%zz", "https://a/b?c#d"} {
		f.Add(s)
	}
	cat := loadF(f)
	f.Fuzz(func(t *testing.T, u string) {
		upstream.Lookup(cat, u)
		upstream.Resolve(cat, upstream.ManualTarget{BaseURL: u, Dialects: []string{"google.predict_long_running"}, Preset: upstream.NativeAuth})
	})
}

// A manual target on an official host is refused with the catalog endpoints it means, ranked, the best
// first; a region its host names against the target's is reported.
func TestOfficialHost(t *testing.T) {
	cat := load(t)
	for _, tc := range []struct {
		base, region, dialect string
		site, endpoint        string
		kind                  upstream.MatchKind
		mismatch              bool
	}{
		{"https://open.bigmodel.cn/api/paas", "", "openai.chat_completions", "cn", "standard", upstream.MatchUnversioned, false},
		{"https://open.bigmodel.cn/api/coding/paas", "", "openai.chat_completions", "cn", "coding", upstream.MatchUnversioned, false},
		{"https://bedrock-runtime.us-west-2.amazonaws.com", "us-east-1", "bedrock.converse", "bedrock", "runtime", upstream.MatchExact, true},
		{"https://api.openai.com/somewhere/else", "", "openai.chat_completions", "api", "api", upstream.MatchHost, false},
	} {
		for _, mode := range []upstream.BaseMode{upstream.BaseChecked, upstream.BaseExact, upstream.BaseRoot} {
			_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: tc.base, Region: tc.region, Dialects: []string{tc.dialect},
				Preset: upstream.NativeAuth, Mode: mode})
			var e *upstream.Error
			if !errors.As(err, &e) || e.Err != upstream.ErrOfficialEndpoint || len(e.Matches) == 0 ||
				e.Matches[0].Target.Site != tc.site || e.Matches[0].Endpoint != tc.endpoint || e.Matches[0].Kind != tc.kind ||
				tc.mismatch != (e.Detail != "") || !strings.Contains(err.Error(), tc.kind.String()) {
				t.Errorf("%s: %v", tc.base, err)
			}
		}
	}
}

// RelayConventions is opt-in and marked as a convention.
func TestRelayConventions(t *testing.T) {
	cat := load(t)
	target := upstream.ManualTarget{BaseURL: "https://relay.example.com/v1", Preset: upstream.NativeAuth,
		Dialects: []string{"anthropic.messages", "openai.chat_completions"}, Bases: map[string]upstream.DialectBase{"anthropic.messages": {URL: "https://relay.example.com"}}}
	u, err := upstream.Resolve(cat, target)
	if err != nil || u.Dialects[0].Models.How != upstream.ModelsUnknown {
		t.Fatalf("by default: %v %v", u, err)
	}
	target.RelayConventions = true
	u, err = upstream.Resolve(cat, target)
	if err != nil {
		t.Fatal(err)
	}
	// each face lists with its own publisher's models dialect at its own base
	want := map[string][2]string{"anthropic.messages": {"anthropic.models", "https://relay.example.com"},
		"openai.chat_completions": {"openai.models", "https://relay.example.com/v1"}}
	for _, d := range u.Dialects {
		m := d.Models
		if m.How != upstream.ModelsByConvention || m.Dialect != want[d.Name][0] || m.BaseURL != want[d.Name][1] || m.Convention == "" {
			t.Errorf("%s: %+v", d.Name, m)
		}
	}
	// a Gemini-only relay, an Anthropic-only one, and a face whose publisher defines no models dialect beside
	// an OpenAI-shaped one
	for _, tc := range []struct {
		dialects []string
		base     string
		want     [][2]string
	}{
		{[]string{"google.generate_content"}, "https://relay.example.com", [][2]string{{"google.models", "https://relay.example.com"}}},
		{[]string{"anthropic.messages"}, "https://relay.example.com", [][2]string{{"anthropic.models", "https://relay.example.com"}}},
		{[]string{"openai.chat_completions", "dashscope.text_generation"}, "https://relay.example.com", [][2]string{
			{"openai.models", "https://relay.example.com/v1"}, {"openai.models", "https://relay.example.com/v1"}}},
		{[]string{"dashscope.text_generation"}, "https://relay.example.com", [][2]string{{"", ""}}},
	} {
		u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: tc.base, Mode: upstream.BaseRoot, Preset: upstream.NativeAuth,
			Dialects: tc.dialects, RelayConventions: true})
		if err != nil {
			t.Fatal(err)
		}
		for i, d := range u.Dialects {
			if d.Models.Dialect != tc.want[i][0] || d.Models.BaseURL != tc.want[i][1] || (tc.want[i][0] != "") != (d.Models.How == upstream.ModelsByConvention) {
				t.Errorf("%v %s: %+v", tc.dialects, d.Name, d.Models)
			}
		}
	}
	// an opened models dialect is no convention
	target.Dialects = append(target.Dialects, "openai.models")
	u, _ = upstream.Resolve(cat, target)
	if u.Dialects[0].Models.How != upstream.ModelsByDialect {
		t.Errorf("%+v", u.Dialects[0].Models)
	}
}

// Auth is scoped to the endpoints the providers' pages name: x-api-key only where the Anthropic shape is
// served (DeepSeek, Alibaba, MiniMax, OpenRouter), Gemini's REST API without the Live API's query keys.
func TestEndpointAuthScoped(t *testing.T) {
	cat := load(t)
	kindsOf := func(provider, site, endpoint, dialect, region string) []string {
		u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: provider, Site: site, Endpoint: endpoint, Region: region,
			Variables: map[string]string{"workspace_id": "w"}, Dialects: []string{dialect}})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range u.Dialects[0].Auth {
			out = append(out, a.Kind+":"+a.Name)
		}
		return out
	}
	for _, tc := range []struct {
		provider, site, endpoint, dialect, region string
		want                                      []string
	}{
		{"deepseek", "", "api", "openai.chat_completions", "", []string{"bearer:"}},
		{"deepseek", "", "anthropic", "anthropic.messages", "", []string{"bearer:", "header:x-api-key"}},
		{"openrouter", "", "", "openai.chat_completions", "", []string{"bearer:"}},
		{"openrouter", "", "anthropic", "anthropic.messages", "", []string{"bearer:", "header:x-api-key"}},
		{"minimax", "intl", "openai", "openai.chat_completions", "", []string{"bearer:"}},
		{"minimax", "intl", "anthropic", "anthropic.messages", "", []string{"bearer:", "header:x-api-key"}},
		{"alibaba", "intl", "shared_openai_ap-southeast-1", "openai.chat_completions", "ap-southeast-1", []string{"bearer:"}},
		{"alibaba", "intl", "workspace_anthropic_cn-beijing", "anthropic.messages", "cn-beijing", []string{"bearer:", "header:x-api-key"}},
		{"google", "api", "", "google.generate_content", "", []string{"header:x-goog-api-key", "query:key", "bearer:"}},
		{"google", "api", "", "google.models", "", []string{"header:x-goog-api-key", "query:key", "bearer:"}},
		{"google", "api", "", "google.speech", "", []string{"header:x-goog-api-key", "query:key", "bearer:"}},
		{"google", "api", "", "google.embed_content", "", []string{"header:x-goog-api-key", "bearer:"}},
		{"google", "api", "", "google.interactions", "", []string{"header:x-goog-api-key", "bearer:"}},
		{"google", "api", "openai_compat", "openai.chat_completions", "", []string{"bearer:"}},
	} {
		if got := kindsOf(tc.provider, tc.site, tc.endpoint, tc.dialect, tc.region); !slices.Equal(got, tc.want) {
			t.Errorf("%s/%s %s: %v, want %v", tc.provider, tc.endpoint, tc.dialect, got, tc.want)
		}
	}
}

// Gemini's models methods sign with the query key their reference shows.
func TestGoogleQueryKey(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "google", Site: "api", Dialects: []string{"google.models"}})
	if err != nil {
		t.Fatal(err)
	}
	d := u.Dialects[0]
	q := d.AuthOfKind("query")
	if len(q) != 1 {
		t.Fatalf("%+v", d.Auth)
	}
	s, err := d.Signer(q[0], upstream.Credential{Key: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	api, _ := dialect.Lookup[*dialect.Models]("google.models")
	req, _, err := api.NewRequest(t.Context(), &neutral.ModelsRequest{}, d.Options()...)
	if err != nil || s.Sign(req) != nil || req.URL.String() != "https://generativelanguage.googleapis.com/v1beta/models?key=k1" {
		t.Errorf("%v %v", req.URL, err)
	}
}

// AuthOfKind picks by kind; Ark's two bearer ways are told apart by DeploymentIDsOnly.
func TestAuthOfKind(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "bytedance", Site: "ark", Endpoint: "api", Dialects: []string{"ark.images"}})
	if err != nil {
		t.Fatal(err)
	}
	b := u.Dialects[0].AuthOfKind("bearer")
	if len(b) != 2 || b[0].DeploymentIDsOnly || !b[1].DeploymentIDsOnly || len(u.Dialects[0].AuthOfKind("header")) != 0 {
		t.Errorf("%+v", b)
	}
}

// Endpoints picks an endpoint per dialect; Endpoint is the default for the rest; the site is inferred from
// an endpoint only one site has.
func TestEndpointsPerDialect(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "deepseek",
		Endpoints: map[string]string{"openai.chat_completions": "beta"},
		Dialects:  []string{"openai.chat_completions", "openai.completions", "anthropic.messages", "openai.models"}})
	if err == nil {
		t.Fatal("openai.completions is served by the beta endpoint only, whose purpose is beta features,: name it")
	}
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "deepseek",
		Endpoints: map[string]string{"openai.chat_completions": "beta", "openai.completions": "beta"},
		Dialects:  []string{"openai.chat_completions", "openai.completions", "anthropic.messages", "openai.models"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://api.deepseek.com/beta", "https://api.deepseek.com/beta", "https://api.deepseek.com/anthropic", "https://api.deepseek.com"}
	for i, d := range u.Dialects {
		if d.BaseURL != want[i] {
			t.Errorf("%s: %s", d.Name, d.BaseURL)
		}
	}
	// Endpoint is the default, Endpoints the exceptions
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "zhipu", Site: "cn", Endpoint: "coding",
		Endpoints: map[string]string{"anthropic.messages": "anthropic"}, Dialects: []string{"openai.chat_completions", "anthropic.messages"}})
	if err != nil || u.Dialects[0].Endpoint != "coding" || u.Dialects[1].Endpoint != "anthropic" {
		t.Errorf("%v %v", u, err)
	}
	// an unknown endpoint in Endpoints is an error even for a dialect not used
	_, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "deepseek", Endpoints: map[string]string{"openai.files": "gamma"},
		Dialects: []string{"openai.chat_completions"}})
	if !errors.Is(err, upstream.ErrInvalidTarget) {
		t.Errorf("unknown endpoint: %v", err)
	}
	// the site from an endpoint only one site has; Zhipu's coding is on both
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "minimax", Endpoints: map[string]string{"minimax.t2a": "t2a_us_west"},
		Dialects: []string{"minimax.t2a"}})
	if err != nil || u.Site != "intl" || u.Dialects[0].BaseURL != "https://api-uw.minimax.io" {
		t.Errorf("minimax: %v %v", u, err)
	}
	_, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "zhipu", Endpoint: "coding"})
	var e *upstream.Error
	if !errors.As(err, &e) || e.Reason != upstream.ReasonSiteChoice {
		t.Errorf("zhipu coding: %v", err)
	}
	// a listing target names the dialects only endpoints with a stated purpose serve only where it names one
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "deepseek"})
	if err != nil || slices.ContainsFunc(u.Dialects, func(d *upstream.Dialect) bool { return d.Name == "openai.completions" }) {
		t.Errorf("listing: %v %v", u, err)
	}
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "deepseek", Endpoints: map[string]string{"openai.completions": "beta"}})
	if err != nil || !slices.ContainsFunc(u.Dialects, func(d *upstream.Dialect) bool { return d.Name == "openai.completions" }) {
		t.Errorf("listing with an endpoint named: %v %v", u, err)
	}
}

// Each dialect's own base carries its own mode: one dialect read exactly, the others from the root.
func TestDialectBaseModes(t *testing.T) {
	cat := load(t)
	const r = "https://relay.example.com"
	u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: r, Mode: upstream.BaseRoot, Preset: upstream.NativeAuth,
		Dialects: []string{"openai.chat_completions", "ark.tasks", "openrouter.images"},
		Bases: map[string]upstream.DialectBase{
			"ark.tasks":         {Mode: upstream.BaseExact},                   // the root itself, taken as it is
			"openrouter.images": {URL: r + "/x/v1", Mode: upstream.BaseExact}, // a self-hosted OpenRouter shape at /x, taken as it is
		}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{r + "/v1", r, r + "/x/v1"}
	for i, d := range u.Dialects {
		if d.BaseURL != want[i] {
			t.Errorf("%s: %s, want %s", d.Name, d.BaseURL, want[i])
		}
	}
	// the same root read as a root for one dialect only
	u, err = upstream.Resolve(cat, upstream.ManualTarget{BaseURL: r + "/v1", Preset: upstream.NativeAuth,
		Dialects: []string{"openai.chat_completions", "ark.tasks"},
		Bases:    map[string]upstream.DialectBase{"ark.tasks": {URL: r, Mode: upstream.BaseRoot}}})
	if err != nil || u.Dialects[1].BaseURL != r+"/api/v3" {
		t.Errorf("%v %v", u, err)
	}
}
