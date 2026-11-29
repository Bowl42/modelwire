// Package files is the codec of the OpenAI Files API, openai.files: upload (POST /v1/files, multipart),
// list (GET /v1/files), retrieve (GET /v1/files/{id}), delete (DELETE /v1/files/{id}) and content (GET
// /v1/files/{id}/content). DeepSeek (/files) and Moonshot (/v1/files) serve the same shape with purposes
// and fields of their own.
//
// Wire format read from the providers' references (checked 2026-11-18):
//   - https://developers.openai.com/api/reference/resources/files/methods/create (and list, retrieve,
//     delete, content)
//   - https://api-docs.deepseek.com/api/create-file and https://api-docs.deepseek.com/guides/files_api
//     (purpose before file in the form; no content download)
//   - https://platform.kimi.ai/docs/api/files-upload and https://platform.kimi.ai/docs/openapi.json
//     (FileObject with status and status_details; content is the extracted text)
//
// A response does not say which operation it answers, so DecodeResponse tells by its shape: a list
// ("object": "list" or a data array), a deletion ("deleted"), a file object, or else the file's content
// (a body that is not JSON, or JSON that is not one of those). NewContent renders the
// request that downloads a file's content (its body is the file).
//
// Fields the neutral form does not model stay in Extra under this dialect's name; null fields stay there
// as they came, so a decoded response encodes back the same. Keys that start with "@" are bookkeeping:
// "@list" and "@deleted" on a response that was a list or a deletion.
package files

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "openai.files"
	Path = "files"
)

// Files is the OpenAI Files API (openai.files).
var Files = apis.New[neutral.FileRequest, neutral.FileResponse, dialect.NoEvent](codec{})

// codec is the openai.files codec.
type codec struct{}

var (
	_ wire.FileCodec = codec{}
	_ wire.Contents  = codec{}
)

func (codec) RequestIDHeader() string { return "x-request-id" }

func (codec) Name() string { return Name }

func filePath(id string) string { return Path + "/" + url.PathEscape(id) }

// ---------------------------------------------------------------- requests

// CheckRequest reports what a file request lacks or holds that the Files API has no place for: an upload
// needs the file's bytes and a purpose, and takes a lifetime rather than a time; a list pages forward
// only; get, delete and content need a file id and take nothing else.
func (codec) CheckRequest(r *neutral.FileRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	switch r.Operation {
	case neutral.OpCreate:
		if r.File == nil || r.File.Data == nil {
			d.Add(wire.Issue{Code: "file_bytes_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "file",
				Message: "an upload to the Files API needs the file's bytes"})
		} else {
			wire.UnsentMedia(d, func() string { return "file" }, "a Files API upload", r.File, "data", "mime_type", "filename")
		}
		if r.Purpose == "" {
			d.Add(wire.Issue{Code: "purpose_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "purpose",
				Message: "an upload to the Files API needs a purpose"})
		}
		if r.ExpiresAt != 0 {
			d.Add(wire.Unrep("field_unrepresentable", "expires_at", wire.ImpactRemovesSetting, "the Files API takes a lifetime after creation (expires_after), not a time"))
		}
		wire.UnsentFields(d, "a Files API upload", r, []string{"operation", "file", "purpose", "expires_at", "expires_after"}, "extra")
	case neutral.OpList:
		if p := r.Page; p != nil {
			if p.Before != "" {
				d.Add(wire.Unrep("field_unrepresentable", "page.before", wire.ImpactRemovesSetting, "the Files API pages forward only (after)"))
			}
			if p.Number != nil {
				d.Add(wire.Unrep("field_unrepresentable", "page.number", wire.ImpactRemovesSetting, "the Files API pages by cursor, not by number"))
			}
		}
		wire.UnsentFields(d, "a Files API list", r, []string{"operation", "purpose", "page"}, "extra")
	case neutral.OpGet, neutral.OpDelete, neutral.OpContent:
		checkByID(d, r)
	default:
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("the Files API has no file operation %q", r.Operation)})
	}
}

