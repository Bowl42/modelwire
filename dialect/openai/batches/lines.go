package batches

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/neutral"
)

// Line is one request of a batch's input file: {"custom_id", "method", "url", "body"}, the body the
// endpoint's codec encoded.
type Line struct {
	CustomID string          `json:"custom_id"`
	Method   string          `json:"method"`
	URL      string          `json:"url"`
	Body     json.RawMessage `json:"body"`
}

// InputLine makes the line of a request an API rendered (NewRequest of the endpoint the batch runs, with
// the base URL that ends in /v1): its method, its body, and as URL its path from the API's root, version
// included (/v1/chat/completions), as batch files name endpoints.
func InputLine(customID string, r *http.Request) (Line, error) {
	l := Line{CustomID: customID, Method: r.Method, URL: r.URL.Path}
	if r.URL.RawQuery != "" {
		l.URL += "?" + r.URL.RawQuery
	}
	if r.GetBody != nil {
		body, err := r.GetBody()
		if err != nil {
			return l, fmt.Errorf("%s: %w", Name, err)
		}
		defer body.Close()
		if l.Body, err = io.ReadAll(body); err != nil {
			return l, fmt.Errorf("%s: %w", Name, err)
		}
	}
	return l, nil
}

// EncodeInput writes an input file: one JSON line per request.
func EncodeInput(lines []Line) ([]byte, error) {
	var buf bytes.Buffer
	for i, l := range lines {
		if l.CustomID == "" {
			return nil, fmt.Errorf("%s: line %d has no custom_id", Name, i+1)
		}
		b, err := json.Marshal(l)
		if err != nil {
			return nil, fmt.Errorf("%s: line %d: %w", Name, i+1, err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// DecodeInput reads an input file.
func DecodeInput(r io.Reader) ([]Line, error) {
	var out []Line
	err := eachLine(r, func(n int, b []byte) error {
		var l Line
		if err := json.Unmarshal(b, &l); err != nil {
			return err
		}
		out = append(out, l)
		return nil
	})
	return out, err
}

// Result is one line of a batch's output or error file: the answer to the input line CustomID, as a
// response its endpoint's codec decodes (Response), or the error that kept it from running.
type Result struct {
	ID       string `json:"id,omitempty"`
	CustomID string `json:"custom_id"`
	Response *struct {
		StatusCode int             `json:"status_code"`
		RequestID  string          `json:"request_id"`
		Body       json.RawMessage `json:"body"`
	} `json:"response"`
	Error json.RawMessage `json:"error"`
}

// HTTPResponse is the line's response as the endpoint sent it, for the endpoint's API to read
// (ReadResponse, or ReadError for an error status); nil when the line has no response.
func (r Result) HTTPResponse() *http.Response {
	if r.Response == nil {
		return nil
	}
	h := http.Header{"Content-Type": {"application/json"}}
	if r.Response.RequestID != "" {
		h.Set("X-Request-Id", r.Response.RequestID)
	}
	return &http.Response{StatusCode: r.Response.StatusCode, Status: http.StatusText(r.Response.StatusCode),
		Header: h, Body: io.NopCloser(bytes.NewReader(r.Response.Body)), ContentLength: int64(len(r.Response.Body))}
}

// Err is the error of a line that did not run ({"code", "message"}); nil when it has none.
func (r Result) Err() *neutral.Error { return apierror.Job(Name, r.Error) }

// DecodeOutput reads an output or error file.
func DecodeOutput(r io.Reader) ([]Result, error) {
	var out []Result
	err := eachLine(r, func(n int, b []byte) error {
		var x Result
		if err := json.Unmarshal(b, &x); err != nil {
			return err
		}
		out = append(out, x)
		return nil
	})
	return out, err
}

func eachLine(r io.Reader, f func(n int, b []byte) error) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64*1024), 256<<20)
	for n := 1; s.Scan(); n++ {
		b := bytes.TrimSpace(s.Bytes())
		if len(b) == 0 {
			continue
		}
		if err := f(n, b); err != nil {
			return fmt.Errorf("%s: line %d: %w", Name, n, err)
		}
	}
	return s.Err()
}
