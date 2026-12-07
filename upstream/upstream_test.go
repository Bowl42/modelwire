package upstream_test

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	_ "github.com/Bowl42/modelwire/dialect/all"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/upstream"
)

var neutralList = neutral.FileRequest{Operation: neutral.OpList}

func loadF(f *testing.F) *catalog.Catalog {
	f.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		f.Fatal(err)
	}
	return cat
}

func load(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// codecs lists the dialects of an endpoint the module has a codec for.
func codecs(e catalog.Endpoint) []string {
	var out []string
	for _, d := range e.Dialects {
		if catalog.Vocabulary().Dialects[d].NoCodec == nil {
			out = append(out, d)
		}
	}
	return out
}

// Every catalog endpoint resolves for every dialect it serves with a codec: at its base URL with the
// region and variables filled in, with the site's auth for it, and with no doubled segment. Looked up by its
// base URL (and by an operation's URL under it), it is among the targets Lookup gives, region and variables
// read back; given as a manual target's base, it is refused as an official endpoint naming that target. An
// endpoint none of whose dialects has a codec (a WebSocket API) is refused as not served.
func TestCatalogEndpointsResolve(t *testing.T) {
	cat := load(t)
	n := 0
	for _, p := range cat.Providers {
		for si := range p.Sites {
			s := &p.Sites[si]
			for _, e := range s.Endpoints {
				region := ""
				if len(e.Regions) > 0 {
					region = e.Regions[len(e.Regions)-1]
				}
				vars := map[string]string{}
				for _, v := range e.Variables {
					vars[v.Name] = "acct-" + strings.ReplaceAll(v.Name, "_", "-")
				}
				want, err := e.URL(region, vars)
				if err != nil {
					t.Fatal(err)
				}
				u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: p.Key, Site: s.Key, Region: region,
					Endpoint: e.Key, Variables: vars, Dialects: codecs(e)})
				if len(codecs(e)) == 0 {
					if !errors.Is(err, upstream.ErrDialectNotServed) {
						t.Errorf("%s/%s/%s, no dialect with a codec: %v, want %v", p.Key, s.Key, e.Key, err,
							upstream.ErrDialectNotServed)
					}
					continue
				}
				if err != nil {
					t.Errorf("%s/%s/%s: %v", p.Key, s.Key, e.Key, err)
					continue
				}
				mine := func(m upstream.Match) bool {
					x := m.Target
					return len(m.Missing) == 0 && m.Endpoint == e.Key && x.Provider == p.Key && x.Site == s.Key && x.Region == region &&
						(len(vars) == 0 && len(x.Variables) == 0 || reflect.DeepEqual(x.Variables, vars))
				}
				self := func(ms []upstream.Match) bool { return slices.ContainsFunc(ms, mine) }
				for _, l := range []string{want, want + "/", want + "/some/operation?alt=sse"} {
					ms, err := upstream.Lookup(cat, l)
					i := slices.IndexFunc(ms, mine)
					if err != nil || i < 0 || ms[i].Kind > upstream.MatchOperation || ms[0].Kind != ms[i].Kind {
						t.Errorf("Lookup(%s): %v %v", l, ms, err)
						continue
					}
					// the looked-up target sends each of the endpoint's dialects there, by its hint or by
					// default
					target := ms[i].Target
					target.Dialects = codecs(e)
					if len(target.Dialects) == 0 {
						continue
					}
					got, err := upstream.Resolve(cat, target)
					if err != nil {
						t.Errorf("Resolve(Lookup(%s)): %v", l, err)
						continue
					}
					for _, d := range got.Dialects {
						if d.BaseURL != want {
							t.Errorf("Resolve(Lookup(%s)) %s: %s", l, d.Name, d.BaseURL)
						}
					}
				}
				for _, d := range u.Dialects {
					n++
					if d.BaseURL != want || d.Endpoint != e.Key || !reflect.DeepEqual(d.Auth, s.AuthFor(e, d.Name)) {
						t.Errorf("%s/%s/%s %s: %s %s %v, want %s %s %v", p.Key, s.Key, e.Key, d.Name, d.BaseURL, d.Endpoint,
							d.Auth, want, e.Key, s.AuthFor(e, d.Name))
					}
					_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: want + "/", Dialects: []string{d.Name},
						Preset: upstream.NativeAuth, Mode: upstream.BaseExact})
					var ue *upstream.Error
					if !errors.As(err, &ue) || ue.Err != upstream.ErrOfficialEndpoint || !self(ue.Matches) {
						t.Errorf("%s as a manual %s base: %v", want, d.Name, err)
					}
				}
			}
		}
	}
	if n < 300 {
		t.Errorf("only %d endpoint dialects resolved", n)
	}
}

