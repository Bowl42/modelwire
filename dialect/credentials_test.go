package dialect_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/volcspeech/asrfile"
	"github.com/Bowl42/modelwire/dialect/volcspeech/ttssync"
)

// volcspeechAuth is the catalog's auth of a Doubao Speech endpoint (bytedance, site volcspeech).
func volcspeechAuth(t *testing.T, endpoint string) []catalog.Auth {
	t.Helper()
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := c.Provider("bytedance")
	if !ok {
		t.Fatal("no provider bytedance")
	}
	for _, s := range p.Sites {
		if s.Key != "volcspeech" {
			continue
		}
		for _, e := range s.Endpoints {
			if e.Key == endpoint {
				return s.AuthFor(e, e.Dialects[0])
			}
		}
	}
	t.Fatalf("no volcspeech endpoint %s", endpoint)
	return nil
}

// inboundAt reads a request to the API at path with the headers given and the auth WithAuth lists.
func inboundAt[Req, Resp, E any](t *testing.T, a *dialect.API[Req, Resp, E], path, body string, h http.Header, auths []catalog.Auth) *dialect.Inbound[Req] {
	t.Helper()
	r := httptest.NewRequest("POST", "https://gw.example/mount/"+path, strings.NewReader(body))
	for k, vs := range h {
		r.Header[k] = vs
	}
	in, err := a.Inbound(r, dialect.WithAuth(auths...))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// The former console's pair (an app id header and X-Api-Access-Key) is discovered and selected as the
// catalog's header_pair, whatever case the caller writes the names in; StripCredentials removes both.
func TestHeaderPairCredential(t *testing.T) {
	auths := volcspeechAuth(t, "asr")
	h := http.Header{}
	h["x-api-app-key"] = []string{"123456789"} // not canonical: a client writing the name as it likes
	h.Set("X-Api-Access-Key", "secret-token")
	h.Set("X-Api-Resource-Id", "volc.seedasr.auc")
	in := inboundAt(t, asrfile.FileRecognition, asrfile.SubmitPath, `{"audio":{"url":"https://example.com/a.mp3","format":"mp3"}}`, h, auths)
	c, ok := in.Credential()
	if !ok || c.Kind != "header_pair" || c.Name != "X-Api-App-Key" || c.Value != "123456789" ||
		c.SecondName != "X-Api-Access-Key" || c.SecondValue != "secret-token" {
		t.Fatalf("%+v %v (all: %+v)", c, ok, in.Credentials())
	}
	out := h.Clone()
	in.StripCredentials(out)
	if len(out) != 1 || out.Get("X-Api-Resource-Id") == "" { // the lower-case entry is gone too
		t.Errorf("stripped: %v", out)
	}
}

// A pair with one half missing, or an empty half, is no credential to select, and both names are still
// stripped (a forwarded header set never keeps the access key).
func TestHeaderPairPartial(t *testing.T) {
	auths := volcspeechAuth(t, "tts")
	for name, h := range map[string]http.Header{
		"access key only": {"X-Api-Access-Key": {"secret-token"}},
		"app id only":     {"X-Api-App-Id": {"123456789"}},
		"empty app id":    {"X-Api-App-Id": {"  "}, "X-Api-Access-Key": {"secret-token"}},
	} {
		in := inboundAt(t, asrfile.FileRecognition, asrfile.SubmitPath, `{}`, h, auths)
		if c, ok := in.Credential(); ok && c.Kind == "header_pair" {
			t.Errorf("%s: selected %+v", name, c)
		}
		out := h.Clone()
		in.StripCredentials(out)
		if len(out) != 0 {
			t.Errorf("%s: left %v", name, out)
		}
	}
}

// An Authorization scheme configured with a separator (Doubao's V1 synthesis: Bearer;<token>) reads as
// that scheme and its key, and is selected as the catalog's header auth; without the separator the
// whitespace rule holds.
func TestHeaderSeparatorCredential(t *testing.T) {
	auths := volcspeechAuth(t, "tts_v1")
	h := http.Header{"Authorization": {"Bearer;secret-token"}}
	in := inboundAt(t, ttssync.TTSSync, ttssync.Path, `{}`, h, auths)
	c, ok := in.Credential()
	if !ok || c.Kind != "header" || c.Name != "Authorization" || c.Scheme != "Bearer" || c.Value != "secret-token" {
		t.Fatalf("%+v %v (all: %+v)", c, ok, in.Credentials())
	}
	// a custom header with a scheme and a separator
	custom := []catalog.Auth{{Kind: "header", Name: "x-app-token", Scheme: "Token", Separator: ":"}}
	in = inboundAt(t, ttssync.TTSSync, ttssync.Path, `{}`, http.Header{"X-App-Token": {"Token:abc"}}, custom)
	if c, ok := in.Credential(); !ok || c.Scheme != "Token" || c.Value != "abc" {
		t.Errorf("custom header: %+v %v", c, ok)
	}
	// a well-known key header (X-Api-Key, X-Goog-Api-Key) with a scheme and a separator configured
	keyed := []catalog.Auth{{Kind: "header", Name: "X-Api-Key", Scheme: "Token", Separator: ":"}}
	in = inboundAt(t, ttssync.TTSSync, ttssync.Path, `{}`, http.Header{"X-Api-Key": {"Token:abc"}}, keyed)
	if c, ok := in.Credential(); !ok || c.Name != "X-Api-Key" || c.Scheme != "Token" || c.Value != "abc" {
		t.Errorf("key header: %+v %v (all: %+v)", c, ok, in.Credentials())
	}
	// no separator configured: the scheme ends at whitespace, as before
	plain := []catalog.Auth{{Kind: "header", Name: "Authorization", Scheme: "Key"}}
	in = inboundAt(t, ttssync.TTSSync, ttssync.Path, `{}`, http.Header{"Authorization": {"Key  abc"}}, plain)
	if c, ok := in.Credential(); !ok || c.Scheme != "Key" || c.Value != "abc" {
		t.Errorf("whitespace scheme: %+v %v", c, ok)
	}
}
