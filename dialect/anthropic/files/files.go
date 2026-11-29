// Package files is the codec of the Anthropic Files API, anthropic.files: upload (POST /v1/files,
// multipart), list (GET /v1/files), metadata (GET /v1/files/{id}), download (GET /v1/files/{id}/content)
// and delete (DELETE /v1/files/{id}). DeepSeek serves it under its /anthropic base URL in the shape of
// the files-api-2025-04-14 beta.
//
// Wire format read from the providers' references and guides (checked 2026-11-18):
//   - https://platform.claude.com/docs/en/api/files/upload (and list, retrieve_metadata, download, delete)
//   - https://platform.claude.com/docs/en/build-with-claude/files ("Migrate from files-api-2025-04-14":
//     the beta and the generally available shapes)
//   - https://api-docs.deepseek.com/guides/files_api ("Anthropic-Compatible Files API")
//
// Lists come in two shapes, both read: {data, next_page} with the opaque page cursor (prefixed page_),
// and the beta's {data, has_more, first_id, last_id} with after_id and before_id. A cursor that starts
// with page_ is sent as page, another as after_id. The request carries the anthropic-version header (the
// beta header, where an API needs it, is the caller's to add). Times are RFC 3339 strings on the wire and
// Unix times in the neutral form; the exact strings are kept as "@created_at" and "@expires_at" in Extra
// while they agree with the times, so they come back as they were.
package files

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "anthropic.files"
	Path = "v1/files"
	// pagePrefix starts the opaque page cursors of the generally available list.
	pagePrefix = "page_"
)

// Files is the Anthropic Files API (anthropic.files).
var Files = apis.New[neutral.FileRequest, neutral.FileResponse, dialect.NoEvent](codec{})

// codec is the anthropic.files codec.
type codec struct{}

var (
	_ wire.FileCodec = codec{}
	_ wire.Contents  = codec{}
)

func (codec) RequestIDHeader() string { return "request-id" }

func (codec) Name() string { return Name }

func filePath(id string) string { return Path + "/" + url.PathEscape(id) }

func headers(opt wire.EncodeOptions, contentType string) http.Header {
	v := opt.APIVersion
	if v == "" {
		v = anthropic.Version
	}
	h := http.Header{anthropic.VersionHeader: {v}}
	if contentType != "" {
		h[wire.HeaderContentType] = []string{contentType}
	}
	return h
}

// ---------------------------------------------------------------- requests