// A catalog target without dialects lists what the site serves for the region, each at its endpoint.
func TestCatalogTargetLists(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "openai", Region: "eu"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range u.Dialects {
		got[d.Name] = d.BaseURL
	}
	if got["openai.chat_completions"] != "https://eu.api.openai.com/v1" || got["openai.models"] != "https://api.openai.com/v1" {
		t.Errorf("eu: %v", got)
	}
	if _, err := u.Dialect("openai.chat_completions"); err != nil {
		t.Error(err)
	}
	_, err = u.Dialect("openrouter.images")
	var ue *upstream.Error
	if !errors.As(err, &ue) || ue.Err != upstream.ErrDialectNotServed || !slices.Contains(ue.Candidates, "openai.images_generations") {
		t.Errorf("an images dialect the target lacks: %v", err)
	}
	// with an endpoint key: only its dialects
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "deepseek", Endpoint: "beta"})
	if err != nil || len(u.Dialects) != 2 || u.Dialects[0].BaseURL != "https://api.deepseek.com/beta" {
		t.Errorf("deepseek beta: %+v %v", u, err)
	}
	// a catalogued dialect without a codec is left out of a listing, and named alone it is an error
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "amazon", Region: "us-east-1", Endpoint: "runtime"})
	if err != nil || slices.ContainsFunc(u.Dialects, func(d *upstream.Dialect) bool { return d.Name == "bedrock.twelvelabs_marengo" }) {
		t.Errorf("bedrock runtime: %v", err)
	}
}

