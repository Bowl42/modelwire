package auth

import (
	"fmt"
	"net/http"
)

// HeaderPair sends two credentials in two headers of their own: the catalog's auth kind header_pair
// (name, second_name). Doubao Speech's former console (openspeech.bytedance.com) sends the app's id and
// its access token: X-Api-App-Id (speech synthesis) or X-Api-App-Key (recognition), and X-Api-Access-Key
// (https://www.volcengine.com/docs/6561/1598757, https://www.volcengine.com/docs/6561/1354868,
// https://www.volcengine.com/docs/6561/1631584, read 2026-11-20). A header that chooses the model
// (Doubao's X-Api-Resource-Id) is no credential: the dialect's codec writes it from the request's model.
type HeaderPair struct {
	Name, Key             string
	SecondName, SecondKey string
}

func (a HeaderPair) Sign(r *http.Request) error {
	if a.Name == "" || a.Key == "" || a.SecondName == "" || a.SecondKey == "" {
		return fmt.Errorf("auth: header pair: both header names and both keys are required")
	}
	r.Header.Set(a.Name, a.Key)
	r.Header.Set(a.SecondName, a.SecondKey)
	return nil
}
