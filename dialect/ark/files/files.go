// Package files is the codec of Volcano Engine Ark's Files API, ark.files: files uploaded for use as
// model input (images, videos, documents) by file id.
//
//   - POST /api/v3/files (multipart/form-data): upload a file, or have the API fetch one by URL (an
//     http(s) URL or a tos:// URI): purpose, file or url, tos[bucket] and tos[prefix] (store in the
//     caller's TOS bucket), preprocess_configs[video][...] (frame sampling), expire_at.
//   - GET /api/v3/files/{file_id}: a file's metadata.
//   - GET /api/v3/files?after=&limit=&order=&purpose=&scope_id=: a page of files, with first_id, last_id
//     and has_more.
//   - DELETE /api/v3/files/{file_id}: {"object": "file", "id", "deleted": true}.
//
// Read from (checked 2026-11-18) https://docs.volcengine.com/docs/zh/ark/upload-files-api.md,
// https://docs.volcengine.com/docs/zh/ark/search-files-api.md,
// https://docs.volcengine.com/docs/zh/ark/list-files-api.md,
// https://docs.volcengine.com/docs/zh/ark/delete-files-api.md,
// https://docs.volcengine.com/docs/zh/ark/file-api.md and the BytePlus ModelArk pages of the same names
// under https://docs.byteplus.com/docs/en/modelark/. The API has no content download: a file's
// download_url (agent files) is its URL.
//
// Form fields written with brackets (tos[bucket], preprocess_configs[video][fps]) are one JSON object
// in Extra under the dialect's name (tos, preprocess_configs), numbers as numbers. A list's and a file's
// object field is kept when it is not the documented word ("@object"); "@error" keeps a failed file's
// error object whole.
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
	"github.com/Bowl42/modelwire/dialect/ark/internal/arkerr"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Paths are relative to the base URL Ark documents for its SDKs, https://ark.cn-beijing.volces.com/api/v3
// (BytePlus: https://ark.ap-southeast.bytepluses.com/api/v3).
const (
	Name = "ark.files"
	Path = "files"
)

// Files is the Ark Files API (ark.files).
var Files = apis.New[neutral.FileRequest, neutral.FileResponse, dialect.NoEvent](codec{})

// codec is the ark.files codec.
type codec struct{}