// CheckRequest reports what a file request lacks or holds that the Files API has no place for: an upload
// needs the file's bytes and takes a lifetime rather than a time; a list neither orders nor filters by
// purpose, and takes ids as a list; get, delete and content need a file id and take nothing else.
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
		if r.ExpiresAt != 0 {
			d.Add(wire.Unrep("field_unrepresentable", "expires_at", wire.ImpactRemovesSetting, "the Files API takes a lifetime in seconds (expires_in_seconds), not a time"))
		}
		wire.UnsentFields(d, "a Files API upload", r, []string{"operation", "file", "purpose", "expires_at", "expires_after"}, "extra")
	case neutral.OpList:
		if p := r.Page; p != nil {
			if p.Order != "" {
				d.Add(wire.Unrep("field_unrepresentable", "page.order", wire.ImpactRemovesSetting, "the Files API lists newest first only"))
			}
			if p.Number != nil {
				d.Add(wire.Unrep("field_unrepresentable", "page.number", wire.ImpactRemovesSetting, "the Files API pages by cursor, not by number"))
			}
		}
		if r.Purpose != "" {
			d.Add(wire.Unrep("field_unrepresentable", "purpose", wire.ImpactRemovesSetting, "the Files API does not filter by purpose"))
		}
		if raw, ok := r.Extra.Of(Name)["ids"]; ok {
			var ids []string
			if json.Unmarshal(raw, &ids) != nil {
				d.Add(wire.Issue{Code: "field_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "extra[" + Name + "][ids]",
					Message: "ids is a list of file ids", Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, "extra["+Name+"][ids]")}})
			}
		}
		wire.UnsentFields(d, "a Files API list", r, []string{"operation", "purpose", "page"}, "extra")
	case neutral.OpGet, neutral.OpDelete, neutral.OpContent:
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
	default:
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("the Files API has no file operation %q", r.Operation)})
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.FileRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil {
		return nil, fmt.Errorf("%s: nil request", Name)
	}
	switch r.Operation {
	case neutral.OpCreate:
		if r.File == nil || r.File.Data == nil {
			return nil, fmt.Errorf("%s: an upload needs the file's bytes", Name)
		}
		var f form.Form
		if r.Purpose != "" {
			f.Add("purpose", r.Purpose) // DeepSeek's compatible API reads a document's purpose first
		}
		if r.ExpiresAfter != nil {
			f.Add("expires_in_seconds", strconv.Itoa(*r.ExpiresAfter))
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
		return &wire.Outbound{Method: "POST", Path: Path, Headers: headers(opt, ct), Body: body}, nil
	case neutral.OpList:
		q := url.Values{}
		if p := r.Page; p != nil {
			if p.Limit != nil {
				q.Set("limit", strconv.Itoa(*p.Limit))
			}
			switch {
			case strings.HasPrefix(p.After, pagePrefix):
				q.Set("page", p.After)
			case p.After != "":
				q.Set("after_id", p.After)
			}
			if p.Before != "" {
				q.Set("before_id", p.Before)
			}
		}
		if raw, ok := r.Extra.Of(Name)["ids"]; ok {
			var ids []string
			if json.Unmarshal(raw, &ids) == nil {
				for _, id := range ids {
					q.Add("ids[]", id)
				}
			}
		}
		for k, v := range mediawire.Wire(r.Extra, Name) {
			if k != "ids" {
				q.Set(k, mediawire.FormValue(v))
			}
		}
		p := Path
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		return &wire.Outbound{Method: "GET", Path: p, Headers: headers(opt, "")}, nil
	case neutral.OpGet, neutral.OpDelete, neutral.OpContent:
		if r.ID == "" {
			return nil, fmt.Errorf("%s: %s needs a file id", Name, r.Operation)
		}
		method, p := "GET", filePath(r.ID)
		switch r.Operation {
		case neutral.OpDelete:
			method = "DELETE"
		case neutral.OpContent:
			p += "/content"
		}
		return &wire.Outbound{Method: method, Path: p, Headers: headers(opt, "")}, nil
	}
	return nil, fmt.Errorf("%s: no file operation %q", Name, r.Operation)
}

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
	page := func() *neutral.Page {
		if r.Page == nil {
			r.Page = &neutral.Page{}
		}
		return r.Page
	}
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
			switch string(x.Name) {
			case "purpose":
				r.Purpose = v
			case "expires_in_seconds":
				n, err := strconv.Atoi(v)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", x.Name, err)
				}
				r.ExpiresAfter = &n
			default:
				r.Extra.Set(Name, string(x.Name), mediawire.JSON(v))
			}
		}
	case neutral.OpList:
		for k, vs := range q {
			switch k {
			case "limit":
				n, err := strconv.Atoi(vs[0])
				if err != nil {
					return nil, fmt.Errorf("limit: %w", err)
				}
				page().Limit = &n
			case "page", "after_id":
				page().After = vs[0]
			case "before_id":
				page().Before = vs[0]
			case "ids[]":
				r.Extra.Set(Name, "ids", mediawire.JSON(vs))
			default:
				r.Extra.Set(Name, k, mediawire.JSON(vs[0]))
			}
		}
	}
	return r, nil
}

func (codec) Peek(*wire.Inbound) (wire.Peek, error) { return wire.Peek{}, nil }

// EncodeContent is the download of a file: index is 0, the file itself.
func (codec) EncodeContent(id string, index int) *wire.Outbound {
	return &wire.Outbound{Method: "GET", Path: filePath(id) + "/content", Headers: headers(wire.EncodeOptions{}, "")}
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
		return content, nil
	}
	r := &neutral.FileResponse{Origin: Name}
	typ := string(o["type"])
	switch {
	case o["data"] != nil && typ == "":
		var raws []json.RawMessage
		if _, err := o.Take("data", &raws); err != nil {
			return nil, fmt.Errorf("data: %w", err)
		}
		r.Files = []neutral.File{}
		for i, raw := range raws {
			f, err := decodeFile(raw)
			if err != nil {
				return nil, fmt.Errorf("data[%d]: %w", i, err)
			}
			r.Files = append(r.Files, f)
		}
		if raw, ok := o["next_page"]; ok && string(raw) != "null" {
			r.Next, r.HasMore = o.String("next_page"), true
		}
		if raw, ok := o["has_more"]; ok {
			if string(raw) == "true" {
				r.HasMore = true
				delete(o, "has_more")
				if r.Next == "" {
					_ = json.Unmarshal(o["last_id"], &r.Next)
				}
			}
		}
		mediawire.SetMark(&r.Extra, Name, "list", "true")
	case typ == `"file_deleted"`:
		delete(o, "type")
		r.Deleted = true
		r.Files = []neutral.File{{ID: o.String("id")}}
	case typ == `"file"`:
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

// unix reads an RFC 3339 time.
func unix(s string) (int64, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0, err
	}
	return t.Unix(), nil
}