// The manual base table: each case is read in one mode (BaseChecked unless stated).
func TestManualNormalise(t *testing.T) {
	cat := load(t)
	type change = upstream.Change
	const (
		checked   = upstream.BaseChecked
		corrected = upstream.BaseCorrected
		exact     = upstream.BaseExact
	)
	ambiguous := upstream.ErrAmbiguousBase
	const r = "https://relay.example.com"
	for _, tc := range []struct {
		base, dialect string
		mode          upstream.BaseMode
		want          string
		changes       []change
		err           error
		reason        upstream.Reason
		candidates    []string
	}{
		// with and without the version segment; candidates built from the dialect's documented base path
		{base: r + "/v1", dialect: "openai.chat_completions", want: r + "/v1"},
		// a bare relay host: DeepSeek's root is a fact about DeepSeek's host, not this one
		{base: r, dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonVersionMissing},
		{base: r, dialect: "openai.chat_completions", mode: corrected, err: ambiguous, reason: upstream.ReasonVersionMissing},
		{base: r, dialect: "openai.chat_completions", mode: exact, want: r},
		{base: r + "/x", dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonVersionMissing},
		{base: r + "/api", dialect: "openrouter.images", err: ambiguous, reason: upstream.ReasonVersionMissing},
		{base: r + "/api/paas", dialect: "zhipu.images", err: ambiguous, reason: upstream.ReasonVersionMissing},
		{base: r, dialect: "zhipu.images", err: ambiguous, reason: upstream.ReasonVersionMissing},
		{base: r, dialect: "newapi.videos", err: ambiguous, reason: upstream.ReasonVersionMissing},
		{base: r, dialect: "openai.videos", err: ambiguous, reason: upstream.ReasonVersionMissing},
		{base: r + "/v1", dialect: "newapi.videos", want: r + "/v1"},
		{base: r, dialect: "anthropic.messages", want: r},
		{base: r + "/v1", dialect: "anthropic.messages", err: ambiguous, reason: upstream.ReasonCorrection, candidates: []string{r, r + "/v1"}},
		{base: r + "/v1", dialect: "anthropic.messages", mode: corrected, want: r,
			changes: []change{{Removed: "v1", Reason: "the dialect's paths start with it"}}},
		{base: r + "/v1", dialect: "anthropic.messages", mode: exact, want: r + "/v1"},
		{base: r + "/v1beta", dialect: "google.generate_content", mode: corrected, want: r,
			changes: []change{{Removed: "v1beta", Reason: "the dialect's paths start with it"}}},
		{base: "http://localhost:8000/v1", dialect: "openai.embeddings", want: "http://localhost:8000/v1"},
		// another version than the dialect's: never swapped
		{base: r + "/v1", dialect: "ark.tasks", err: ambiguous, reason: upstream.ReasonVersionConflict},
		{base: r + "/v1beta", dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonVersionConflict},
		// a base path any catalog endpoint serving the dialect has is accepted (Gemini's OpenAI face, a
		// Zhipu-style mirror, Ark's)
		{base: r + "/v1beta/openai", dialect: "openai.chat_completions", want: r + "/v1beta/openai"},
		{base: r + "/api/paas/v4", dialect: "openai.chat_completions", want: r + "/api/paas/v4"},
		{base: r + "/api/v3", dialect: "openai.chat_completions", want: r + "/api/v3"},
		{base: r + "/compatible-mode/v1", dialect: "openai.chat_completions", want: r + "/compatible-mode/v1"},
		// a version-like ending alone is no documented mount
		{base: r + "/x/v1", dialect: "openrouter.images", want: r + "/x/v1"},
		{base: r + "/x/v1", dialect: "openrouter.images", mode: exact, want: r + "/x/v1"},
		{base: r + "/foo/v4", dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonVersionConflict},
		{base: r + "/v2", dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonVersionConflict},
		{base: r + "/v1beta/openai", dialect: "google.generate_content", err: ambiguous, reason: upstream.ReasonVersionConflict},
		{base: r + "/v1", dialect: "google.generate_content", err: ambiguous, reason: upstream.ReasonVersionConflict},
		{base: r + "/v1", dialect: "google.generate_content", mode: corrected, err: ambiguous, reason: upstream.ReasonVersionConflict},
		{base: r + "/v2", dialect: "anthropic.messages", mode: corrected, err: ambiguous, reason: upstream.ReasonVersionConflict},
		{base: r + "/v1", dialect: "dashscope.text_generation", err: ambiguous, reason: upstream.ReasonVersionConflict},
		{base: r + "/v1", dialect: "ark.tasks", mode: exact, want: r + "/v1"},
		// documented base paths and sub-path mounts are kept
		{base: r + "/api/paas/v4", dialect: "zhipu.images", want: r + "/api/paas/v4"},
		{base: r + "/team/api/v3", dialect: "ark.tasks", want: r + "/team/api/v3"},
		{base: r + "/apps/anthropic", dialect: "anthropic.messages", want: r + "/apps/anthropic"},
		{base: r + "/api/v1", dialect: "openrouter.images", want: r + "/api/v1"},
		{base: r + "/openai/v1", dialect: "openai.chat_completions", want: r + "/openai/v1"},
		{base: r + "/api/v3/auc/bigmodel/idle", dialect: "volcspeech.asr_file", want: r + "/api/v3/auc/bigmodel/idle"},
		// trailing slashes
		{base: r + "/v1///", dialect: "openai.responses", want: r + "/v1"},
		{base: "  " + r + "/v1/ ", dialect: "openai.responses", want: r + "/v1"},
		// repeated segments and legitimate mounts: corrected only when asked, kept as typed when exact
		{base: r + "/v1/v1", dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonCorrection, candidates: []string{r + "/v1", r + "/v1/v1"}},
		{base: r + "/v1/v1", dialect: "openai.chat_completions", mode: corrected, want: r + "/v1",
			changes: []change{{Removed: "v1", Reason: "the base repeated it"}}},
		{base: r + "/team/team/v1", dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonCorrection,
			candidates: []string{r + "/team/v1", r + "/team/team/v1"}},
		{base: r + "/team/team/v1", dialect: "openai.chat_completions", mode: exact, want: r + "/team/team/v1"},
		{base: r + "/v1/chat", dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonCorrection, candidates: []string{r + "/v1", r + "/v1/chat"}},
		{base: r + "/v1/chat", dialect: "openai.chat_completions", mode: corrected, want: r + "/v1",
			changes: []change{{Removed: "chat", Reason: "the dialect's paths start with it"}}},
		{base: r + "/v1/chat", dialect: "openai.chat_completions", mode: exact, want: r + "/v1/chat"},
		// a pasted operation URL, parameters included
		{base: r + "/v1/chat/completions", dialect: "openai.chat_completions", err: ambiguous, reason: upstream.ReasonCorrection,
			candidates: []string{r + "/v1", r + "/v1/chat/completions"}},
		{base: r + "/v1/chat/completions", dialect: "openai.chat_completions", mode: corrected, want: r + "/v1",
			changes: []change{{Removed: "chat/completions", Reason: "the base ended with an operation of the dialect"}}},
		{base: r + "/v1/chat/completions", dialect: "openai.chat_completions", mode: exact, want: r + "/v1/chat/completions"},
		{base: r + "/v1/messages", dialect: "anthropic.messages", mode: corrected, want: r,
			changes: []change{{Removed: "v1/messages", Reason: "the base ended with an operation of the dialect"}}},
		{base: r + "/v1/v1/messages", dialect: "anthropic.messages", mode: corrected, want: r,
			changes: []change{{Removed: "v1", Reason: "the base repeated it"}, {Removed: "v1/messages", Reason: "the base ended with an operation of the dialect"}}},
		{base: r + "/v1beta/models/gemini-x:generateContent", dialect: "google.generate_content", err: ambiguous, reason: upstream.ReasonCorrection,
			candidates: []string{r, r + "/v1beta/models/gemini-x:generateContent"}},
		{base: r + "/v1beta/models/gemini-x:streamGenerateContent", dialect: "google.generate_content", mode: corrected, want: r,
			changes: []change{{Removed: "v1beta/models/gemini-x:streamGenerateContent", Reason: "the base ended with an operation of the dialect"}}},
		{base: r + "/v1/models/gpt-x", dialect: "openai.models", mode: corrected, want: r + "/v1",
			changes: []change{{Removed: "models/gpt-x", Reason: "the base ended with an operation of the dialect"}}},
		// a fal queue path is a bare parameter: it fits any segment, so it recognises nothing
		{base: r + "/fal-ai", dialect: "fal.queue_images", want: r + "/fal-ai"},
		// the operation of another dialect of the same kind
		{base: r + "/v1/images", dialect: "openai.images_generations", err: upstream.ErrDialectNotServed, candidates: []string{"openrouter.images"}},
		{base: r + "/v1/images/generations", dialect: "openrouter.images", mode: corrected, err: upstream.ErrDialectNotServed,
			candidates: []string{"ark.images", "kling.images_generations", "openai.images_generations", "xai.images", "zhipu.images"}},
		{base: r + "/v1/images/generations", dialect: "openrouter.images", mode: exact, want: r + "/v1/images/generations"},
		{base: r + "/v1/completions", dialect: "openai.chat_completions", err: upstream.ErrDialectNotServed, candidates: []string{"openai.completions"}},
		{base: r + "/v1/images/generations", dialect: "openai.images_generations", mode: corrected, want: r + "/v1",
			changes: []change{{Removed: "images/generations", Reason: "the base ended with an operation of the dialect"}}},
		// escapes are kept as typed, and a segment holding an escaped slash is one segment
		{base: r + "/tenant%2Fblue/v1", dialect: "openai.chat_completions", want: r + "/tenant%2Fblue/v1"},
		{base: r + "/tenant%2Fv1/v1/v1", dialect: "openai.chat_completions", mode: corrected,
			want: r + "/tenant%2Fv1/v1", changes: []change{{Removed: "v1", Reason: "the base repeated it"}}},
		{base: r + "/a%3Fb/v1", dialect: "openai.chat_completions", want: r + "/a%3Fb/v1"},
		{base: r + "/a%23b/v1", dialect: "openai.chat_completions", mode: corrected, want: r + "/a%23b/v1"},
		{base: r + "/a%25b/v1/", dialect: "openai.chat_completions", mode: exact, want: r + "/a%25b/v1"},
		{base: r + "/my team/v1", dialect: "openai.chat_completions", want: r + "/my%20team/v1"},
		{base: r + "/my%20team/v1/chat%2Fcompletions", dialect: "openai.chat_completions", mode: exact, want: r + "/my%20team/v1/chat%2Fcompletions"},
		// not a base URL
		{base: "relay.example.com/v1", dialect: "openai.chat_completions", err: upstream.ErrInvalidBase},
		{base: r + "/v1?key=x", dialect: "openai.chat_completions", mode: exact, err: upstream.ErrInvalidBase},
		{base: "https://user:secret@relay.example.com/v1", dialect: "openai.chat_completions", err: upstream.ErrInvalidBase},
		{base: "https://{region}.example.com/v1", dialect: "openai.chat_completions", err: upstream.ErrInvalidBase},
		{base: "ftp://relay.example.com/v1", dialect: "openai.chat_completions", err: upstream.ErrInvalidBase},
		{base: r + "/a%zzb/v1", dialect: "openai.chat_completions", mode: exact, err: upstream.ErrInvalidBase},
		// an official host
		{base: "https://open.bigmodel.cn/api/paas", dialect: "openai.chat_completions", mode: exact, err: upstream.ErrOfficialEndpoint},
	} {
		name := fmt.Sprintf("%s %s mode %d", tc.base, tc.dialect, tc.mode)
		target := upstream.ManualTarget{BaseURL: tc.base, Dialects: []string{tc.dialect}, Preset: upstream.NativeAuth, Mode: tc.mode}
		if tc.dialect == "newapi.videos" { // no publisher: no native auth
			target.Auth = map[string][]catalog.Auth{tc.dialect: {{Kind: "bearer"}}}
		}
		u, err := upstream.Resolve(cat, target)
		if tc.err != nil {
			var ue *upstream.Error
			if !errors.Is(err, tc.err) || !errors.As(err, &ue) || !slices.Equal(ue.Candidates, tc.candidates) || ue.Reason != tc.reason {
				t.Errorf("%s: %v, want %v (%s) with %v", name, err, tc.err, tc.reason, tc.candidates)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		d := u.Dialects[0]
		if d.BaseURL != tc.want || !slices.Equal(d.Changes, tc.changes) {
			t.Errorf("%s: %s %v, want %s %v", name, d.BaseURL, d.Changes, tc.want, tc.changes)
		}
		// the base sends a request where it says: escapes kept, nothing read as a query or fragment
		if api, err := dialect.Lookup[dialect.Dialect](tc.dialect); err == nil && tc.mode != exact {
			for _, p := range api.Paths() {
				if strings.Contains(p, "{") {
					continue
				}
				r, err := http.NewRequest("GET", dialect.JoinURL(d.BaseURL, p), nil)
				if err != nil || r.URL.RawQuery != "" || r.URL.Fragment != "" || !strings.HasSuffix(r.URL.Path, "/"+p) {
					t.Errorf("%s: %s + %s = %v (%v)", name, d.BaseURL, p, r.URL, err)
				}
			}
		}
	}
}

// One base for several dialects is read for each: a relay at /v1 serving both OpenAI and Anthropic shapes.
func TestManualSeveralDialects(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1",
		Dialects: []string{"openai.chat_completions", "anthropic.messages", "openai.models"}, Preset: upstream.NativeAuth,
		Mode: upstream.BaseCorrected})
	if err != nil {
		t.Fatal(err)
	}
	if u.Dialects[0].BaseURL != "https://relay.example.com/v1" || u.Dialects[1].BaseURL != "https://relay.example.com" {
		t.Errorf("%s, %s", u.Dialects[0].BaseURL, u.Dialects[1].BaseURL)
	}
	for _, d := range u.Dialects {
		if d.Models.How != upstream.ModelsByDialect || d.Models.Dialect != "openai.models" || d.Models.BaseURL != "https://relay.example.com/v1" {
			t.Errorf("%s: models %+v", d.Name, d.Models)
		}
	}
}

