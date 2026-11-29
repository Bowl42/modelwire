// Package files is the codec of MiniMax's files API, minimax.files: POST /v1/files/upload (multipart:
// purpose, file), GET /v1/files/list?purpose=, GET /v1/files/retrieve?file_id= (the file, with a
// download_url valid one hour), GET /v1/files/retrieve_content?file_id= (the file's bytes) and POST
// /v1/files/delete ({"file_id", "purpose"}).
//
// It is how the outputs MiniMax's tasks name by file id are downloaded: a minimax.video task's video
// (Media.FileID): NewContent with the file id and index 0 streams the
// bytes; a get (OpGet) gives the download URL in File.URL.
//
// File ids are integers on the wire; the neutral ids are their decimal text. A failure comes as base_resp
// (HTTP 200).
//
// Sources (checked 2026-11-18): https://platform.minimax.io/docs/api-reference/file-management-upload.md ,
// .../file-management-list.md , .../file-management-retrieve.md , .../file-management-retrieve-content.md ,
// .../file-management-delete.md , .../video-generation-download.md (their OpenAPI documents and examples).
package files

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "minimax.files"
	// Paths are relative to https://api.minimax.io (https://api.minimax.cn).
	UploadPath   = "v1/files/upload"
	ListPath     = "v1/files/list"
	RetrievePath = "v1/files/retrieve"
	ContentPath  = "v1/files/retrieve_content"
	DeletePath   = "v1/files/delete"
)

// Files is the MiniMax Files API (minimax.files).
var Files = apis.New[neutral.FileRequest, neutral.FileResponse, dialect.NoEvent](codec{})

// codec is the minimax.files codec.
type codec struct{}

var (
	_ wire.FileCodec = codec{}
	_ wire.Contents  = codec{}
)

func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

func (codec) Name() string { return Name }

// id writes a file id as the integer the API takes.
func id(s string) json.RawMessage {
	var n json.Number
	if json.Unmarshal([]byte(s), &n) == nil && !strings.ContainsAny(s, ".eE-") {
		return json.RawMessage(s)
	}
	return mediawire.JSON(s)
}

func readID(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func get(path, fileID string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: path + "?" + url.Values{"file_id": {fileID}}.Encode()}
}

