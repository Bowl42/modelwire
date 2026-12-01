package dialect

import (
	"fmt"
	"io"
	"strings"

	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patchcore"
	"github.com/Bowl42/modelwire/patch"
)

// PatchBody applies a patch to a response body of the dialect (patch.Patch.Body calls it).
func (a *API[Req, Resp, E]) PatchBody(dst, body []byte, p *patch.Patch) ([]byte, error) {
	if a.bodies == nil {
		return nil, unsupported(a.info.name, "patching responses")
	}
	return a.bodies.PatchBody(dst, body, p, nil)
}

// PatchRequest applies a patch to a request body of the dialect (patch.Patch.Request calls it), given
// the body's Content-Type: in a JSON body the top-level model member takes the patch's model where the
// body has one, and the edits of kind patch.Request change the top-level object; in a multipart/form-data
// body the model field's value takes it (patchForm). The result is spliced: what the patch does not
// change is the body's own bytes, not copied, and body is never written. A body naming model twice is
// refused, as Inbound refuses it; so is an object naming twice a member that Set, SetIfAbsent or Replace
// edits (a reader may take the one not edited), a body without a member the patch requires (patch.Require),
// and one naming twice a member it captures (patch.Capture), whose values the result gives back.
func (a *API[Req, Resp, E]) PatchRequest(contentType string, body []byte, pp *patch.Patch) (*patch.Spliced, error) {
	p := patchcore.Of(pp)
	if err := p.Err(); err != nil {
		return nil, err
	}
	if form.IsMultipart(contentType) {
		return a.patchForm(contentType, body, p)
	}
	start := int64(jsonscan.SkipSpace(body, 0))
	if start >= int64(len(body)) || body[start] != '{' {
		return nil, fmt.Errorf("%s: the request body is not a JSON object: %w", a.info.name, jsonscan.ErrSyntax)
	}
	out, changes, captured, err := patchRequestJSON(a.info.name, reqSrc{b: body}, p, start)
	if err != nil {
		return nil, err
	}
	return patchcore.Spliced(out, changes, captured).(*patch.Spliced), nil
}

// PatchRequestAt applies a patch to a request body of the dialect read through src, its size bytes from
// offset 0 (patch.Patch.RequestAt calls it), as PatchRequest applies it to one in memory, with the same
// rules and refusals. The body is never held: its top level is scanned once through a 64 KB window, each
// value skipped as it streams by (an assistant message's reasoning is read where EchoReasoning needs it),
// and the result is spliced from spans of src, read from it whenever the result is read, around the bytes
// the patch writes. A multipart/form-data body is an error wrapping errors.ErrUnsupported.
func (a *API[Req, Resp, E]) PatchRequestAt(contentType string, src io.ReaderAt, size int64, pp *patch.Patch) (*patch.Spliced, error) {
	p := patchcore.Of(pp)
	if err := p.Err(); err != nil {
		return nil, err
	}
	if form.IsMultipart(contentType) {
		return nil, unsupported(a.info.name, "patching a multipart body read through an io.ReaderAt")
	}
	w := jsonscan.NewWindow(src, size)
	defer w.Release()
	start, err := w.SkipSpace(0)
	if err != nil {
		return nil, fmt.Errorf("%s: reading the request body: %w", a.info.name, err)
	}
	if c, err := w.Byte(start); err != nil || c != '{' {
		if err == nil {
			err = jsonscan.ErrSyntax
		}
		return nil, fmt.Errorf("%s: the request body is not a JSON object: %w", a.info.name, err)
	}
	out, changes, captured, err := patchRequestJSON(a.info.name, reqSrc{w: w, src: src, size: size}, p, start)
	if err != nil {
		return nil, err
	}
	return patchcore.Spliced(out, changes, captured).(*patch.Spliced), nil
}

var assistantRole = []byte(`"assistant"`)

