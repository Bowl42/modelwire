package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
	"time"
)

// The worked examples of https://www.volcengine.com/docs/6369/67269 (checked 2026-11-18): a GET and a
// JSON POST to the billing service, their canonical requests, strings to sign and signatures.
func TestVolcengineDocExamples(t *testing.T) {
	s := Volcengine{AccessKeyID: "AKLTYWViMTVmZGYzM2E0NDI5Mzk2MDZjNjFmMjc2MjRjMzg",
		SecretAccessKey: "WkRZeE1EQmxPVGhsWWpWak5HVmtNbUUxTXpZeU9UVXlOMlE1TmpZeVlqTQ==", Region: "cn-beijing",
		Service: "billing", Now: func() time.Time { return time.Date(2025, 3, 29, 18, 9, 37, 0, time.UTC) }}
	for _, c := range []struct {
		method, url, body, canonical, sig string
	}{
		{"GET", "https://billing.volcengineapi.com/?Action=QueryBalanceAcct&Version=2022-01-01", "",
			"GET\n/\nAction=QueryBalanceAcct&Version=2022-01-01\nhost:billing.volcengineapi.com\nx-date:20250329T180937Z\n\nhost;x-date\ne3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			"1eda9e7e6b1728151a8e8791fdaf67cfbd28bd5c80d0fce2eb208746cf483105"},
		{"POST", "https://billing.volcengineapi.com/?Action=ListBill&Version=2022-01-01", `{"Limit":10,"BillPeriod":"2023-08"}`,
			"POST\n/\nAction=ListBill&Version=2022-01-01\nhost:billing.volcengineapi.com\nx-date:20250329T180937Z\n\nhost;x-date\ne8cc56e129d9759d56c936e679a345d001a4235b58bee8e935ccad97f23ed663",
			"5e8480ceea12d0000a23c054151c50dd02c1a7dec835004057d19f13d53a7658"},
	} {
		r, _ := http.NewRequest(c.method, c.url, bytes.NewReader([]byte(c.body)))
		if c.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if err := s.Sign(r); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(c.body))
		canonical, _, _ := s.sign(r, hex.EncodeToString(sum[:]), s.Now())
		if canonical != c.canonical {
			t.Errorf("%s canonical request:\n%s\nwant\n%s", c.method, canonical, c.canonical)
		}
		want := "HMAC-SHA256 Credential=AKLTYWViMTVmZGYzM2E0NDI5Mzk2MDZjNjFmMjc2MjRjMzg/20250329/cn-beijing/billing/request, SignedHeaders=host;x-date, Signature=" + c.sig
		if got := r.Header.Get("Authorization"); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", c.method, got, want)
		}
		if r.Header.Get("X-Date") != "20250329T180937Z" {
			t.Error(r.Header.Get("X-Date"))
		}
	}
}