func decodeFile(raw json.RawMessage) (neutral.File, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.File{}, err
	}
	f := neutral.File{ID: o.String("id"), Filename: o.String("filename"), MIMEType: o.String("mime_type")}
	if string(o["type"]) == `"file"` {
		delete(o, "type")
	}
	for name, dst := range map[string]*int64{"created_at": &f.CreatedAt, "expires_at": &f.ExpiresAt} {
		raw, ok := o[name]
		if !ok || len(raw) == 0 || raw[0] != '"' {
			continue // absent or null: stays as it came
		}
		s := o.String(name)
		t, err := unix(s)
		if err != nil {
			return f, fmt.Errorf("%s: %w", name, err)
		}
		*dst = t
		f.Extra.Set(Name, "@"+name, mediawire.JSON(s))
	}
	if raw, ok := o["size_bytes"]; ok && string(raw) != "null" {
		var n int64
		if _, err := o.Take("size_bytes", &n); err != nil {
			return f, fmt.Errorf("size_bytes: %w", err)
		}
		f.Bytes = &n
	}
	if raw, ok := o["downloadable"]; ok && string(raw) != "null" {
		var d bool
		if _, err := o.Take("downloadable", &d); err != nil {
			return f, fmt.Errorf("downloadable: %w", err)
		}
		f.Downloadable = &d
	}
	if raw, ok := o["purpose"]; ok && len(raw) > 0 && raw[0] == '"' {
		f.Purpose = o.String("purpose") // DeepSeek's compatible API
	}
	mediawire.Keep(&f.Extra, Name, o.Rest())
	return f, nil
}

// timeString is the RFC 3339 form of a Unix time: the kept string while it names the same second.
func timeString(t int64, kept json.RawMessage) string {
	var s string
	if json.Unmarshal(kept, &s) == nil {
		if u, err := unix(s); err == nil && u == t {
			return s
		}
	}
	return time.Unix(t, 0).UTC().Format(time.RFC3339)
}

func encodeFile(f neutral.File) json.RawMessage {
	x := f.Extra.Of(Name)
	var b wirejson.Builder
	b.Set("id", f.ID)
	b.Set("type", "file")
	b.Set("created_at", timeString(f.CreatedAt, x["@created_at"]))
	b.Set("filename", f.Filename)
	b.Set("mime_type", f.MIMEType)
	if f.Bytes != nil {
		b.Set("size_bytes", *f.Bytes)
	}
	if f.Downloadable != nil {
		b.Set("downloadable", *f.Downloadable)
	}
	if f.ExpiresAt != 0 {
		b.Set("expires_at", timeString(f.ExpiresAt, x["@expires_at"]))
	}
	if f.Purpose != "" {
		b.Set("purpose", f.Purpose)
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
		data := []json.RawMessage{}
		for _, f := range r.Files {
			data = append(data, encodeFile(f))
		}
		b.Set("data", data)
		_, beta := x["first_id"]
		if _, has := x["has_more"]; has || beta {
			// the beta shape
			if r.HasMore {
				b.Set("has_more", true)
			}
		} else if _, kept := x["next_page"]; !kept {
			if r.Next != "" {
				b.Set("next_page", r.Next)
			} else {
				b.Set("next_page", nil)
			}
		}
	case r.Deleted:
		b.Set("id", r.Files[0].ID)
		b.Set("type", "file_deleted")
	default:
		return wire.JSONResponse(encodeFile(r.Files[0])), nil
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

// DecodeError reads the Anthropic error body, as the Messages API has it.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	m, err := wire.CodecOf[wire.Codec](anthropic.Name)
	if err != nil {
		return &neutral.Error{Kind: wire.KindOfStatus(w.Status), Status: w.Status, Message: string(w.Body), Origin: Name}
	}
	e := m.DecodeError(w)
	e.Origin = Name
	return e
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	x := *e
	if x.Origin == Name {
		x.Origin = anthropic.Name
	}
	m, err := wire.CodecOf[wire.Codec](anthropic.Name)
	if err != nil {
		b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": e.Message}})
		return wire.JSONError(500, b)
	}
	return m.EncodeError(&x)
}

// ReadMeta reads the rate-limit headers Anthropic documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.Anthropic(h)
	return m
}

// BetaHeader is the list header the API turns on beta features with.
func (codec) BetaHeader() string { return anthropic.BetaHeader }
