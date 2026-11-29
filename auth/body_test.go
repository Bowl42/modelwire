package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/body"
)

// TestSignBodyWithBase64Segment: SigV4 and Volcengine sign a body whose middle is a lazy base64 segment
// through GetBody; the server receives exactly the bytes whose hash was signed (the payload hash in the
// canonical request equals the SHA-256 of the received bytes), and Body was left to send them.
func TestSignBodyWithBase64Segment(t *testing.T) {
	src := make([]byte, 100_003)
	for i := range src {
		src[i] = byte(i * 7)
	}
	b := body.New(body.Raw([]byte(`{"audio":"`)), body.Base64(src), body.Raw([]byte(`"}`)))
	want := `{"audio":"` + base64.StdEncoding.EncodeToString(src) + `"}`
	now := func() time.Time { return time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC) }
	for name, sign := range map[string]func(*http.Request) (string, error){
		"sigv4": func(r *http.Request) (string, error) {
			s := SigV4{AccessKeyID: "a", SecretAccessKey: "b", Region: "us-east-1", Service: "bedrock", Now: now}
			if err := s.Sign(r); err != nil {
				return "", err
			}
			canonical, _, _ := s.sign(r, payloadOf(t, r), now())
			return canonical, nil
		},
		"volcengine": func(r *http.Request) (string, error) {
			s := Volcengine{AccessKeyID: "a", SecretAccessKey: "b", Region: "cn-beijing", Service: "ark", Now: now}
			if err := s.Sign(r); err != nil {
				return "", err
			}
			canonical, _, _ := s.sign(r, payloadOf(t, r), now())
			return canonical, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			var got []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, _ = io.ReadAll(r.Body)
			}))
			defer srv.Close()
			r, _ := http.NewRequest("POST", srv.URL+"/v1/x", nil)
			b.SetBody(r)
			canonical, err := sign(r)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			sum := sha256.Sum256(got)
			if string(got) != want || !bytes.HasSuffix([]byte(canonical), []byte("\n"+hex.EncodeToString(sum[:]))) {
				t.Fatalf("received %d bytes (want %d); the canonical request ends %q", len(got), len(want), canonical[len(canonical)-70:])
			}
		})
	}
}

// payloadOf is the payload hash a signer computes for r, read through GetBody as it reads it.
func payloadOf(t *testing.T, r *http.Request) string {
	h, err := bodyHash(r)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
