package auth

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The vectors in testdata/sigv4 are AWS's published Signature Version 4 test suite, as kept in
// github.com/awslabs/aws-c-auth (tests/aws-signing-test-suite/v4), Apache-2.0: the vectors whose paths
// need no escaping and whose body is not signed in a header.
func TestSigV4Vectors(t *testing.T) {
	dirs, err := filepath.Glob("testdata/sigv4/*")
	if err != nil || len(dirs) == 0 {
		t.Fatal("no vectors", err)
	}
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			var ctx struct {
				Credentials struct {
					AccessKeyID     string `json:"access_key_id"`
					SecretAccessKey string `json:"secret_access_key"`
					Token           string `json:"token"`
				} `json:"credentials"`
				Region    string    `json:"region"`
				Service   string    `json:"service"`
				Timestamp time.Time `json:"timestamp"`
			}
			if err := json.Unmarshal(read(t, dir, "context.json"), &ctx); err != nil {
				t.Fatal(err)
			}
			r, body := parseRequest(t, string(read(t, dir, "request.txt")))
			r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
			s := SigV4{AccessKeyID: ctx.Credentials.AccessKeyID, SecretAccessKey: ctx.Credentials.SecretAccessKey,
				SessionToken: ctx.Credentials.Token, Region: ctx.Region, Service: ctx.Service,
				Now: func() time.Time { return ctx.Timestamp }}
			if err := s.Sign(r); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(body)
			canonical, toSign, auth := s.sign(r, hex.EncodeToString(sum[:]), ctx.Timestamp)
			if want := string(read(t, dir, "header-canonical-request.txt")); canonical != want {
				t.Errorf("canonical request\n%s\nwant\n%s", canonical, want)
			}
			if want := string(read(t, dir, "header-string-to-sign.txt")); toSign != want {
				t.Errorf("string to sign\n%s\nwant\n%s", toSign, want)
			}
			sig := string(read(t, dir, "header-signature.txt"))
			if !strings.HasSuffix(auth, "Signature="+sig) || r.Header.Get("Authorization") != auth {
				t.Errorf("authorization %s, want signature %s", auth, sig)
			}
		})
	}
}

// AWS services other than S3 sign each path segment of the path as sent URI-encoded once more (twice,
// counting from the raw value); a Bedrock model id that is an ARN is escaped in the path sent.
func TestSigV4PathEncodedTwice(t *testing.T) {
	u, _ := url.Parse("https://bedrock-runtime.us-east-1.amazonaws.com/model/" +
		url.PathEscape("arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.example") + "/converse")
	r := &http.Request{Method: "POST", URL: u, Header: http.Header{}, Host: u.Host}
	canonical, _, _ := SigV4{AccessKeyID: "a", SecretAccessKey: "b", Region: "us-east-1", Service: "bedrock"}.sign(r, "", time.Unix(0, 0))
	path := strings.Split(canonical, "\n")[1]
	if r.URL.EscapedPath() != "/model/arn:aws:bedrock:us-east-1:123456789012:inference-profile%2Fus.example/converse" ||
		path != "/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A123456789012%3Ainference-profile%252Fus.example/converse" {
		t.Errorf("canonical path %s", path)
	}
}

func read(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// parseRequest reads a request of the test suite: a request line, Name:value header lines (a name may
// repeat), a blank line and the body.
func parseRequest(t *testing.T, s string) (*http.Request, []byte) {
	t.Helper()
	head, body, _ := strings.Cut(s, "\n\n")
	sc := bufio.NewScanner(strings.NewReader(head))
	sc.Scan()
	f := strings.Fields(sc.Text())
	r := &http.Request{Method: f[0], Header: http.Header{}}
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), ":")
		if strings.EqualFold(k, "host") {
			r.Host = v
			continue
		}
		r.Header[http.CanonicalHeaderKey(k)] = append(r.Header[http.CanonicalHeaderKey(k)], v)
	}
	u, err := url.Parse("https://" + r.Host + f[1])
	if err != nil {
		t.Fatal(err)
	}
	r.URL = u
	return r, []byte(body)
}
