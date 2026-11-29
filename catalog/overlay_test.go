package catalog

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// A small catalog for overlays. Its facts are made up; only the overlay's semantics are under test.
var overlayBase = fstest.MapFS{
	"pub/provider.json": {Data: []byte(`{"key": "pub", "display_name": "Pub", "url": "https://pub.example",
  "families": [{"key": "m", "display_name": "M"}],
  "sites": [{"key": "main", "endpoints": [{"key": "std", "base_url": "https://api.pub.example",
    "dialects": ["openai.chat_completions", "openai.videos"], "id_mapping": [{"pattern": "deploy-*", "model": "m-video"}]}],
    "auth": [{"kind": "bearer"}]}]}`)},
	"pub/models/m-chat.json": {Data: []byte(`{"id": "m-chat", "family": "m", "display_name": "M Chat",
  "aliases": ["m-chat-latest"], "legacy_ids": [{"id": "m-old"}], "dialects": ["openai.chat_completions"], "sites": [{"site": "main", "regions": ["r1"]}],
  "modalities": {"input": ["text", "image"]}, "thinking": {"levels": [{"name": "low"}, {"name": "high"}]},
  "request_fields": {"temperature": true}}`)},
	"pub/models/m-video.json": {Data: []byte(`{"id": "m-video", "family": "m", "display_name": "M Video",
  "dialects": ["openai.videos"], "parameters": [{"name": "seconds", "key": "duration", "values": ["4", "8"]}],
  "apis": [{"dialect": "openai.videos", "parameters": [{"name": "size", "values": ["1280x720", "720x1280"]}]}]}`)},
	"plat/provider.json": {Data: []byte(`{"key": "plat", "display_name": "Plat", "url": "https://plat.example",
  "sites": [{"key": "plat", "endpoints": [{"base_url": "https://plat.example/v1", "dialects": ["openai.chat_completions"]}],
    "auth": [{"kind": "bearer"}]}]}`)},
	"plat/offers/pub/pub-m-chat.json": {Data: []byte(`{"model": {"publisher": "pub", "id": "m-chat"},
  "ids": [{"id": "pub/m-chat"}], "dialects": ["openai.chat_completions"]}`)},
}

