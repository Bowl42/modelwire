// Package ocr owns the inline-document subset of the Mistral OCR contract.
package ocr

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

var ErrInvalid = errors.New("invalid OCR document")
var ErrLimit = errors.New("page limit exceeded")

type Input struct {
	Model      string
	Data       []byte
	Filename   string
	Start, End int
	Images     bool
}

func Decode(raw []byte, limit int) (Input, error) {
	var v struct {
		Model    string
		Document struct {
			Type  string
			PDF   string `json:"document_url"`
			Image string `json:"image_url"`
		}
		Pages  []*int
		Images bool `json:"include_image_base64"`
	}
	var in Input
	if json.Unmarshal(raw, &v) != nil || strings.TrimSpace(v.Model) == "" || len(v.Model) > 512 {
		return in, ErrInvalid
	}
	in.Model = v.Model
	in.Images = v.Images
	in.End = -1
	if len(v.Pages) > limit {
		return in, ErrLimit
	}
	if v.Pages != nil {
		if len(v.Pages) == 0 {
			return in, ErrInvalid
		}
		for i, p := range v.Pages {
			if p == nil || *p < 0 || *p > 2147483646 || i > 0 && *p != in.End+1 {
				return in, ErrInvalid
			}
			if i == 0 {
				in.Start = *p
			}
			in.End = *p
		}
	}
	var encoded string
	var magic []byte
	switch {
	case v.Document.Type == "document_url" && v.Document.Image == "":
		in.Filename = "document.pdf"
		magic = []byte("%PDF-")
		encoded, _ = strings.CutPrefix(v.Document.PDF, "data:application/pdf;base64,")
		if encoded == v.Document.PDF {
			return in, ErrInvalid
		}
	case v.Document.Type == "image_url" && v.Document.PDF == "" && in.Start == 0 && in.End <= 0:
		if data, ok := strings.CutPrefix(v.Document.Image, "data:image/png;base64,"); ok {
			in.Filename = "document.png"
			magic = []byte("\x89PNG\r\n\x1a\n")
			encoded = data
		} else if data, ok := strings.CutPrefix(v.Document.Image, "data:image/jpeg;base64,"); ok {
			in.Filename = "document.jpg"
			magic = []byte{255, 216, 255}
			encoded = data
		} else {
			return in, ErrInvalid
		}
	default:
		return in, ErrInvalid
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || !bytes.HasPrefix(data, magic) {
		return in, ErrInvalid
	}
	in.Data = data
	return in, nil
}

type Image struct {
	ID   string `json:"id"`
	X0   int    `json:"top_left_x"`
	Y0   int    `json:"top_left_y"`
	X1   int    `json:"bottom_right_x"`
	Y1   int    `json:"bottom_right_y"`
	Data string `json:"image_base64,omitempty"`
}
type Page struct {
	Index      int     `json:"index"`
	Markdown   string  `json:"markdown"`
	Images     []Image `json:"images"`
	Dimensions *struct {
		DPI    int `json:"dpi"`
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"dimensions"`
}
type Response struct {
	Model    string `json:"model"`
	Pages    []Page `json:"pages"`
	Markdown string `json:"markdown"`
	Total    int    `json:"document_pages"`
	Usage    struct {
		Processed int `json:"pages_processed"`
		Size      int `json:"doc_size_bytes"`
	} `json:"usage_info"`
}

// Encode derives billable pages only from a complete, ordered processing window.
func Encode(in Input, total int, pages []Page, markdown string) ([]byte, error) {
	end := total
	if in.End >= 0 {
		end = min(end, in.End+1)
	}
	if len(pages) == 0 || len(pages) != end-in.Start {
		return nil, ErrInvalid
	}
	for i, p := range pages {
		if p.Index != i+in.Start || p.Images == nil {
			return nil, ErrInvalid
		}
		for _, img := range p.Images {
			if img.ID == "" || !in.Images && img.Data != "" || in.Images && !strings.HasPrefix(img.Data, "data:image/") {
				return nil, ErrInvalid
			}
		}
	}
	r := Response{Model: in.Model, Pages: pages, Markdown: markdown, Total: total}
	r.Usage.Processed = len(pages)
	r.Usage.Size = len(in.Data)
	return json.Marshal(r)
}