// CheckRequest reports what a file request lacks or holds that the files API has no place for: files
// expire as the API decides; an upload needs the file's bytes; a list takes all files at once; get,
// content and delete need a file id; and the fields an operation has none for.
func (codec) CheckRequest(r *neutral.FileRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	if r.ExpiresAt != 0 {
		d.Add(wire.Unrep("field_unrepresentable", "expires_at", wire.ImpactRemovesSetting, "MiniMax files expire as the API decides"))
	}
	if r.ExpiresAfter != nil {
		d.Add(wire.Unrep("field_unrepresentable", "expires_after", wire.ImpactRemovesSetting, "MiniMax files expire as the API decides"))
	}
	skip := []string{"extra", "expires_at", "expires_after"}
	needID := func() {
		if r.ID == "" {
			d.Add(wire.Issue{Code: "file_id_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "id",
				Message: fmt.Sprintf("%s of a file needs its id", r.Operation)})
		}
	}
	switch r.Operation {
	case neutral.OpCreate:
		if r.File == nil || r.File.Data == nil {
			d.Add(wire.Issue{Code: "file_bytes_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "file",
				Message: "an upload takes the file's bytes"})
		} else {
			wire.UnsentMedia(d, func() string { return "file" }, "a MiniMax upload", r.File, "data", "mime_type", "filename")
		}
		wire.UnsentFields(d, "a MiniMax upload", r, []string{"operation", "file", "purpose"}, skip...)
	case neutral.OpList:
		if r.Page != nil {
			d.Add(wire.Unrep("field_unrepresentable", "page", wire.ImpactRemovesSetting, "MiniMax lists all files at once"))
		}
		wire.UnsentFields(d, "a MiniMax file list", r, []string{"operation", "purpose", "page"}, skip...)
		unsentExtra(d, r.Extra)
	case neutral.OpGet, neutral.OpContent:
		needID()
		wire.UnsentFields(d, "a MiniMax file "+string(r.Operation), r, []string{"operation", "id"}, skip...)
		unsentExtra(d, r.Extra)
	case neutral.OpDelete:
		needID()
		wire.UnsentFields(d, "a MiniMax file delete", r, []string{"operation", "id", "purpose"}, skip...)
	default:
		d.Add(wire.Issue{Code: "operation_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("the files API has no %q operation", r.Operation)})
	}
}

// unsentExtra reports the codec's own Extra fields of a request that has no body (a GET): it has no place
// for them.
func unsentExtra(d *wire.Diagnosis, x neutral.Extra) {
	for _, k := range mediawire.SortedKeys(mediawire.Wire(x, Name)) {
		p := "extra[" + Name + "][" + k + "]"
		d.Add(wire.Unrep("field_unrepresentable", p, wire.ImpactRemovesSetting, "a MiniMax GET request has no body for %s", k))
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.FileRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	needID := func() error {
		if r.ID == "" {
			return fmt.Errorf("%s: %s needs a file id", Name, r.Operation)
		}
		return nil
	}
	switch r.Operation {
	case neutral.OpCreate:
		if r.File == nil || r.File.Data == nil {
			return nil, fmt.Errorf("%s: an upload takes the file's bytes", Name)
		}
		var f form.Form
		f.Add("purpose", r.Purpose)
		f.AddFile("file", mediawire.FileName(*r.File, "file"), r.File.MIMEType, r.File.Data)
		x := mediawire.Wire(r.Extra, Name)
		for _, k := range mediawire.SortedKeys(x) {
			f.Add(k, mediawire.FormValue(x[k]))
		}
		body, ct, err := f.Encode()
		if err != nil {
			return nil, err
		}
		return &wire.Outbound{Method: http.MethodPost, Path: UploadPath, Headers: http.Header{"Content-Type": {ct}}, Body: body}, nil
	case neutral.OpList:
		if r.Purpose == "" {
			return &wire.Outbound{Method: http.MethodGet, Path: ListPath}, nil
		}
		return &wire.Outbound{Method: http.MethodGet, Path: ListPath + "?" + url.Values{"purpose": {r.Purpose}}.Encode()}, nil
	case neutral.OpGet:
		return get(RetrievePath, r.ID), needID()
	case neutral.OpContent:
		return get(ContentPath, r.ID), needID()
	case neutral.OpDelete:
		if err := needID(); err != nil {
			return nil, err
		}
		var b wirejson.Builder
		b.Set("file_id", id(r.ID))
		b.Set("purpose", r.Purpose)
		b.Merge(mediawire.Wire(r.Extra, Name))
		return &wire.Outbound{Method: http.MethodPost, Path: DeletePath, Headers: wire.JSONHeader(),
			Body: body.Bytes(b.Bytes())}, nil
	}
	return nil, fmt.Errorf("%s: no %q operation", Name, r.Operation)
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.FileRequest, error) {
	p, raw, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	q, err := url.ParseQuery(raw)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.FileRequest{}
	switch p {
	case UploadPath:
		r.Operation = neutral.OpCreate
		parts, err := form.Scan(nil, w.Headers.Get("Content-Type"), w.Body, form.Options{})
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", Name, err)
		}
		for i := range parts {
			x := &parts[i]
			switch {
			case x.Is("file") && x.File():
				r.File = &neutral.Media{MIMEType: string(x.ContentType), Data: x.Value, Filename: x.BaseName()}
				continue
			case x.File():
				return nil, fmt.Errorf("%s request: unexpected file field %q", Name, x.Name)
			}
			v, err := x.Text()
			if err != nil {
				return nil, fmt.Errorf("%s request: %w", Name, err)
			}
			if x.Is("purpose") {
				r.Purpose = v
			} else {
				r.Extra.Set(Name, string(x.Name), mediawire.FormJSON(v))
			}
		}
	case ListPath:
		r.Operation, r.Purpose = neutral.OpList, q.Get("purpose")
	case RetrievePath:
		r.Operation, r.ID = neutral.OpGet, q.Get("file_id")
	case ContentPath:
		r.Operation, r.ID = neutral.OpContent, q.Get("file_id")
	case DeletePath:
		o, err := wirejson.Parse(w.Body)
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", Name, err)
		}
		raw, _ := o.TakeRaw("file_id")
		r.Operation, r.ID, r.Purpose = neutral.OpDelete, readID(raw), o.String("purpose")
		mediawire.Keep(&r.Extra, Name, o.Rest())
	default:
		return nil, fmt.Errorf("%s: not a files path: %s", Name, w.Path)
	}
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return wire.Peek{}, nil }

// EncodeContent is the download of a file: index is 0, the file itself.
func (codec) EncodeContent(fileID string, index int) *wire.Outbound {
	return get(ContentPath, fileID)
}

func (codec) DecodeContent(w *wire.Inbound) (string, int, bool) {
	p, raw, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	q, err := url.ParseQuery(raw)
	if p != ContentPath || err != nil || q.Get("file_id") == "" {
		return "", 0, false
	}
	return q.Get("file_id"), 0, true
}

func readFile(raw json.RawMessage) (neutral.File, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.File{}, err
	}
	idRaw, _ := o.TakeRaw("file_id")
	f := neutral.File{ID: readID(idRaw), Filename: o.String("filename"), Purpose: o.String("purpose"), URL: o.String("download_url")}
	if json.Unmarshal(idRaw, new(string)) == nil {
		mediawire.SetMark(&f.Extra, Name, "id", "string")
	}
	var n int64
	if ok, err := o.Take("bytes", &n); err != nil {
		return f, err
	} else if ok {
		f.Bytes = &n
	}
	if _, err := o.Take("created_at", &f.CreatedAt); err != nil {
		return f, err
	}
	mediawire.Keep(&f.Extra, Name, o.Rest())
	return f, nil
}