func loadHouse(t *testing.T) (base, over *Catalog) {
	t.Helper()
	base, err := Load(overlayBase)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open("testdata/overlay/house.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	o, err := LoadOverlay(f)
	if err != nil {
		t.Fatal(err)
	}
	over, err = base.WithOverlay(o)
	if err != nil {
		t.Fatal(err)
	}
	return base, over
}

// Names resolve through the catalog first, then the overlay's aliases and id mappings, each saying where
// it comes from; the catalog the overlay was layered over is unchanged.
func TestOverlayNames(t *testing.T) {
	base, c := loadHouse(t)
	for _, x := range []struct {
		name, model string
		origin      Origin
		mapped      bool
	}{
		{"m-chat", "m-chat", OriginCatalog, false},
		{"m-chat-latest", "m-chat", OriginCatalog, false},
		{"house-chat", "m-chat", OriginOverlay, false},
		{"house-video-hd", "m-video", OriginOverlay, true},
	} {
		r, ok := c.Resolve(x.name)
		if !ok || r.Model.ID != x.model || r.Origin != x.origin || (r.Mapping != nil) != x.mapped {
			t.Errorf("%s: %+v %v", x.name, r, ok)
		}
		if m, ok := c.Model(x.name); !ok || m != r.Model {
			t.Errorf("Model(%s) differs from Resolve", x.name)
		}
	}
	if r, _ := c.Resolve("house-video-hd"); r.Mapping.Pattern != "house-video-*" || r.Mapping.Origin != OriginOverlay {
		t.Errorf("mapping %+v", r.Mapping)
	}
	if _, ok := c.Resolve("nothing"); ok {
		t.Error("an unknown name resolved")
	}
	for _, n := range []string{"house-chat", "house-video-hd"} {
		if _, ok := base.Model(n); ok {
			t.Errorf("the base catalog resolves %s", n)
		}
	}
	if m, _ := base.Model("m-chat"); m.Overlay != nil {
		t.Error("the base catalog's model was marked")
	}
	if _, l, ok := c.Legacy("m-old"); !ok || l.ID != "m-old" {
		t.Error("retired ids")
	}
}

// A display name from the overlay says so; the catalog's stays the fact.
func TestOverlayDisplayName(t *testing.T) {
	_, c := loadHouse(t)
	m, _ := c.Model("m-chat")
	if n, o := m.Name(); n != "House Chat" || o != OriginOverlay || m.DisplayName != "M Chat" {
		t.Errorf("m-chat: %s %s %s", n, o, m.DisplayName)
	}
	v, _ := c.Model("m-video")
	if n, o := v.Name(); n != "M Video" || o != OriginCatalog {
		t.Errorf("m-video: %s %s", n, o)
	}
	// views keep the overlay: a dialect's, a location's and an offer's
	fv, err := m.For("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	at, err := fv.At(Location{Site: "main", Region: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	offers := c.Offers(m)
	if len(offers) != 1 || offers[0].Of != m {
		t.Fatalf("offers %v", offers)
	}
	ov, err := offers[0].Model()
	if err != nil {
		t.Fatal(err)
	}
	plat, _ := c.Provider("plat")
	if o, ok := plat.Offer("pub/m-chat"); !ok || o != offers[0] || o.Provider != plat {
		t.Error("the platform's offer is not the overlaid catalog's")
	}
	for name, x := range map[string]*Model{"For": fv, "At": at, "offer": ov} {
		if n, o := x.Name(); n != "House Chat" || o != OriginOverlay {
			t.Errorf("%s view: %s %s", name, n, o)
		}
	}
}

// Capabilities stay the overlay's: the facts are not changed, Apply layers them.
func TestOverlayCapabilities(t *testing.T) {
	_, c := loadHouse(t)
	m, _ := c.Model("m-chat")
	if reads, _ := m.Reads("image"); !reads || !m.RequestFields["temperature"] {
		t.Fatal("the overlay changed the catalog's facts")
	}
	v, err := m.Overlay.Capabilities.Apply(m)
	if err != nil {
		t.Fatal(err)
	}
	if reads, _ := v.Reads("image"); reads || v.RequestFields["temperature"] || v.Tools == nil || len(v.Tools.Server) != 1 {
		t.Errorf("applied: %+v %+v", v.Modalities, v.Tools)
	}
}

// Option menus are the overlay's, by option path, with labels.
func TestOverlayOptions(t *testing.T) {
	_, c := loadHouse(t)
	m, _ := c.Model("m-chat")
	lv, ok := m.Options("thinking.levels")
	if !ok || len(lv.Values) != 2 || lv.Values[1].Value != "high" || lv.Values[1].Label != "Deep" {
		t.Errorf("levels %+v", lv)
	}
	if tp, _ := m.Options("request_fields.temperature"); tp.Values[1].Value != 0.7 {
		t.Errorf("temperature %+v", tp)
	}
	v, _ := c.Model("m-video")
	d, ok := v.Options("parameters.duration")
	if !ok || d.Values[0].Value != 4.0 || d.Values[0].Label != "Short" {
		t.Errorf("durations %+v", d)
	}
	if _, ok := v.Options("parameters.seconds"); ok {
		t.Error("a menu under a path it was not given")
	}
	base, _ := Load(overlayBase)
	if b, _ := base.Model("m-video"); func() bool { _, ok := b.Options("parameters.duration"); return ok }() {
		t.Error("the base catalog has menus")
	}
}

// An endpoint's mappings from the overlay come first and are marked; the catalog's follow.
func TestOverlayEndpointMapping(t *testing.T) {
	base, c := loadHouse(t)
	p, _ := c.Provider("pub")
	s, _ := p.Site("main")
	e, _ := s.Endpoint("openai.chat_completions", "")
	if mp, ok := e.MapID("deploy-1"); !ok || mp.Model != "m-chat" || mp.Origin != OriginOverlay {
		t.Errorf("overlay mapping %+v", mp)
	}
	if len(e.IDMapping) != 2 || e.IDMapping[1].Origin != OriginCatalog || e.IDMapping[1].Model != "m-video" {
		t.Errorf("catalog mapping %+v", e.IDMapping)
	}
	bp, _ := base.Provider("pub")
	bs, _ := bp.Site("main")
	if be, _ := bs.Endpoint("openai.chat_completions", ""); len(be.IDMapping) != 1 {
		t.Error("the base catalog's endpoint was changed")
	}
}

// What an overlay names is checked against the catalog.
func TestOverlayErrors(t *testing.T) {
	base, err := Load(overlayBase)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ overlay, want string }{
		{`{"models": {"m-nothing": {"display_name": "X"}}}`, "no such catalog model"},
		{`{"models": {"m-chat-latest": {"display_name": "X"}}}`, "not a model id"},
		{`{"models": {"m-chat": {"aliases": ["m-video"]}}}`, "already names catalog model m-video"},
		{`{"models": {"m-chat": {"aliases": ["m-chat-latest"]}}}`, "already names catalog model m-chat"},
		{`{"models": {"m-chat": {"aliases": ["m-old"]}}}`, "retired id"},
		{`{"models": {"m-chat": {"aliases": ["h"]}, "m-video": {"aliases": ["h"]}}}`, "also names m-chat"},
		{`{"models": {"m-chat": {"capabilities": {"tools.server": false}}}}`, "capability tools.server"},
		{`{"models": {"m-chat": {"capabilities": {"nonsense": true}}}}`, "capability nonsense"},
		{`{"models": {"m-chat": {"options": [{"path": "thinking.colors", "values": [{"value": "x"}]}]}}}`, "not an option path"},
		{`{"models": {"m-video": {"options": [{"path": "parameters.fps", "values": [{"value": 24}]}]}}}`, "no parameter fps"},
		{`{"models": {"m-chat": {"options": [{"path": "thinking.levels", "values": [{"value": 1}]}]}}}`, "a word is a string"},
		{`{"models": {"m-chat": {"options": [{"path": "thinking.levels", "values": [{"value": "low"}, {"value": "low"}]}]}}}`, "listed twice"},
		{`{"models": {"m-chat": {"options": [{"path": "modes", "values": [{"value": "flex"}]}, {"path": "modes", "values": [{"value": "batch"}]}]}}}`, "two menus"},
		{`{"id_mappings": [{"pattern": "a-*", "model": "m-nothing"}]}`, "no catalog model m-nothing"},
		{`{"id_mappings": [{"pattern": "a-[", "model": "m-chat"}]}`, "pattern"},
		{`{"endpoints": [{"provider": "pub", "site": "main", "endpoint": "nope", "id_mapping": [{"pattern": "x", "model": "m-chat"}]}]}`, "no endpoint nope"},
		{`{"endpoints": [{"provider": "pub", "site": "nope", "endpoint": "std", "id_mapping": [{"pattern": "x", "model": "m-chat"}]}]}`, "no site nope"},
		{`{"endpoints": [{"provider": "nope", "site": "main", "endpoint": "std", "id_mapping": [{"pattern": "x", "model": "m-chat"}]}]}`, "no provider nope"},
	} {
		o, err := LoadOverlay(strings.NewReader(x.overlay))
		if err != nil {
			t.Fatalf("%s: %v", x.overlay, err)
		}
		if _, err := base.WithOverlay(o); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v, want %q", x.overlay, err, x.want)
		}
	}
	if _, err := LoadOverlay(strings.NewReader(`{"models": {"m-chat": {"labels": []}}}`)); err == nil {
		t.Error("an unknown member was taken")
	}
	_, c := loadHouse(t)
	if _, err := c.WithOverlay(&Overlay{}); err == nil {
		t.Error("an overlay over an overlay")
	}
}
