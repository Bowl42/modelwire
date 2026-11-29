package novaembed

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/embedwire"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// ReadResultFile reads a file the segmented job wrote under its output location (the schema's
// "Asynchronous Output"): an embedding-<modality>.jsonl file, one line per segment, or the job's
// segmented-embedding-result.json, which links them. A line of status SUCCESS (or none) is a record: its
// vector, Span from segmentMetadata (character positions for text, seconds for audio and video, as
// written), Truncated where truncatedCharLength is given, segmentIndex and truncatedCharLength kept in
// its Extra; a line of status FAILURE is an InputFailure of input 0 with failureReason and message. The
// result file's members are kept in the answer's Extra (sourceFileUri, embeddingDimension,
// embeddingResults), each of its embeddingResults of status FAILURE an InputFailure too. The records have
// no Modality: a .jsonl file's name says it, its lines do not. A file sent with Content-Encoding gzip is
// read decompressed.
func (codec) ReadResultFile(r io.Reader, h http.Header, limits wire.BodyLimits) (*neutral.EmbeddingResponse, error) {
	if strings.EqualFold(h.Get("Content-Encoding"), "gzip") {
		z, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("%s result file: %w", Name, err)
		}
		defer z.Close()
		r = z
	}
	s := wire.NewJSONReader(r, Name)
	resp := &neutral.EmbeddingResponse{Vectors: []neutral.Vector{}, Packing: neutral.PackJSON, Origin: Name}
	var kept int64
	keep := func(n int) error {
		if kept += int64(n); limits.Rest > 0 && kept > limits.Rest {
			return fmt.Errorf("%s result file: %w: over %d bytes", Name, wire.ErrBodyTooLarge, limits.Rest)
		}
		return nil
	}
	var floats []float32
	for {
		if _, err := s.Peek(); err != nil {
			if errors.Is(err, wire.ErrTruncated) {
				break // the end, between objects
			}
			return nil, err
		}
		if err := s.Expect('{'); err != nil {
			return nil, err
		}
		var line resultLine
		first := true
		for {
			more, err := s.More('}', &first)
			if err != nil {
				return nil, err
			}
			if !more {
				break
			}
			key, err := s.Key()
			if err != nil {
				return nil, err
			}
			name := string(key)
			if line.has(name) {
				return nil, fmt.Errorf("%s result file: %s twice in an object", Name, name)
			}
			if name == memberEmbedding {
				if floats, err = s.Floats(floats[:0], limits.Record); err != nil {
					return nil, err
				}
				line.vector = append(make([]float32, 0, len(floats)), floats...)
				line.names = append(line.names, name)
				continue
			}
			raw, err := s.Raw(nil, limits.Rest)
			if err != nil {
				return nil, err
			}
			if err := keep(len(raw)); err != nil {
				return nil, err
			}
			if !json.Valid(raw) {
				return nil, fmt.Errorf("%s result file: %s is not JSON", Name, name)
			}
			line.names = append(line.names, name)
			line.raws = append(line.raws, raw)
		}
		if err := line.into(resp); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

// resultLine is one object of a result file: its members as written, the vector decoded.
type resultLine struct {
	names  []string
	raws   [][]byte // the members but embedding, in order
	vector []float32
}

func (l *resultLine) has(name string) bool {
	for _, n := range l.names {
		if n == name {
			return true
		}
	}
	return false
}

func (l *resultLine) get(name string) []byte {
	k := 0
	for _, n := range l.names {
		if n == memberEmbedding {
			continue
		}
		if n == name {
			return l.raws[k]
		}
		k++
	}
	return nil
}

func str(raw []byte) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// into adds the object to the answer: a segment's record or failure, or the job's result file.
func (l *resultLine) into(resp *neutral.EmbeddingResponse) error {
	if results := l.get("embeddingResults"); results != nil || l.get("sourceFileUri") != nil {
		for _, n := range l.names {
			if n != memberEmbedding {
				resp.Extra.Set(Name, n, l.get(n))
			}
		}
		if results != nil {
			var rs []struct {
				Status        string `json:"status"`
				FailureReason string `json:"failureReason"`
				Message       string `json:"message"`
			}
			if err := json.Unmarshal(results, &rs); err != nil {
				return fmt.Errorf("%s result file: embeddingResults: %w", Name, err)
			}
			for _, x := range rs {
				if x.Status == "FAILURE" {
					resp.Failures = append(resp.Failures, neutral.InputFailure{Error: failure(x.FailureReason, x.Message)})
				}
			}
		}
		return nil
	}
	if str(l.get("status")) == "FAILURE" {
		resp.Failures = append(resp.Failures, neutral.InputFailure{Error: failure(str(l.get("failureReason")), str(l.get("message")))})
		return nil
	}
	if l.vector == nil {
		return fmt.Errorf("%s result file: a line with neither embedding nor status FAILURE", Name)
	}
	v := neutral.Vector{Type: neutral.VectorFloat, Dimensions: len(l.vector), Float: l.vector}
	k := 0
	for _, n := range l.names {
		if n == memberEmbedding {
			continue
		}
		raw := l.raws[k]
		k++
		switch n {
		case "status":
		case "segmentMetadata":
			if err := segment(&v, raw); err != nil {
				return err
			}
		default:
			v.Extra.Set(Name, n, raw)
		}
	}
	resp.Vectors = append(resp.Vectors, v)
	return nil
}

// segment reads segmentMetadata into the record: Span, Truncated, and segmentIndex and
// truncatedCharLength kept in its Extra.
func segment(v *neutral.Vector, raw []byte) error {
	o, err := embedwire.Object(Name, "segmentMetadata", raw)
	if err != nil {
		return err
	}
	var span neutral.EmbeddingSpan
	set := false
	for _, f := range [...]struct {
		name string
		i    **int
		f    **float64
	}{{"segmentStartCharPosition", &span.StartChar, nil}, {"segmentEndCharPosition", &span.EndChar, nil},
		{"segmentStartSeconds", nil, &span.StartSeconds}, {"segmentEndSeconds", nil, &span.EndSeconds}} {
		raw, ok := o.TakeRaw(f.name)
		if !ok || jsonscan.IsNull(raw) {
			continue
		}
		set = true
		if f.i != nil {
			n, ok := jsonscan.Int(raw)
			if !ok {
				return fmt.Errorf("%s result file: %s %s is not an integer", Name, f.name, raw)
			}
			*f.i = &n
		} else {
			var x float64
			if err := json.Unmarshal(raw, &x); err != nil {
				return fmt.Errorf("%s result file: %s: %w", Name, f.name, err)
			}
			*f.f = &x
		}
	}
	if set {
		v.Span = &span
	}
	if raw, ok := o[memberTruncated]; ok && !jsonscan.IsNull(raw) {
		t := true
		v.Truncated = &t
	}
	for _, k := range wire.SortedKeys(o) {
		v.Extra.Set(Name, k, o[k])
	}
	return nil
}

// failure is a segment's failure: failureReason as the error type, its kind as the schema describes it.
func failure(reason, message string) *neutral.Error {
	e := &neutral.Error{Kind: neutral.ErrOther, Type: reason, Message: message, Origin: Name}
	switch reason {
	case "RAI_VIOLATION_INPUT_TEXT_DEFLECTION", "RAI_VIOLATION_INPUT_IMAGE_DEFLECTION":
		e.Kind, e.Reason = neutral.ErrInvalidRequest, neutral.ReasonModeration
	case "INVALID_CONTENT":
		e.Kind = neutral.ErrInvalidRequest
	case "RATE_LIMIT_EXCEEDED":
		e.Kind = neutral.ErrRateLimit
	case "INTERNAL_SERVER_EXCEPTION":
		e.Kind = neutral.ErrServer
	}
	return e
}