// checkByID reports an operation on one file without its id, and what such an operation does not take.
func checkByID(d *wire.Diagnosis, r *neutral.FileRequest) {
	if r.ID == "" {
		d.Add(wire.Issue{Code: "file_id_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "id",
			Message: fmt.Sprintf("%s of a file needs its id", r.Operation)})
	}
	wire.UnsentFields(d, "a Files API "+string(r.Operation), r, []string{"operation", "id"}, "extra")
	if q := r.Extra.Of(Name); len(q) > 0 {
		for _, k := range wire.SortedKeys(q) {
			d.Add(wire.Unrep("field_unrepresentable", "extra["+Name+"]["+k+"]", wire.ImpactRemovesSetting, "a Files API %s takes no parameter %s", r.Operation, k))
		}
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.FileRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil {
		return nil, fmt.Errorf("%s: nil request", Name)
	}
	needID := func() error {
		if r.ID == "" {
			return fmt.Errorf("%s: %s needs a file id", Name, r.Operation)
		}
		return nil
	}
	switch r.Operation {
	case neutral.OpCreate:
		if r.File == nil || r.File.Data == nil {
			return nil, fmt.Errorf("%s: an upload needs the file's bytes", Name)
		}
		if r.Purpose == "" {
			return nil, fmt.Errorf("%s: an upload needs a purpose", Name)
		}
		var f form.Form
		f.Add("purpose", r.Purpose) // DeepSeek reads a document's purpose before its file
		if r.ExpiresAfter != nil {
			f.Add("expires_after[anchor]", "created_at")
			f.Add("expires_after[seconds]", strconv.Itoa(*r.ExpiresAfter))
		}
		extra := mediawire.Wire(r.Extra, Name)
		for _, k := range mediawire.SortedKeys(extra) {
			f.Add(k, mediawire.FormValue(extra[k]))
		}
		f.AddFile("file", mediawire.FileName(*r.File, "file"), r.File.MIMEType, r.File.Data)
		body, ct, err := f.Encode()
		if err != nil {
			return nil, err
		}
		return &wire.Outbound{Method: "POST", Path: Path, Headers: http.Header{"Content-Type": {ct}}, Body: body}, nil
	case neutral.OpList:
		q := url.Values{}
		if p := r.Page; p != nil {
			if p.Limit != nil {
				q.Set("limit", strconv.Itoa(*p.Limit))
			}
			if p.After != "" {
				q.Set("after", p.After)
			}
			if p.Order != "" {
				q.Set("order", p.Order)
			}
		}
		if r.Purpose != "" {
			q.Set("purpose", r.Purpose)
		}
		for k, v := range mediawire.Wire(r.Extra, Name) {
			q.Set(k, mediawire.FormValue(v))
		}
		p := Path
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		return &wire.Outbound{Method: "GET", Path: p}, nil
	case neutral.OpGet:
		if err := needID(); err != nil {
			return nil, err
		}
		return &wire.Outbound{Method: "GET", Path: filePath(r.ID)}, nil
	case neutral.OpDelete:
		if err := needID(); err != nil {
			return nil, err
		}
		return &wire.Outbound{Method: "DELETE", Path: filePath(r.ID)}, nil
	case neutral.OpContent:
		if err := needID(); err != nil {
			return nil, err
		}
		return &wire.Outbound{Method: "GET", Path: filePath(r.ID) + "/content"}, nil
	}
	return nil, fmt.Errorf("%s: no file operation %q", Name, r.Operation)
}

// route reads the operation and the file id from a request's method and path.
func route(w *wire.Inbound) (op neutral.ResourceOperation, id string, q url.Values, err error) {
	p, query, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	q, _ = url.ParseQuery(query)
	rest, ok := strings.CutPrefix(p, Path)
	if !ok || (rest != "" && rest[0] != '/') {
		return "", "", nil, fmt.Errorf("%s: not a files path: %s", Name, w.Path)
	}
	rest = strings.TrimPrefix(rest, "/")
	method := strings.ToUpper(w.Method)
	if method == "" {
		method = "GET"
	}
	switch {
	case rest == "" && method == "POST":
		return neutral.OpCreate, "", q, nil
	case rest == "" && method == "GET":
		return neutral.OpList, "", q, nil
	}
	raw, content := strings.CutSuffix(rest, "/content")
	if id, err = url.PathUnescape(raw); err != nil || id == "" || strings.Contains(raw, "/") {
		return "", "", nil, fmt.Errorf("%s: not a files path: %s", Name, w.Path)
	}
	switch {
	case content && method == "GET":
		return neutral.OpContent, id, q, nil
	case !content && method == "GET":
		return neutral.OpGet, id, q, nil
	case !content && method == "DELETE":
		return neutral.OpDelete, id, q, nil
	}
	return "", "", nil, fmt.Errorf("%s: no operation %s %s", Name, w.Method, w.Path)
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.FileRequest, error) {
	op, id, q, err := route(w)
	if err != nil {
		return nil, err
	}
	r := &neutral.FileRequest{Operation: op, ID: id}
	switch op {
	case neutral.OpCreate:
		parts, err := form.Scan(nil, w.Headers.Get("Content-Type"), w.Body, form.Options{})
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", Name, err)
		}
		for i := range parts {
			x := &parts[i]
			if x.Is("file") {
				r.File = &neutral.Media{MIMEType: string(x.ContentType), Data: x.Value, Filename: x.BaseName()}
				continue
			}
			v, err := x.Text()
			if err != nil {
				return nil, fmt.Errorf("%s request: %w", Name, err)
			}
			switch name := string(x.Name); name {
			case "purpose":
				r.Purpose = v
			case "expires_after[anchor]":
				if v != "created_at" {
					r.Extra.Set(Name, name, mediawire.JSON(v))
				}
			case "expires_after[seconds]":
				n, err := strconv.Atoi(v)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
				r.ExpiresAfter = &n
			default:
				r.Extra.Set(Name, name, mediawire.JSON(v))
			}
		}
	case neutral.OpList:
		for k, vs := range q {
			v := vs[0]
			switch k {
			case "limit":
				n, err := strconv.Atoi(v)
				if err != nil {
					return nil, fmt.Errorf("limit: %w", err)
				}
				page(r).Limit = &n
			case "after":
				page(r).After = v
			case "order":
				page(r).Order = v
			case "purpose":
				r.Purpose = v
			default:
				r.Extra.Set(Name, k, mediawire.JSON(v))
			}
		}
	}
	return r, nil
}

