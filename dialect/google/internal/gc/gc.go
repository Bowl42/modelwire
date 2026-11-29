// Package gc holds the wire pieces the codecs of the Gemini API share: those of the generateContent
// methods (google.generate_content and its speech view google.speech: the stream's two framings,
// server-sent events with alt=sse or one JSON array; the audio output format table; usageMetadata with its
// modality token counts) and those of the Gemini API at large (the error body; the request path of a
// model method; the API's JSON read strictly, a member named twice in either spelling being an error, and
// written as body segments with media as lazy base64), which google.embed_content and
// google.async_batch_embed_content use too.
package gc

import "strings"

// ParsePath reads the model and the method from a request path of a model method
// (v1beta/models/{model}:{method}, with or without the version, the host or a query); a model naming its
// own collection (tunedModels/x) keeps it. Both are empty for a path with no method.
func ParsePath(p string) (model, method string) {
	if i := strings.Index(p, "://"); i >= 0 {
		p = p[i+3:]
		if j := strings.Index(p, "/"); j >= 0 {
			p = p[j:]
		}
	}
	p = strings.TrimPrefix(p, "/")
	if i := strings.Index(p, "?"); i >= 0 {
		p = p[:i]
	}
	i := strings.LastIndex(p, ":")
	if i < 0 {
		return "", ""
	}
	res, method := p[:i], p[i+1:]
	if strings.HasPrefix(res, "v1") {
		if j := strings.Index(res, "/"); j >= 0 {
			res = res[j+1:]
		}
	}
	return strings.TrimPrefix(res, "models/"), method
}

// Query is the value of a query parameter of a request path ("" when absent).
func Query(p, name string) string {
	_, q, ok := strings.Cut(p, "?")
	if !ok {
		return ""
	}
	for q != "" {
		var kv string
		kv, q, _ = strings.Cut(q, "&")
		if k, v, _ := strings.Cut(kv, "="); k == name {
			return v
		}
	}
	return ""
}
