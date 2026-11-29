// Package dataurl converts media between neutral.Media and the URL strings JSON APIs take: an http(s)
// URL as it is, inline bytes as a base64 data: URL.
package dataurl

import (
	"encoding/base64"
	"strings"

	"github.com/Bowl42/modelwire/neutral"
)

// Of renders media as a URL: its URL, or its bytes as a data: URL; "" for media held by file id.
func Of(m neutral.Media) string {
	if m.URL != "" {
		return m.URL
	}
	if m.Data != nil {
		return "data:" + m.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(m.Data)
	}
	return ""
}

// Parse reads a URL that may be a base64 data: URL; anything else stays a URL.
func Parse(u string) neutral.Media {
	rest, ok := strings.CutPrefix(u, "data:")
	if !ok {
		return neutral.Media{URL: u}
	}
	head, payload, found := strings.Cut(rest, ",")
	mime, isB64 := strings.CutSuffix(head, ";base64")
	if !found || !isB64 {
		return neutral.Media{URL: u}
	}
	b, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return neutral.Media{URL: u}
	}
	return neutral.Media{MIMEType: mime, Data: b}
}