var _ wire.FileCodec = codec{}

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// CheckRequest reports what keeps a request from being sent as it is to the Ark Files API: an upload's
// expires_after (Ark takes expire_at) and page, a list's page.before, what other dialects keep in Extra,
// and requests it cannot render (an upload without file or purpose, a content download, an unknown
// operation).
func (codec) CheckRequest(r *neutral.FileRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	invalid := func(path, format string, a ...any) {
		d.Add(wire.Issue{Code: "request_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: path, Message: fmt.Sprintf(format, a...)})
	}
	switch r.Operation {
	case neutral.OpCreate:
		switch {
		case r.File == nil:
			invalid("file", "an upload needs the file")
		case r.File.Data == nil && r.File.URL == "":
			invalid("file", "an upload takes the file's bytes or a URL")
		}
		if r.Purpose == "" {
			invalid("purpose", "an upload needs a purpose (user_data, agent)")
		}
		if r.ExpiresAfter != nil {
			d.Add(wire.Unrep("field_unrepresentable", "expires_after", wire.ImpactRemovesSetting, "Ark takes expire_at, a Unix time"))
		}
		if r.Page != nil {
			d.Add(wire.Unrep("field_unrepresentable", "page", wire.ImpactRemovesSetting, "an upload takes no page"))
		}
	case neutral.OpGet, neutral.OpDelete:
		if r.ID == "" {
			invalid("id", "%s needs the file id", r.Operation)
		}
	case neutral.OpList:
		if r.Page != nil && r.Page.Before != "" {
			d.Add(wire.Unrep("field_unrepresentable", "page.before", wire.ImpactRemovesSetting, "the Ark file list pages forward only (after)"))
		}
	case neutral.OpContent:
		invalid("operation", "the Ark Files API has no content download; a file's URL (download_url) serves agent files")
	default:
		invalid("operation", "unknown operation %q", r.Operation)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.FileRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	extra := mediawire.Wire(r.Extra, Name)
	switch r.Operation {
	case neutral.OpCreate:
		if r.File == nil {
			return nil, fmt.Errorf("%s: an upload needs the file", Name)
		}
		if r.Purpose == "" {
			return nil, fmt.Errorf("%s: an upload needs a purpose (user_data, agent)", Name)
		}
		var f form.Form
		f.Add("purpose", r.Purpose)
		switch {
		case r.File.Data != nil:
			f.AddFile("file", mediawire.FileName(*r.File, "file"), r.File.MIMEType, r.File.Data)
		case r.File.URL != "":
			f.Add("url", r.File.URL)
		default:
			return nil, fmt.Errorf("%s: an upload takes the file's bytes or a URL", Name)
		}
		for _, k := range mediawire.SortedKeys(extra) {
			flatten(&f, k, extra[k])
		}
		if r.ExpiresAt != 0 {
			f.Add("expire_at", strconv.FormatInt(r.ExpiresAt, 10))
		}
		body, ct, err := f.Encode()
		if err != nil {
			return nil, err
		}
		return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: http.Header{"Content-Type": {ct}}, Body: body}, nil
	case neutral.OpGet, neutral.OpDelete:
		if r.ID == "" {
			return nil, fmt.Errorf("%s: %s needs the file id", Name, r.Operation)
		}
		method := http.MethodGet
		if r.Operation == neutral.OpDelete {
			method = http.MethodDelete
		}
		return &wire.Outbound{Method: method, Path: Path + "/" + url.PathEscape(r.ID)}, nil
	case neutral.OpList:
		q := url.Values{}
		if p := r.Page; p != nil {
			if p.After != "" {
				q.Set("after", p.After)
			}
			if p.Limit != nil {
				q.Set("limit", strconv.Itoa(*p.Limit))
			}
			if p.Order != "" {
				q.Set("order", p.Order)
			}
		}
		if r.Purpose != "" {
			q.Set("purpose", r.Purpose)
		}
		for _, k := range mediawire.SortedKeys(extra) {
			q.Set(k, mediawire.FormValue(extra[k]))
		}
		path := Path
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		return &wire.Outbound{Method: http.MethodGet, Path: path}, nil
	case neutral.OpContent:
		return nil, fmt.Errorf("%s: the Ark Files API has no content download; a file's URL (download_url) serves agent files", Name)
	}
	return nil, fmt.Errorf("%s: unknown operation %q", Name, r.Operation)
}

// flatten writes a JSON value as form fields, objects with bracketed names (tos[bucket]).
func flatten(f *form.Form, name string, raw json.RawMessage) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil && len(raw) > 0 && raw[0] == '{' {
		for _, k := range mediawire.Keys(raw) {
			flatten(f, name+"["+k+"]", obj[k])
		}
		return
	}
	f.Add(name, mediawire.FormValue(raw))
}

// nest sets a bracketed form field (preprocess_configs[video][fps]) into a JSON object tree.
func nest(tree map[string]any, order *[]string, name, value string) {
	key, rest, _ := strings.Cut(name, "[")
	if _, ok := tree[key]; !ok && order != nil {
		*order = append(*order, key)
	}
	if rest == "" {
		tree[key] = mediawire.FormJSON(value)
		return
	}
	sub, ok := tree[key].(*ordered)
	if !ok {
		sub = &ordered{m: map[string]any{}}
		tree[key] = sub
	}
	inner, after, _ := strings.Cut(rest, "]")
	nest(sub.m, &sub.keys, inner+after, value)
}

// ordered is a JSON object that keeps its keys in the order read.
type ordered struct {
	m    map[string]any
	keys []string
}

func (o *ordered) MarshalJSON() ([]byte, error) {
	var b wirejson.Builder
	for _, k := range o.keys {
		b.Set(k, o.m[k])
	}
	return b.MarshalJSON()
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.FileRequest, error) {
	p, query, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	id, hasID := strings.CutPrefix(p, Path+"/")
	if !hasID && p != Path {
		return nil, fmt.Errorf("%s: not a Files API path: %s", Name, w.Path)
	}
	if hasID {
		id, err := url.PathUnescape(id)
		if err != nil || id == "" || strings.Contains(id, "/") {
			return nil, fmt.Errorf("%s: bad file path: %s", Name, w.Path)
		}
		switch w.Method {
		case http.MethodGet:
			return &neutral.FileRequest{Operation: neutral.OpGet, ID: id}, nil
		case http.MethodDelete:
			return &neutral.FileRequest{Operation: neutral.OpDelete, ID: id}, nil
		}
		return nil, fmt.Errorf("%s: %s %s is not a Files API request", Name, w.Method, w.Path)
	}
	switch w.Method {
	case http.MethodGet:
		r := &neutral.FileRequest{Operation: neutral.OpList}
		q, err := url.ParseQuery(query)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", Name, err)
		}
		page := &neutral.Page{After: q.Get("after"), Order: q.Get("order")}
		if v := q.Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, fmt.Errorf("%s: limit: %w", Name, err)
			}
			page.Limit = &n
		}
		if *page != (neutral.Page{}) {
			r.Page = page
		}
		r.Purpose = q.Get("purpose")
		for k, vs := range q {
			switch k {
			case "after", "order", "limit", "purpose":
			default:
				r.Extra.Set(Name, k, mediawire.JSON(vs[0]))
			}
		}
		return r, nil
	case http.MethodPost:
	default:
		return nil, fmt.Errorf("%s: %s %s is not a Files API request", Name, w.Method, w.Path)
	}
	parts, err := form.Scan(nil, w.Headers.Get("Content-Type"), w.Body, form.Options{})
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.FileRequest{Operation: neutral.OpCreate}
	tree, order := map[string]any{}, []string{}
	for i := range parts {
		fd := &parts[i]
		switch {
		case fd.Is("file") && fd.File():
			r.File = &neutral.Media{Data: fd.Value, Filename: fd.BaseName(), MIMEType: string(fd.ContentType)}
			continue
		case fd.File():
			return nil, fmt.Errorf("%s request: unexpected file field %q", Name, fd.Name)
		}
		v, err := fd.Text()
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", Name, err)
		}
		switch name := string(fd.Name); name {
		case "url":
			r.File = &neutral.Media{URL: v}
		case "purpose":
			r.Purpose = v
		case "expire_at":
			if r.ExpiresAt, err = strconv.ParseInt(v, 10, 64); err != nil {
				return nil, fmt.Errorf("%s: expire_at: %w", Name, err)
			}
		default:
			nest(tree, &order, name, v)
		}
	}
	for _, k := range order {
		r.Extra.Set(Name, k, mediawire.JSON(tree[k]))
	}
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return wire.Peek{}, nil }

