package auth_test

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/auth"
)

// Each signer changes only the request it is given; the caller sends it with its own client. A
// signature over the body reads it through GetBody, as NewRequest sets it.
func ExampleSigner() {
	signers := []auth.Signer{
		auth.Bearer("sk-example"),
		auth.Header{Name: "x-api-key", Key: "sk-ant-example"},
		auth.GoogleAPIKey("AIza-example"),
	}
	for _, s := range signers {
		r, _ := http.NewRequest("POST", "https://api.example.com/v1/messages", strings.NewReader("{}"))
		if err := s.Sign(r); err != nil {
			panic(err)
		}
		fmt.Println(r.Header)
	}
	// Output:
	// map[Authorization:[Bearer sk-example]]
	// map[X-Api-Key:[sk-ant-example]]
	// map[X-Goog-Api-Key:[AIza-example]]
}

// AWS Signature Version 4, for Bedrock: the body is read through GetBody and hashed.
func ExampleSigV4() {
	r, _ := http.NewRequest("POST", "https://bedrock-runtime.us-east-1.amazonaws.com/model/m/converse",
		strings.NewReader(`{"messages":[]}`))
	s := auth.SigV4{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		Region: "us-east-1", Service: "bedrock",
		Now: func() time.Time { return time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC) }}
	if err := s.Sign(r); err != nil {
		panic(err)
	}
	fmt.Println(r.Header.Get("X-Amz-Date"))
	fmt.Println(r.Header.Get("Authorization")[:79])
	// Output:
	// 20261119T120000Z
	// AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261119/us-east-1/bedrock/aws4_request
}
