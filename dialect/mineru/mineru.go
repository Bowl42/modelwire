// Package mineru defines the bounded async task protocol. Transport, credentials,
// polling and cancellation belong to the caller.
package mineru

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/Bowl42/modelwire/dialect/mistral/ocr"
	"io"
	"mime/multipart"
	"regexp"
	"strconv"
	"strings"
)

var ErrProtocol = errors.New("invalid MinerU response")
var ErrTooLarge = errors.New("MinerU response too large")

const MaxResponse = 64 << 20
const LimitHeader = "X-MinerU-Max-Pages"

func Form(in ocr.Input, backend string) (*bytes.Buffer, string, error) {
	b := new(bytes.Buffer)
	b.Grow(len(in.Data) + 4096)
	w := multipart.NewWriter(b)
	for k, v := range map[string]string{"backend": backend, "effort": "medium", "return_md": "true", "return_middle_json": "true", "return_images": strconv.FormatBool(in.Images), "start_page_id": strconv.Itoa(in.Start), "end_page_id": strconv.Itoa(in.End)} {
		if err := w.WriteField(k, v); err != nil {
			return nil, "", err
		}
	}
	f, err := w.CreateFormFile("files", in.Filename)
	if err != nil {
		return nil, "", err
	}
	if _, err = f.Write(in.Data); err != nil {
		return nil, "", err
	}
	return b, w.FormDataContentType(), w.Close()
}

func read(r io.Reader, limit int64, v any) error {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if int64(len(b)) > limit {
		return ErrTooLarge
	}
	if json.Unmarshal(b, v) != nil {
		return ErrProtocol
	}
	return nil
}

// Require the extension marker before uploading. A stock server silently
// ignores the page limit header and cannot cancel a running task safely.
func Busy(r io.Reader) (bool, error) {
	var h struct {
		Status     string
		Queued     *int `json:"queued_tasks"`
		Processing *int `json:"processing_tasks"`
		Version    int  `json:"ocr_contract"`
	}
	if read(r, 65536, &h) != nil || h.Status != "healthy" || h.Version != 1 || h.Queued == nil || h.Processing == nil || *h.Queued < 0 || *h.Processing < 0 {
		return false, ErrProtocol
	}
	return *h.Queued > 0 || *h.Processing > 0, nil
}

var taskID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")

func Submitted(r io.Reader) (string, error) {
	var t struct {
		ID string `json:"task_id"`
	}
	if read(r, 65536, &t) != nil || !taskID.MatchString(t.ID) {
		return "", ErrProtocol
	}
	return "/tasks/" + t.ID, nil
}
func Status(r io.Reader) (string, error) {
	var t struct{ Status, Error string }
	if read(r, 65536, &t) != nil {
		return "", ErrProtocol
	}
	switch t.Status {
	case "pending", "processing", "completed":
		return t.Status, nil
	case "failed":
		// Unknown failures can include missing weights. Never blame the document
		// or reflect upstream paths and diagnostics without a known input error.
		for _, s := range []string{"password required", "invalid pdf", "encrypted pdf", "cannot identify image file"} {
			if strings.Contains(strings.ToLower(t.Error), s) {
				return "", ocr.ErrInvalid
			}
		}
	}
	return "", ErrProtocol
}

func Result(r io.Reader, in ocr.Input, limit int) ([]byte, int, error) {
	var v struct {
		Total    int `json:"document_pages"`
		Pages    []ocr.Page
		Markdown *string
	}
	if err := read(r, MaxResponse, &v); err != nil {
		return nil, 0, err
	}
	if v.Markdown == nil || len(v.Pages) > limit {
		return nil, 0, ErrProtocol
	}
	b, err := ocr.Encode(in, v.Total, v.Pages, *v.Markdown)
	if err != nil {
		return nil, 0, ErrProtocol
	}
	if len(b) > MaxResponse {
		return nil, 0, ErrTooLarge
	}
	return b, len(v.Pages), nil
}
