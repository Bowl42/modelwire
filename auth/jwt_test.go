package auth

import (
	"net/http"
	"testing"
	"time"
)

// The token is what Kling's Python example (PyJWT, headers {"alg": "HS256", "typ": "JWT"}, payload iss,
// exp = now + 1800, nbf = now - 5) makes for this access key, secret key and time.
func TestJWTHS256(t *testing.T) {
	a := JWTHS256{AccessKey: "ak-test", SecretKey: "sk-test", Now: func() time.Time { return time.Unix(1800000000, 0) }}
	r, _ := http.NewRequest("GET", "https://api-singapore.klingai.com/v1/images/generations/1", nil)
	if err := a.Sign(r); err != nil {
		t.Fatal(err)
	}
	want := "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpc3MiOiJhay10ZXN0IiwiZXhwIjoxODAwMDAxODAwLCJuYmYiOjE3OTk5OTk5OTV9.PX1Q3Fi5gWJvVbdzAptA5b_XcQQGe-izvFUr0pDqPHg"
	if got := r.Header.Get("Authorization"); got != want {
		t.Errorf("got %s", got)
	}
	if err := (JWTHS256{AccessKey: "a"}).Sign(r); err == nil {
		t.Error("no secret key accepted")
	}
}