// DecodeResponse reads a file object, a list ({"data", "first_id", "last_id", "has_more"}) or a
// deletion ({"id", "deleted"}).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.FileResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.FileResponse{Origin: Name}
	if raw, ok := o.TakeRaw("data"); ok {
		var data []json.RawMessage
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, fmt.Errorf("%s: data: %w", Name, err)
		}
		r.Files = []neutral.File{}
		for i, raw := range data {
			f, err := decodeFile(raw)
			if err != nil {
				return nil, fmt.Errorf("%s: data[%d]: %w", Name, i, err)
			}
			r.Files = append(r.Files, f)
		}
		// The list's object is "list" by the reference's field table, "file" in its example.
		r.Extra.Set(Name, "@object", mediawire.JSON(o.String("object")))
		if _, err := o.Take("has_more", &r.HasMore); err != nil {
			return nil, err
		}
		r.Next = o.String("last_id")
		mediawire.Keep(&r.Extra, Name, o.Rest())
		return r, nil
	}
	if ok, err := o.Take("deleted", &r.Deleted); err != nil {
		return nil, err
	} else if ok || o["deleted"] != nil {
		f := neutral.File{ID: o.String("id")}
		if obj := o.String("object"); obj != "file" {
			f.Extra.Set(Name, "@object", mediawire.JSON(obj))
		}
		mediawire.Keep(&f.Extra, Name, o.Rest())
		r.Files = []neutral.File{f}
		if !r.Deleted {
			mediawire.SetMark(&r.Extra, Name, "deleted", "false")
		}
		return r, nil
	}
	f, err := decodeFile(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	r.Files = []neutral.File{f}
	return r, nil
}