func TestNativeAuth(t *testing.T) {
	cat := load(t)
	bearer := catalog.Auth{Kind: "bearer"}
	for _, tc := range []struct {
		dialect string
		want    []catalog.Auth
	}{
		{"openai.chat_completions", []catalog.Auth{bearer}},
		{"openai.videos", []catalog.Auth{bearer}}, // no OpenAI endpoint serves it: the site's auth
		{"anthropic.messages", []catalog.Auth{bearer, {Kind: "header", Name: "x-api-key"}}},
		{"google.generate_content", []catalog.Auth{{Kind: "header", Name: "x-goog-api-key"}, {Kind: "query", Name: "key"}, bearer}},
		{"google.embed_content", []catalog.Auth{{Kind: "header", Name: "x-goog-api-key"}, bearer}},
		{"kling.images_generations", []catalog.Auth{{Kind: "jwt_hs256"}, bearer}},
		{"fal.queue_images", []catalog.Auth{{Kind: "header", Name: "Authorization", Scheme: "Key"}}},
		{"bedrock.converse", []catalog.Auth{{Kind: "aws_sigv4", Service: "bedrock"}, bearer}},
	} {
		u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "https://relay.example.com",
			Dialects: []string{tc.dialect}, Preset: upstream.NativeAuth, Mode: upstream.BaseExact})
		if err != nil {
			t.Errorf("%s: %v", tc.dialect, err)
			continue
		}
		var got []catalog.Auth
		for _, a := range u.Dialects[0].Auth {
			got = append(got, catalog.Auth{Kind: a.Kind, Name: a.Name, Scheme: a.Scheme, Service: a.Service})
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.dialect, got, tc.want)
		}
	}
	// a dialect's own auth overrides the preset; new-api's video API has no publisher, so it needs its own
	xKey := catalog.Auth{Kind: "header", Name: "x-api-key"}
	u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1",
		Dialects: []string{"anthropic.messages", "newapi.videos"}, Preset: upstream.NativeAuth, Mode: upstream.BaseCorrected,
		Auth: map[string][]catalog.Auth{"anthropic.messages": {xKey}, "newapi.videos": {bearer}}})
	if err != nil || !reflect.DeepEqual(u.Dialects[0].Auth, []catalog.Auth{xKey}) || !reflect.DeepEqual(u.Dialects[1].Auth, []catalog.Auth{bearer}) {
		t.Errorf("overrides: %v", err)
	}
	_, err = upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1",
		Dialects: []string{"newapi.videos"}, Preset: upstream.NativeAuth})
	if !errors.Is(err, upstream.ErrNoAuth) {
		t.Errorf("new-api without auth: %v", err)
	}
}

