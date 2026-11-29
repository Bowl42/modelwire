package asyncbatchembed

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"

	"github.com/Bowl42/modelwire/dialect/google/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/google/internal/gcpwire"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// results gathers the answers of a batch's requests, one per request in order: request i's vector is
// input i, a failed request an InputFailure; the usage is their sum, each request's in Parts.
type results struct {
	resp   neutral.EmbeddingResponse
	usages []*neutral.Usage
}

// add reads one request's answer: an EmbedContentResponse ({embedding, usageMetadata}), a wrapper
// ({response | error, metadata | key}: an inlined response, or a file line carrying its request's key),
// or a google.rpc.Status ({code, message, details}) for a failed request.
func (a *results) add(i int, raw []byte, limits wire.BodyLimits) error {
	o, err := gc.Parse(raw, fmt.Sprintf("%s result %d", Name, i))
	if err != nil {
		return err
	}
	var extra map[string]json.RawMessage
	switch {
	case o.Has("embedding"):
		return a.response(i, raw, nil, limits)
	case o.Has("response") || o.Has("error") && (o.Has("key") || o.Has("metadata")):
		resp, hasResp := o.Take("response")
		errRaw, hasErr := o.Take("error")
		extra = o.Rest()
		switch {
		case hasResp && hasErr:
			return fmt.Errorf("%s result %d has both a response and an error", Name, i)
		case hasResp:
			return a.response(i, resp, extra, limits)
		case hasErr:
			return a.failure(i, errRaw, extra)
		}
		return fmt.Errorf("%s result %d has neither a response nor an error", Name, i)
	case o.Has("error"):
		errRaw, _ := o.Take("error")
		return a.failure(i, errRaw, o.Rest())
	case o.Has("code") || o.Has("message"):
		return a.failure(i, raw, nil)
	}
	return fmt.Errorf("%s result %d is neither an EmbedContentResponse nor a status (the line shape is not documented beyond these)", Name, i)
}

func (a *results) response(i int, raw []byte, extra map[string]json.RawMessage, limits wire.BodyLimits) error {
	r, err := embedwire.ReadAll(embedwire.NewBodyReader(bytes.NewReader(raw), Name, wire.BodyLimits{Record: limits.Record, Rest: limits.Rest}))
	if err != nil {
		return fmt.Errorf("result %d: %w", i, err)
	}
	for _, v := range r.Vectors {
		v.Input = i
		for k, x := range extra {
			v.Extra.Set(Name, k, x)
		}
		for k, x := range r.Extra.Of(Name) {
			if k[0] != '@' {
				v.Extra.Set(Name, k, x)
			}
		}
		a.resp.Vectors = append(a.resp.Vectors, v)
	}
	a.usages = append(a.usages, r.Usage)
	return nil
}

func (a *results) failure(i int, raw []byte, extra map[string]json.RawMessage) error {
	e, err := gcpwire.DecodeStatus(Name, raw)
	if err != nil {
		return fmt.Errorf("result %d: %w", i, err)
	}
	for k, x := range extra {
		e.Extra.Set(Name, k, x)
	}
	a.resp.Failures = append(a.resp.Failures, neutral.InputFailure{Input: i, Error: e})
	a.usages = append(a.usages, nil)
	return nil
}

func (a *results) done() *neutral.EmbeddingResponse {
	r := a.resp
	r.Packing, r.Origin = neutral.PackJSON, Name
	if r.Vectors == nil {
		r.Vectors = []neutral.Vector{}
	}
	switch len(a.usages) {
	case 0:
	case 1:
		r.Usage = a.usages[0]
	default:
		any := false
		for _, u := range a.usages {
			any = any || u != nil
		}
		if any {
			sum := neutral.Sum(a.usages[0], a.usages[1])
			for _, u := range a.usages[2:] {
				sum = neutral.Sum(sum, u)
			}
			r.Usage = sum
			r.Parts = a.usages
		}
	}
	return &r
}

// ReadResultFile reads a batch's responses file (Output.FileID, downloaded from ResultPath): JSON
// Lines, line i the answer to request i (gzip-decompressed where h's Content-Encoding says gzip). limits
// bound one line's vector (Record) and the rest of each line (Rest).
func (codec) ReadResultFile(r io.Reader, h http.Header, limits wire.BodyLimits) (*neutral.EmbeddingResponse, error) {
	if strings.EqualFold(strings.TrimSpace(h.Get("Content-Encoding")), "gzip") {
		z, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("%s result file: %w", Name, err)
		}
		defer z.Close()
		r = z
	}
	max := limits.Record
	if max <= 0 {
		max = wire.DefaultMaxEvent
	}
	lineMax := max
	if limits.Rest > 0 {
		lineMax += int(limits.Rest)
	} else {
		lineMax *= 2
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), lineMax)
	var a results
	i := 0
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := a.add(i, line, limits); err != nil {
			return nil, err
		}
		i++
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, fmt.Errorf("%s result file: line %d: %w", Name, i, wire.ErrEventTooLarge)
		}
		return nil, fmt.Errorf("%s result file: %w", Name, err)
	}
	return a.done(), nil
}

// InlinedResponses reads a finished batch's inline responses (kept in Extra, from the operation's
// response or the batch's output) as one embedding answer: response i the answer to request i, an
// error an InputFailure; nil where the batch has none.
func InlinedResponses(b *neutral.Batch) (*neutral.EmbeddingResponse, error) {
	ex := b.Extra.Of(Name)
	var list []byte
	for _, src := range [...]struct {
		key  string
		path []string
	}{
		{"response", []string{"output", "inlinedResponses", "inlinedResponses"}},
		{"response", []string{"inlinedResponses", "inlinedResponses"}},
	} {
		if raw, ok := ex[src.key]; ok {
			if v, ok := jsonscan.Path(raw, src.path...); ok {
				list = v
				break
			}
		}
	}
	if list == nil {
		if raw, ok := ex["metadata"]; ok {
			if v, ok := jsonscan.Path(raw, "output", "inlinedResponses", "inlinedResponses"); ok {
				list = v
			}
		}
	}
	if list == nil {
		return nil, nil
	}
	t := bytes.TrimSpace(list)
	var a results
	var aerr error
	i := 0
	if _, err := jsonscan.Elements(t, 0, func(s, e int) bool {
		if aerr = a.add(i, t[s:e], wire.BodyLimits{}); aerr != nil {
			return false
		}
		i++
		return true
	}); err != nil {
		return nil, fmt.Errorf("%s inlinedResponses: %w", Name, err)
	}
	if aerr != nil {
		return nil, aerr
	}
	return a.done(), nil
}