func decodeFile(raw json.RawMessage) (neutral.File, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.File{}, err
	}
	f := neutral.File{ID: o.String("id"), Purpose: o.String("purpose"), Filename: o.String("filename"),
		MIMEType: o.String("mime_type"), Status: o.String("status"), URL: o.String("download_url")}
	if obj := o.String("object"); obj != "file" {
		f.Extra.Set(Name, "@object", mediawire.JSON(obj))
	}
	for name, v := range map[string]any{"bytes": &f.Bytes, "created_at": &f.CreatedAt, "expire_at": &f.ExpiresAt} {
		if _, err := o.Take(name, v); err != nil {
			return f, fmt.Errorf("%s: %w", name, err)
		}
	}
	if raw, ok := o.TakeRaw("error"); ok && string(raw) != "null" {
		f.Error = arkerr.Event(Name, mediawire.JSON(map[string]json.RawMessage{"error": raw}))
		f.Extra.Set(Name, "@error", raw)
	}
	mediawire.Keep(&f.Extra, Name, o.Rest())
	return f, nil
}

func (codec) EncodeResponse(r *neutral.FileResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if r.Content != nil {
		return nil, fmt.Errorf("%s: the Ark Files API serves no file content", Name)
	}
	var b wirejson.Builder
	extra := mediawire.Wire(r.Extra, Name)
	switch {
	case r.Deleted || mediawire.Mark(r.Extra, Name, "deleted") == "false":
		var f neutral.File
		if len(r.Files) > 0 {
			f = r.Files[0]
		}
		b.Set("object", object(f.Extra, "file"))
		b.Set("id", f.ID)
		b.Set("deleted", r.Deleted)
		b.Merge(mediawire.Wire(f.Extra, Name))
	case len(r.Files) == 1 && r.Extra.Of(Name)["@object"] == nil && !r.HasMore && r.Next == "":
		return wire.JSONResponse(encodeFile(r.Files[0])), nil
	default:
		b.Set("object", object(r.Extra, "list"))
		data := make([]json.RawMessage, 0, len(r.Files))
		for _, f := range r.Files {
			data = append(data, encodeFile(f))
		}
		b.Set("data", data)
		if v, ok := extra["first_id"]; ok {
			b.Set("first_id", v)
		} else if len(r.Files) > 0 {
			b.Set("first_id", r.Files[0].ID)
		}
		if r.Next != "" {
			b.Set("last_id", r.Next)
		} else if len(r.Files) > 0 {
			b.Set("last_id", r.Files[len(r.Files)-1].ID)
		}
		b.Set("has_more", r.HasMore)
	}
	b.Merge(extra)
	return wire.JSONResponse(b.Bytes()), nil
}

// object is the object word kept in "@object", else the documented one.
func object(x neutral.Extra, def string) string {
	if v := mediawire.Mark(x, Name, "object"); v != "" {
		return v
	}
	return def
}

func encodeFile(f neutral.File) json.RawMessage {
	var b wirejson.Builder
	b.Set("object", object(f.Extra, "file"))
	b.Set("id", f.ID)
	for _, s := range []struct{ name, v string }{{"purpose", f.Purpose}, {"filename", f.Filename}} {
		if s.v != "" {
			b.Set(s.name, s.v)
		}
	}
	if f.Bytes != nil {
		b.Set("bytes", *f.Bytes)
	}
	if f.MIMEType != "" {
		b.Set("mime_type", f.MIMEType)
	}
	if f.CreatedAt != 0 {
		b.Set("created_at", f.CreatedAt)
	}
	if f.ExpiresAt != 0 {
		b.Set("expire_at", f.ExpiresAt)
	}
	if f.Status != "" {
		b.Set("status", f.Status)
	}
	if f.URL != "" {
		b.Set("download_url", f.URL)
	}
	if raw := f.Extra.Of(Name)["@error"]; raw != nil {
		b.Set("error", raw)
	} else if f.Error != nil {
		var w struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(arkerr.Encode(Name, f.Error).Body, &w)
		b.Set("error", w.Error)
	}
	b.Merge(mediawire.Wire(f.Extra, Name))
	return b.Bytes()
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return arkerr.Decode(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return arkerr.Encode(Name, e) }
