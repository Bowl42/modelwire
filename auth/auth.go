// Package auth signs requests for the APIs the dialects speak: API keys in headers or the query, bearer
// tokens, AWS Signature Version 4, Volcano Engine's signature, and Kling's JSON Web Tokens. A Signer
// changes only the request it is given; sending it is the caller's.
package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Signer authenticates a request about to be sent. A scheme that signs the body reads it through
// GetBody (as http.NewRequest sets it for an in-memory body), never consuming Body.
type Signer interface {
	Sign(r *http.Request) error
}

// Header sends a key in a header of its own (Anthropic x-api-key), after Scheme and Separator where the
// API puts a scheme word before it (fal's Authorization: Key <key>; Doubao Speech's synchronous TTS
// Authorization: Bearer;<token>, Separator ";"). An empty Separator is one space.
type Header struct {
	Name      string
	Scheme    string
	Separator string
	Key       string
}

func (a Header) Sign(r *http.Request) error {
	if a.Name == "" {
		return fmt.Errorf("auth: header key: no header name")
	}
	v := a.Key
	if a.Scheme != "" {
		sep := a.Separator
		if sep == "" {
			sep = " "
		}
		v = a.Scheme + sep + a.Key
	}
	r.Header.Set(a.Name, v)
	return nil
}

// Bearer sends Authorization: Bearer <token> (OpenAI and compatible APIs, Amazon Bedrock API keys).
type Bearer string

func (a Bearer) Sign(r *http.Request) error {
	r.Header.Set("Authorization", "Bearer "+string(a))
	return nil
}

// GoogleAPIKey sends a Gemini API key in x-goog-api-key.
type GoogleAPIKey string

func (a GoogleAPIKey) Sign(r *http.Request) error {
	r.Header.Set("X-Goog-Api-Key", string(a))
	return nil
}

