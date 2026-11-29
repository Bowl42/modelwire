package auth

import (
	"net/http/httptest"
	"testing"
)

var _ Signer = HeaderPair{}

// Doubao Speech's former console: the app id under the header the API names, the access token beside it;
// a separator other than a space after a scheme (Authorization: Bearer;<token>).
func TestHeaderPairAndSeparator(t *testing.T) {
	for _, app := range []string{"X-Api-App-Id", "X-Api-App-Key"} {
		r := httptest.NewRequest("POST", "https://openspeech.bytedance.com/api/v3/tts/unidirectional", nil)
		if err := (HeaderPair{Name: app, Key: "123456789", SecondName: "X-Api-Access-Key", SecondKey: "your-access-key"}).Sign(r); err != nil {
			t.Fatal(err)
		}
		if r.Header.Get(app) != "123456789" || r.Header.Get("X-Api-Access-Key") != "your-access-key" {
			t.Errorf("%s: %v", app, r.Header)
		}
	}
	for _, s := range []HeaderPair{{Key: "1", SecondName: "b", SecondKey: "k"}, {Name: "a", Key: "1", SecondName: "b"}} {
		if err := s.Sign(httptest.NewRequest("POST", "/", nil)); err == nil {
			t.Errorf("%+v signed", s)
		}
	}
	r := httptest.NewRequest("POST", "/", nil)
	if err := (Header{Name: "Authorization", Scheme: "Bearer", Separator: ";", Key: "tok"}).Sign(r); err != nil || r.Header.Get("Authorization") != "Bearer;tok" {
		t.Errorf("%q %v", r.Header.Get("Authorization"), err)
	}
	r = httptest.NewRequest("POST", "/", nil)
	if err := (Header{Name: "Authorization", Scheme: "Key", Key: "k"}).Sign(r); err != nil || r.Header.Get("Authorization") != "Key k" {
		t.Errorf("%q %v", r.Header.Get("Authorization"), err)
	}
}