// Headers: the dialect's protocol headers and the catalog's required ones, apart from the caller's; Options
// sends them all.
func TestHeaders(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "deepseek", Endpoint: "anthropic",
		Headers: http.Header{"x-team": {"blue"}}})
	if err != nil {
		t.Fatal(err)
	}
	files, _ := u.Dialect("anthropic.files")
	messages, _ := u.Dialect("anthropic.messages")
	want := http.Header{"Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"files-api-2025-04-14"}}
	if !reflect.DeepEqual(files.Headers, want) || !reflect.DeepEqual(messages.Headers, http.Header{"Anthropic-Version": {"2023-06-01"}}) {
		t.Errorf("vendor headers: %v; %v", files.Headers, messages.Headers)
	}
	if !reflect.DeepEqual(files.CallerHeaders, http.Header{"X-Team": {"blue"}}) {
		t.Errorf("caller headers: %v", files.CallerHeaders)
	}
	api, err := dialect.Lookup[*dialect.Files]("anthropic.files")
	if err != nil {
		t.Fatal(err)
	}
	req, _, err := api.NewRequest(t.Context(), &neutralList, files.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != "https://api.deepseek.com/anthropic/v1/files" || req.Header.Get("Anthropic-Beta") != "files-api-2025-04-14" ||
		req.Header.Get("X-Team") != "blue" || req.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Errorf("%s %v", req.URL, req.Header)
	}
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "openai", Dialects: []string{"openai.chat_completions"}})
	if err != nil || len(u.Dialects[0].Headers) != 0 || u.Dialects[0].Headers == nil {
		t.Errorf("openai: %v %v", u, err)
	}
}

