package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// JWTHS256 sends Authorization: Bearer <token>, a JSON Web Token (RFC 7519) made afresh for each request
// and signed with HMAC-SHA256 by the secret key: header {"alg":"HS256","typ":"JWT"}, payload {"iss": the
// access key, "exp", "nbf"} (Kling's access key / secret key authentication).
type JWTHS256 struct {
	AccessKey string
	SecretKey string
	// TTL is how long a token is valid from now (exp); zero: 30 minutes, as Kling's example sets it.
	TTL time.Duration
	// Skew is how long before now a token becomes valid (nbf); zero: 5 seconds, as Kling's example sets it.
	Skew time.Duration
	// Now is the clock; nil: time.Now.
	Now func() time.Time
}

func (a JWTHS256) Sign(r *http.Request) error {
	if a.AccessKey == "" || a.SecretKey == "" {
		return fmt.Errorf("auth: jwt: no access key or secret key")
	}
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	r.Header.Set("Authorization", "Bearer "+a.Token(now()))
	return nil
}

// Token is the token Sign sends at time t.
func (a JWTHS256) Token(t time.Time) string {
	ttl, skew := a.TTL, a.Skew
	if ttl == 0 {
		ttl = 30 * time.Minute
	}
	if skew == 0 {
		skew = 5 * time.Second
	}
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, _ := json.Marshal(struct {
		Iss string `json:"iss"`
		Exp int64  `json:"exp"`
		Nbf int64  `json:"nbf"`
	}{a.AccessKey, t.Add(ttl).Unix(), t.Add(-skew).Unix()})
	signing := header + "." + enc.EncodeToString(payload)
	h := hmac.New(sha256.New, []byte(a.SecretKey))
	h.Write([]byte(signing))
	return signing + "." + enc.EncodeToString(h.Sum(nil))
}
