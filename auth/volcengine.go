package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Volcengine signs a request with Volcano Engine's HMAC-SHA256 signature in the Authorization header, as
// its OpenAPI takes it (Ark's control plane at ark.{region}.volcengineapi.com: service ark), read from
// https://www.volcengine.com/docs/6369/67269 (checked 2026-11-18). BytePlus signs its OpenAPI the same
// way. The signed headers are host and X-Date, and X-Security-Token with temporary credentials; the path
// is signed URI-encoded once, the query sorted by name, the body by its SHA-256.
type Volcengine struct {
	AccessKeyID     string
	SecretAccessKey string
	// SessionToken of temporary credentials (STS); sent as X-Security-Token and signed.
	SessionToken string
	Region       string
	Service      string
	// Now is the signing time; nil: time.Now.
	Now func() time.Time
}

func (s Volcengine) Sign(r *http.Request) error {
	if s.AccessKeyID == "" || s.SecretAccessKey == "" || s.Region == "" || s.Service == "" {
		return fmt.Errorf("auth: volcengine: access key, secret, region and service are required")
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	t := now().UTC()
	r.Header.Set("X-Date", t.Format("20060102T150405Z"))
	if s.SessionToken != "" {
		r.Header.Set("X-Security-Token", s.SessionToken)
	}
	payload, err := bodyHash(r)
	if err != nil {
		return fmt.Errorf("auth: volcengine: reading the body: %w", err)
	}
	_, _, auth := s.sign(r, payload, t)
	r.Header.Set("Authorization", auth)
	return nil
}

// sign returns the canonical request, the string to sign and the Authorization header value.
func (s Volcengine) sign(r *http.Request, payload string, t time.Time) (canonical, toSign, auth string) {
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	var hs strings.Builder
	names := []string{"host"}
	hs.WriteString("host:" + strings.TrimSpace(host) + "\n")
	for _, n := range []string{"x-date", "x-security-token"} {
		if v := r.Header.Get(n); v != "" {
			names = append(names, n)
			hs.WriteString(n + ":" + strings.TrimSpace(v) + "\n")
		}
	}
	signed := strings.Join(names, ";")
	canonical = strings.Join([]string{r.Method, volcPath(r.URL.EscapedPath()), canonicalQuery(r.URL.RawQuery),
		hs.String(), signed, payload}, "\n")
	scope := t.Format("20060102") + "/" + s.Region + "/" + s.Service + "/request"
	cr := sha256.Sum256([]byte(canonical))
	toSign = "HMAC-SHA256\n" + t.Format("20060102T150405Z") + "\n" + scope + "\n" + hex.EncodeToString(cr[:])
	key := mac([]byte(s.SecretAccessKey), t.Format("20060102"))
	for _, part := range []string{s.Region, s.Service, "request"} {
		key = mac(key, part)
	}
	auth = "HMAC-SHA256 Credential=" + s.AccessKeyID + "/" + scope + ", SignedHeaders=" + signed +
		", Signature=" + hex.EncodeToString(mac(key, toSign))
	return canonical, toSign, auth
}

// volcPath encodes each segment of the path once (RFC 3986).
func volcPath(escaped string) string {
	if escaped == "" {
		return "/"
	}
	segs := strings.Split(escaped, "/")
	for i, s := range segs {
		segs[i] = uriEncode(unescape(s))
	}
	return strings.Join(segs, "/")
}