func TestModelList(t *testing.T) {
	cat := load(t)
	for _, tc := range []struct {
		provider, site, endpoint, region, dialect string
		want                                      upstream.ModelList
	}{
		{"amazon", "", "runtime_openai", "eu-west-1", "openai.chat_completions", upstream.ModelList{How: upstream.ModelsByURL,
			URL: "https://bedrock.eu-west-1.amazonaws.com/foundation-models", Region: "eu-west-1",
			Auth: []catalog.Auth{{Kind: "aws_sigv4", Service: "bedrock"}}}},
		{"amazon", "", "mantle_anthropic", "us-east-1", "anthropic.messages", upstream.ModelList{How: upstream.ModelsByDialect,
			Dialect: "openai.models", Endpoint: "mantle", BaseURL: "https://bedrock-mantle.us-east-1.api.aws/v1", Region: "us-east-1"}},
		{"deepseek", "", "api", "", "openai.chat_completions", upstream.ModelList{How: upstream.ModelsByDialect,
			Dialect: "openai.models", Endpoint: "api", BaseURL: "https://api.deepseek.com"}},
		{"anthropic", "", "", "", "anthropic.messages", upstream.ModelList{How: upstream.ModelsByDialect,
			Dialect: "anthropic.models", Endpoint: "api", BaseURL: "https://api.anthropic.com"}},
		{"zhipu", "cn", "standard", "", "openai.chat_completions", upstream.ModelList{}},
	} {
		u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: tc.provider, Site: tc.site, Endpoint: tc.endpoint,
			Region: tc.region, Dialects: []string{tc.dialect}})
		if err != nil {
			t.Errorf("%s: %v", tc.provider, err)
			continue
		}
		got := u.Dialects[0].Models
		if got.How != tc.want.How || got.Dialect != tc.want.Dialect || got.Endpoint != tc.want.Endpoint ||
			got.BaseURL != tc.want.BaseURL || got.URL != tc.want.URL || got.Region != tc.want.Region ||
			(tc.want.Auth != nil && !reflect.DeepEqual(got.Auth, tc.want.Auth)) || (got.How >= upstream.ModelsByURL && got.Source == nil) {
			t.Errorf("%s/%s %s: %+v, want %+v", tc.provider, tc.endpoint, tc.dialect, got, tc.want)
		}
		if got.How == upstream.ModelsByURL {
			if _, err := got.Signer(got.Auth[0], upstream.Credential{Key: "AKID", Secret: "s"}); err != nil {
				t.Error(err)
			}
		}
	}
}