// patchForm swaps the model of a multipart/form-data body: the body's bytes up to the model field's
// value, the patch's model, the body's bytes after it; the rest is byte-identical. The body is validated
// as form.Scan validates it (a field other than model may repeat: the dialect's decoder rules on it).
// Edits of kind patch.Request are refused (a form's fields are not JSON members).
func (a *API[Req, Resp, E]) patchForm(contentType string, body []byte, p *patchcore.Compiled) (*patch.Spliced, error) {
	if p != nil && p.Request != nil {
		return nil, fmt.Errorf("%s: a multipart body takes no member edits, only the model", a.info.name)
	}
	captured, err := a.formReads(contentType, body, p)
	if err != nil {
		return nil, err
	}
	id := p.ModelID()
	if id == "" {
		return patchcore.Spliced(ibody.Bytes(body), nil, captured).(*patch.Spliced), nil
	}
	value := []byte(id)
	if q := p.QuotedModel(); len(q) == len(id)+2 {
		value = q[1 : len(q)-1] // the id needs no escape in JSON: the quoted form holds its bytes
	}
	out, found, err := form.ReplaceValue(contentType, body, "model", value, form.Limits{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", a.info.name, err)
	}
	if !found {
		return patchcore.Spliced(ibody.Bytes(body), nil, captured).(*patch.Spliced), nil
	}
	return patchcore.Spliced(out, []patch.Change{{Op: "model", Path: "model", After: p.QuotedModel()}}, captured).(*patch.Spliced), nil
}

// formReads reads what the patch requires and captures of a multipart/form-data body, as of a JSON
// body's top level: each a field, named once; a captured field's value is its bytes in the body.
func (a *API[Req, Resp, E]) formReads(contentType string, body []byte, p *patchcore.Compiled) (*[]patchcore.Captured, error) {
	if p == nil || len(p.Requires) == 0 && len(p.Captures) == 0 {
		return nil, nil
	}
	var buf [16]form.Part
	parts, err := form.ScanAny(buf[:0], contentType, body, form.Limits{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", a.info.name, err)
	}
	field := func(name string) (*form.Part, error) {
		var at *form.Part
		for i := range parts {
			if parts[i].Is(name) {
				if at != nil {
					return nil, fmt.Errorf("%s: the body names %s twice", a.info.name, name)
				}
				at = &parts[i]
			}
		}
		return at, nil
	}
	for _, name := range p.Requires {
		f, err := field(name)
		if err != nil {
			return nil, err
		}
		if f == nil {
			return nil, fmt.Errorf("%s: the body names no %s", a.info.name, name)
		}
	}
	var captured []patchcore.Captured
	for _, name := range p.Captures {
		f, err := field(name)
		if err != nil {
			return nil, err
		}
		if f != nil {
			captured = append(captured, patchcore.Captured{Name: name, Value: f.Value})
		}
	}
	if captured == nil {
		return nil, nil
	}
	return &captured, nil
}

var comma, colon = []byte(","), []byte(":")

var reasoningContentKey = []byte(`"reasoning_content":`)

// detailsText is the text of the reasoning.text blocks of a reasoning_details array, in order; blocks of
// other types (encrypted reasoning, a summary) are not reasoning text.
func detailsText(details []byte) string {
	var b strings.Builder
	var arr, blk jsonscan.Cursor
	at := jsonscan.SkipSpace(details, 0)
	if at >= len(details) || details[at] != '[' {
		return ""
	}
	arr.Reset(details, at)
	for {
		_, bs, ok := arr.Next()
		if !ok {
			return b.String()
		}
		if details[bs] != '{' {
			arr.Skip()
			continue
		}
		isText := false
		var text []byte
		blk.Reset(details, bs)
		for {
			k, vs, ok := blk.Next()
			if !ok {
				break
			}
			v := details[vs:blk.Skip()]
			switch {
			case jsonscan.Is(k, "type"):
				isText = string(v) == `"reasoning.text"`
			case jsonscan.Is(k, "text"):
				text = v
			}
		}
		arr.Past(blk.End())
		if isText && text != nil {
			if t, ok := jsonscan.String(text); ok {
				b.WriteString(t)
			}
		}
	}
}
