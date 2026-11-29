package mmwire

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"
)

// EncodeQuery is a GET of path with one query parameter, the way MiniMax's v1 task queries take the id
// (v1/query/video_generation?task_id=...).
func EncodeQuery(path, param, id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: path + "?" + url.Values{param: {id}}.Encode()}
}

// DecodeQuery reads the id of such a GET; ok is false for another request.
func DecodeQuery(w *wire.Inbound, path, param string) (string, bool) {
	p, q, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != path || w.Method != http.MethodGet {
		return "", false
	}
	v, err := url.ParseQuery(q)
	if err != nil || v.Get(param) == "" {
		return "", false
	}
	return v.Get(param), true
}