func writeFile(f neutral.File) json.RawMessage {
	var b wirejson.Builder
	if mediawire.Mark(f.Extra, Name, "id") == "string" {
		b.Set("file_id", f.ID)
	} else {
		b.Set("file_id", id(f.ID))
	}
	if f.Bytes != nil {
		b.Set("bytes", *f.Bytes)
	}
	if f.CreatedAt != 0 {
		b.Set("created_at", f.CreatedAt)
	}
	if f.Filename != "" {
		b.Set("filename", f.Filename)
	}
	if f.Purpose != "" {
		b.Set("purpose", f.Purpose)
	}
	if f.URL != "" {
		b.Set("download_url", f.URL)
	}
	b.Merge(mediawire.Wire(f.Extra, Name))
	return b.Bytes()
}

// DecodeResponse reads a file ({"file"}), a list ({"files"}), a deletion ({"file_id"}) or, for an answer
// that is not JSON, the file's bytes.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.FileResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	if ct := w.ContentType(); ct != "application/json" && ct != "" {
		return &neutral.FileResponse{Content: &neutral.Media{MIMEType: w.Headers.Get("Content-Type"), Data: w.Body}, Origin: Name}, nil
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if e := mmwire.Failed(Name, w.Status, o["base_resp"]); e != nil {
		return nil, e
	}
	r := &neutral.FileResponse{Origin: Name}
	switch {
	case o["file"] != nil:
		raw, _ := o.TakeRaw("file")
		f, err := readFile(raw)
		if err != nil {
			return nil, fmt.Errorf("file: %w", err)
		}
		r.Files = []neutral.File{f}
	case o["files"] != nil:
		var list []json.RawMessage
		if _, err := o.Take("files", &list); err != nil {
			return nil, err
		}
		r.Files = []neutral.File{}
		for _, raw := range list {
			f, err := readFile(raw)
			if err != nil {
				return nil, fmt.Errorf("files: %w", err)
			}
			r.Files = append(r.Files, f)
		}
		mediawire.SetMark(&r.Extra, Name, "form", "list")
	case o["file_id"] != nil:
		raw, _ := o.TakeRaw("file_id")
		r.Deleted, r.Files = true, []neutral.File{{ID: readID(raw)}}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) EncodeResponse(r *neutral.FileResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if r.Content != nil {
		ct := r.Content.MIMEType
		if ct == "" {
			ct = "application/octet-stream"
		}
		return &wire.Response{Status: 200, Headers: http.Header{"Content-Type": {ct}}, Body: r.Content.Data}, nil
	}
	var b wirejson.Builder
	switch {
	case r.Deleted && len(r.Files) > 0:
		b.Set("file_id", id(r.Files[0].ID))
	case mediawire.Mark(r.Extra, Name, "form") == "list" || len(r.Files) != 1:
		list := []json.RawMessage{}
		for _, f := range r.Files {
			list = append(list, writeFile(f))
		}
		b.Set("files", list)
	default:
		b.Set("file", writeFile(r.Files[0]))
	}
	x := mediawire.Wire(r.Extra, Name)
	if _, ok := x["base_resp"]; !ok {
		b.Set("base_resp", mmwire.Base{StatusMsg: "success"})
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeBase(Name, e) }