func page(r *neutral.FileRequest) *neutral.Page {
	if r.Page == nil {
		r.Page = &neutral.Page{}
	}
	return r.Page
}

func (codec) Peek(*wire.Inbound) (wire.Peek, error) { return wire.Peek{}, nil }

// EncodeContent is the download of a file: index is 0, the file itself.
func (codec) EncodeContent(id string, index int) *wire.Outbound {
	return &wire.Outbound{Method: "GET", Path: filePath(id) + "/content"}
}

func (codec) DecodeContent(w *wire.Inbound) (string, int, bool) {
	op, id, _, err := route(w)
	return id, 0, err == nil && op == neutral.OpContent
}

// ---------------------------------------------------------------- responses

func (c codec) DecodeResponse(w *wire.Response) (*neutral.FileResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	content := &neutral.FileResponse{Content: &neutral.Media{MIMEType: w.Headers.Get("Content-Type"), Data: w.Body}, Origin: Name}
	if w.ContentType() != "application/json" {
		return content, nil
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return content, nil // a JSON file that is not an object
	}
	r := &neutral.FileResponse{Origin: Name}
	_, isList := o["data"]
	switch {
	case isList || string(o["object"]) == `"list"`:
		var raws []json.RawMessage
		if _, err := o.Take("data", &raws); err != nil {
			return nil, fmt.Errorf("data: %w", err)
		}
		if string(o["object"]) == `"list"` {
			delete(o, "object")
		}
		r.Files = []neutral.File{}
		for i, raw := range raws {
			f, err := decodeFile(raw)
			if err != nil {
				return nil, fmt.Errorf("data[%d]: %w", i, err)
			}
			r.Files = append(r.Files, f)
		}
		if raw, ok := o["has_more"]; ok {
			r.HasMore = string(raw) == "true"
			if r.HasMore {
				delete(o, "has_more")
			}
		}
		if r.HasMore {
			_ = json.Unmarshal(o["last_id"], &r.Next)
		}
		mediawire.SetMark(&r.Extra, Name, "list", "true")
	case o["deleted"] != nil:
		r.Deleted = string(o["deleted"]) == "true"
		delete(o, "deleted")
		if string(o["object"]) == `"file"` {
			delete(o, "object")
		}
		r.Files = []neutral.File{{ID: o.String("id")}}
		mediawire.SetMark(&r.Extra, Name, "deleted", "true")
	case string(o["object"]) == `"file"`:
		f, err := decodeFile(w.Body)
		if err != nil {
			return nil, err
		}
		r.Files = []neutral.File{f}
		return r, nil
	default:
		return content, nil
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func decodeFile(raw json.RawMessage) (neutral.File, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.File{}, err
	}
	f := neutral.File{ID: o.String("id"), Filename: o.String("filename"), Purpose: o.String("purpose")}
	if string(o["object"]) == `"file"` {
		delete(o, "object")
	}
	if raw, ok := o["status"]; ok && string(raw) != "null" {
		f.Status = o.String("status")
	}
	// numbers: null ones stay as they came
	for name, dst := range map[string]any{"bytes": &f.Bytes, "created_at": &f.CreatedAt, "expires_at": &f.ExpiresAt} {
		if raw, ok := o[name]; ok && string(raw) != "null" && string(raw) != "0" {
			if _, err := o.Take(name, dst); err != nil {
				return f, fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	if raw, ok := o["status_details"]; ok && len(raw) > 0 && raw[0] == '"' {
		f.Error = &neutral.Error{Kind: neutral.ErrOther, Message: o.String("status_details"), Origin: Name}
	}
	mediawire.Keep(&f.Extra, Name, o.Rest())
	return f, nil
}

func encodeFile(f neutral.File) json.RawMessage {
	var b wirejson.Builder
	x := f.Extra.Of(Name)
	b.Set("id", f.ID)
	b.Set("object", "file")
	if f.Bytes != nil {
		b.Set("bytes", *f.Bytes)
	} else if x["bytes"] == nil {
		b.Set("bytes", nil)
	}
	if f.CreatedAt != 0 || x["created_at"] == nil {
		b.Set("created_at", f.CreatedAt)
	}
	if f.ExpiresAt != 0 {
		b.Set("expires_at", f.ExpiresAt)
	}
	b.Set("filename", f.Filename)
	b.Set("purpose", f.Purpose)
	if f.Status != "" {
		b.Set("status", f.Status)
	}
	if f.Error != nil {
		b.Set("status_details", f.Error.Message)
	}
	b.Merge(x)
	return b.Bytes()
}

func (codec) EncodeResponse(r *neutral.FileResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if r.Content != nil {
		ct := r.Content.MIMEType
		if ct == "" {
			ct = "application/octet-stream"
		}
		return &wire.Response{Status: 200, Headers: http.Header{"Content-Type": {ct}}, Body: r.Content.Data}, nil
	}
	x := r.Extra.Of(Name)
	var b wirejson.Builder
	switch {
	case x["@list"] != nil || r.HasMore || r.Next != "" || len(r.Files) != 1:
		b.Set("object", "list")
		data := []json.RawMessage{}
		for _, f := range r.Files {
			data = append(data, encodeFile(f))
		}
		b.Set("data", data)
		if r.HasMore {
			b.Set("has_more", true)
			if r.Next != "" && x["last_id"] == nil {
				b.Set("last_id", r.Next)
			}
		}
	case r.Deleted || x["@deleted"] != nil:
		b.Set("id", r.Files[0].ID)
		b.Set("object", "file")
		b.Set("deleted", r.Deleted)
	default:
		return wire.JSONResponse(encodeFile(r.Files[0])), nil
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

// DecodeError reads {"error": {message, type, param, code}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}

// ReadMeta reads the rate-limit headers OpenAI documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenAI(h)
	return m
}
