package zpwire

import (
	"encoding/base64"
	"strings"

	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/neutral"
)

// ParseFile reads a media field that takes a URL, a data: URL or bare base64; bare reports the last.
func ParseFile(s string) (m neutral.Media, bare bool) {
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "data:") {
		return dataurl.Parse(s), false
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && s != "" {
		return neutral.Media{Data: b}, true
	}
	return neutral.Media{URL: s}, false
}

// File renders media for such a field: its URL, or its bytes as bare base64 when bare, else as a data:
// URL.
func File(m neutral.Media, bare bool) string {
	if m.URL == "" && m.Data != nil && (bare || m.MIMEType == "") {
		return base64.StdEncoding.EncodeToString(m.Data)
	}
	return dataurl.Of(m)
}