// Every registry dialect but new-api's own names its publisher, a catalog provider.
func TestPublishers(t *testing.T) {
	cat := load(t)
	for name, d := range catalog.Vocabulary().Dialects {
		_, ok := cat.Provider(d.Publisher)
		if !ok && !strings.HasPrefix(name, "newapi.") {
			t.Errorf("%s: publisher %q is no provider", name, d.Publisher)
		}
	}
}

// A catalog listing says whether the provider's pages say it verifies credentials; nil where they do not.
func TestModelListVerifiesCredentials(t *testing.T) {
	cat := load(t)
	yes := true
	for _, tc := range []struct {
		provider, endpoint, region, dialect string
		want                                *bool
	}{
		{"anthropic", "api", "", "anthropic.messages", &yes},
		{"amazon", "runtime_openai", "eu-west-1", "openai.chat_completions", &yes}, // ListFoundationModels at its URL
		{"amazon", "mantle_openai", "eu-west-1", "openai.chat_completions", &yes},  // openai.models at mantle
		{"deepseek", "api", "", "openai.chat_completions", nil},
		{"openai", "api", "", "openai.chat_completions", nil},
	} {
		u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: tc.provider, Endpoint: tc.endpoint, Region: tc.region,
			Dialects: []string{tc.dialect}})
		if err != nil {
			t.Fatalf("%s: %v", tc.provider, err)
		}
		got := u.Dialects[0].Models.VerifiesCredentials
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s %s: %v, want %v", tc.provider, tc.endpoint, got, tc.want)
		}
	}
}