// bodyHash is the hex SHA-256 of a request's body, read through GetBody (or Body, which is then replaced
// by a copy that GetBody serves).
func bodyHash(r *http.Request) (string, error) {
	h := sha256.New()
	switch {
	case r.GetBody != nil:
		rc, err := r.GetBody()
		if err != nil {
			return "", err
		}
		_, err = io.Copy(h, rc)
		rc.Close()
		if err != nil {
			return "", err
		}
	case r.Body != nil && r.Body != http.NoBody:
		b, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			return "", err
		}
		h.Write(b)
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SigV4 signs a request with AWS Signature Version 4 in the Authorization header, as the AWS APIs
// take it (Amazon Bedrock: service bedrock).
type SigV4 struct {
	AccessKeyID     string
	SecretAccessKey string
	// SessionToken of temporary credentials; sent as X-Amz-Security-Token and signed.
	SessionToken string
	Region       string
	Service      string
	// Now is the signing time; nil: time.Now.
	Now func() time.Time
}

// unsigned are headers left out of the signature: set or changed on the way (by the transport or a
// proxy) after signing.
var unsigned = map[string]bool{"authorization": true, "user-agent": true, "expect": true, "x-amzn-trace-id": true}

func (s SigV4) Sign(r *http.Request) error {
	if s.AccessKeyID == "" || s.SecretAccessKey == "" || s.Region == "" || s.Service == "" {
		return fmt.Errorf("auth: sigv4: access key, secret, region and service are required")
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	t := now().UTC()
	r.Header.Set("X-Amz-Date", t.Format("20060102T150405Z"))
	if s.SessionToken != "" {
		r.Header.Set("X-Amz-Security-Token", s.SessionToken)
	}
	payload := r.Header.Get("X-Amz-Content-Sha256")
	if payload == "" {
		var err error
		if payload, err = bodyHash(r); err != nil {
			return fmt.Errorf("auth: sigv4: reading the body: %w", err)
		}
	}
	_, _, auth := s.sign(r, payload, t)
	r.Header.Set("Authorization", auth)
	return nil
}

// sign returns the canonical request, the string to sign and the Authorization header value; payload is
// the body's hash, or what x-amz-content-sha256 names in its place.
func (s SigV4) sign(r *http.Request, payload string, t time.Time) (canonical, toSign, auth string) {
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	values := map[string][]string{"host": {host}}
	for k, vs := range r.Header {
		name := strings.ToLower(k)
		if unsigned[name] || name == "host" {
			continue
		}
		values[name] = append(values[name], vs...)
	}
	names := make([]string, 0, len(values))
	for k := range values {
		names = append(names, k)
	}
	sort.Strings(names)
	var hs strings.Builder
	for _, n := range names {
		vs := make([]string, len(values[n]))
		for i, v := range values[n] {
			vs[i] = strings.Join(strings.Fields(v), " ")
		}
		hs.WriteString(n + ":" + strings.Join(vs, ",") + "\n")
	}
	signed := strings.Join(names, ";")
	canonical = strings.Join([]string{r.Method, canonicalPath(r.URL.EscapedPath()), canonicalQuery(r.URL.RawQuery),
		hs.String(), signed, payload}, "\n")

	scope := s.scope(t)
	cr := sha256.Sum256([]byte(canonical))
	toSign = "AWS4-HMAC-SHA256\n" + t.Format("20060102T150405Z") + "\n" + scope + "\n" + hex.EncodeToString(cr[:])
	auth = "AWS4-HMAC-SHA256 Credential=" + s.AccessKeyID + "/" + scope + ", SignedHeaders=" + signed +
		", Signature=" + hex.EncodeToString(mac(s.key(t), toSign))
	return canonical, toSign, auth
}

// scope is the credential scope of a signing time.
func (s SigV4) scope(t time.Time) string {
	return t.Format("20060102") + "/" + s.Region + "/" + s.Service + "/aws4_request"
}

// key is the signing key of a signing time's date.
func (s SigV4) key(t time.Time) []byte {
	key := mac([]byte("AWS4"+s.SecretAccessKey), t.Format("20060102"))
	for _, part := range []string{s.Region, s.Service, "aws4_request"} {
		key = mac(key, part)
	}
	return key
}

// Query sends a key as a query parameter (a site whose auth is kind query).
type Query struct {
	Name string
	Key  string
}

func (a Query) Sign(r *http.Request) error {
	if a.Name == "" {
		return fmt.Errorf("auth: query key: no parameter name")
	}
	q := r.URL.Query()
	q.Set(a.Name, a.Key)
	r.URL.RawQuery = q.Encode()
	return nil
}

func mac(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// canonicalPath encodes each segment of the path as sent (already escaped) once more: AWS services
// other than S3 sign the path URI-encoded twice, so an escaped ARN in a Bedrock model path
// (arn%3Aaws...) is signed as arn%253Aaws....
func canonicalPath(escaped string) string {
	if escaped == "" {
		return "/"
	}
	segs := strings.Split(escaped, "/")
	for i, s := range segs {
		segs[i] = uriEncode(s)
	}
	return strings.Join(segs, "/")
}

// canonicalQuery sorts the query's parameters by name, then value, each URI-encoded.
func canonicalQuery(raw string) string {
	if raw == "" {
		return ""
	}
	var pairs [][2]string
	for _, kv := range strings.Split(raw, "&") {
		if kv == "" {
			continue
		}
		k, v, _ := strings.Cut(kv, "=")
		pairs = append(pairs, [2]string{uriEncode(unescape(k)), uriEncode(unescape(v))})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p[0] + "=" + p[1]
	}
	return strings.Join(out, "&")
}

// unescape decodes %XX escapes (a '+' stays a '+': AWS signs it as %2B).
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
				b.WriteByte(v[0])
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// uriEncode percent-encodes every byte but the unreserved characters A-Z a-z 0-9 - . _ ~, in upper-case
// hex, as SigV4 requires.
func uriEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
