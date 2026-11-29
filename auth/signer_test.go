package auth

import (
	"bytes"
	"io"
	"net/http"
	"testing"
	"time"
)

var _ = []Signer{Bearer(""), Header{}, GoogleAPIKey(""), Query{}, SigV4{}, Volcengine{}, JWTHS256{}}

// A signature reads the body through GetBody and leaves Body unread, so the request still sends it; a
// request without GetBody gets one.
func TestSignReadsTheBodyThroughGetBody(t *testing.T) {
	body := []byte(`{"messages":[]}`)
	s := SigV4{AccessKeyID: "a", SecretAccessKey: "b", Region: "us-east-1", Service: "bedrock",
		Now: func() time.Time { return time.Unix(0, 0) }}
	r, _ := http.NewRequest("POST", "https://bedrock-runtime.us-east-1.amazonaws.com/model/m/converse", bytes.NewReader(body))
	if err := s.Sign(r); err != nil {
		t.Fatal(err)
	}
	signed := r.Header.Get("Authorization")
	if got, _ := io.ReadAll(r.Body); !bytes.Equal(got, body) {
		t.Fatalf("the body was consumed: %q", got)
	}
	r2, _ := http.NewRequest("POST", r.URL.String(), io.NopCloser(bytes.NewReader(body)))
	r2.GetBody = nil
	if err := s.Sign(r2); err != nil {
		t.Fatal(err)
	}
	if r2.Header.Get("Authorization") != signed || r2.GetBody == nil {
		t.Fatalf("%s\n%s", r2.Header.Get("Authorization"), signed)
	}
	if got, _ := io.ReadAll(r2.Body); !bytes.Equal(got, body) {
		t.Fatalf("the body was lost: %q", got)
	}
}
