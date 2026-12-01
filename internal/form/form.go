// Package form reads and writes multipart/form-data bodies (RFC 7578 over RFC 2046 §5.1.1).
//
// Scan reads a body the caller holds whole, with full validation and without copying it: a part's value
// is a subslice of the body. Form encodes one as a body.Body: the delimiters and headers are bytes it
// makes, the files' bytes are segments of their own, not copied.
//
// Scan is stricter than mime/multipart, never more lenient: on a body mime/multipart reads, Scan reads the
// same parts with the same names, file names, content types and bytes, or refuses it with one of the
// errors below; a body mime/multipart refuses, Scan refuses. The refusals mime/multipart does not make:
//
//   - line breaks that are a bare LF (in delimiter lines, in headers, before a delimiter in the
//     preamble), and a preamble line that starts with the boundary but is not a delimiter line;
//   - header continuation lines (obsolete folding), a space before a header's colon, a header block
//     over the limits (8 KB and 32 lines per part by default), more parts than the limit (1000);
//   - a part without Content-Disposition, one that is not form-data or names no field (or an empty
//     one), Content-Disposition, Content-Type or Content-Transfer-Encoding given twice;
//   - Content-Disposition parameters mime.ParseMediaType reads leniently: whitespace other than space
//     and tab, a trailing semicolon, a parameter given twice (even with the same value), RFC 2231
//     continuations and any starred parameter but filename*, a filename* that does not decode
//     (a charset other than UTF-8 or US-ASCII, a bad percent escape);
//   - Content-Transfer-Encoding other than 7bit, 8bit or binary (RFC 7578 §4.7: mime/multipart decodes
//     quoted-printable and passes any other through undecoded);
//   - a field name the codec does not declare repeatable given twice (Options.Repeatable);
//   - a body that ends without its close delimiter (an error wrapping wire.ErrTruncated): mime/multipart
//     refuses most, but reads one that ends inside a part's header lines as a last part with no body. A
//     close delimiter followed by nothing (no CRLF) is read by both.
package form

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"
)

// The errors Scan wraps, by kind of refusal. A body that ends before its close delimiter is an error
// wrapping wire.ErrTruncated and io.ErrUnexpectedEOF.
var (
	// ErrNotForm: the Content-Type is not multipart/form-data with a valid boundary.
	ErrNotForm = errors.New("not a multipart/form-data body")
	// ErrSyntax: the body breaks RFC 2046's grammar (or the stricter subset Scan reads).
	ErrSyntax = errors.New("malformed multipart body")
	// ErrLimit: a part's headers, or the number of parts, are over the limits.
	ErrLimit = errors.New("multipart body over the limits")
	// ErrDisposition: a part's Content-Disposition is missing, not form-data, names no field, or does
	// not parse.
	ErrDisposition = errors.New("bad Content-Disposition")
	// ErrEncoding: a part has a Content-Transfer-Encoding other than 7bit, 8bit or binary.
	ErrEncoding = errors.New("unsupported Content-Transfer-Encoding")
	// ErrDuplicate: a field the codec does not declare repeatable is given twice.
	ErrDuplicate = errors.New("form field given twice")
	// ErrText: a value read as text is not UTF-8.
	ErrText = errors.New("form value is not UTF-8")
)

// Limits bound what Scan reads; a zero field takes its default.
type Limits struct {
	// HeaderBytes is the most header bytes a part may have, line breaks included (default 8 KB).
	HeaderBytes int
	// HeaderLines is the most header lines a part may have (default 32).
	HeaderLines int
	// Parts is the most parts a body may have (default 1000).
	Parts int
}

// The default limits.
const (
	DefaultHeaderBytes = 8 << 10
	DefaultHeaderLines = 32
	DefaultParts       = 1000
)

// Options steer Scan.
type Options struct {
	Limits Limits
	// Repeatable are the field names that may be given more than once (timestamp_granularities[],
	// include[], ...); any other name given twice is refused (ErrDuplicate), as a JSON body naming a
	// member twice is.
	Repeatable []string
	// anyRepeats lets every name repeat (ReplaceValue checks its one name itself).
	anyRepeats bool
}

func (o *Options) limits() Limits {
	l := o.Limits
	if l.HeaderBytes <= 0 {
		l.HeaderBytes = DefaultHeaderBytes
	}
	if l.HeaderLines <= 0 {
		l.HeaderLines = DefaultHeaderLines
	}
	if l.Parts <= 0 {
		l.Parts = DefaultParts
	}
	return l
}

func (o *Options) repeatable(name []byte) bool {
	if o.anyRepeats {
		return true
	}
	for _, r := range o.Repeatable {
		if string(name) == r {
			return true
		}
	}
	return false
}

// Part is one part of a form, read by Scan. Its byte slices are the body's memory (subslices; a quoted
// name or file name with backslash escapes, and a decoded filename*, are copies): the body must not
// change while they are used.
type Part struct {
	// Name is the field's name: Content-Disposition's name parameter, unquoted. Never empty.
	Name []byte
	// Filename is the file name the part gives (filename*, RFC 5987, decoded, else filename), as given:
	// a receiver must not use a directory path in it (RFC 7578 §4.2), nor trust it; decoders keep
	// BaseName. Nil when none.
	Filename []byte
	// ContentType is the part's Content-Type, as given; nil when absent.
	ContentType []byte
	// Value is the part's bytes: body[Start:End].
	Value      []byte
	Start, End int
	// shared: the part has no body line at all, its header block's blank line is the line break before
	// the next delimiter (Value is empty; a value spliced in must bring its own line break)
	shared bool
}

// Is reports whether the part's name is name.
func (p *Part) Is(name string) bool { return string(p.Name) == name }

// BaseName is the file name with any directory path dropped (its last element, as mime/multipart's
// Part.FileName gives it): what a decoder keeps, so that a client's path is never forwarded upstream.
// Empty when the part gives no file name.
func (p *Part) BaseName() string {
	if len(p.Filename) == 0 {
		return ""
	}
	return filepath.Base(string(p.Filename))
}

// File reports whether the part is a file: it gives a file name or a Content-Type.
func (p *Part) File() bool { return len(p.Filename) > 0 || len(p.ContentType) > 0 }

// Text is the value as text, copied; a value that is not UTF-8 is an error wrapping ErrText.
func (p *Part) Text() (string, error) {
	if !utf8.Valid(p.Value) {
		return "", fmt.Errorf("form: %s: %w", p.Name, ErrText)
	}
	return string(p.Value), nil
}

// IsMultipart reports whether a Content-Type is multipart/form-data (with or without a valid
// boundary).
func IsMultipart(contentType string) bool {
	t, _, ok := mediaType(contentType)
	return ok && eqFold(t, "multipart/form-data")
}

// Boundary is the boundary of a multipart/form-data Content-Type: 1–70 characters of RFC 2046's bchars,
// not ending in a space. Anything else is an error wrapping ErrNotForm. The result shares memory with
// contentType unless the parameter is quoted with escapes.
func Boundary(contentType string) (string, error) {
	t, rest, ok := mediaType(contentType)
	if !ok || !eqFold(t, "multipart/form-data") {
		return "", fmt.Errorf("form: %w: %.100q", ErrNotForm, contentType)
	}
	var b string
	found := false
	err := params(rest, func(name, value string, quoted bool) error {
		if eqFold(name, "boundary") {
			found = true
			b = unquote(value, quoted)
		}
		return nil
	})
	switch {
	case err != nil:
		return "", fmt.Errorf("form: %w: %w", ErrNotForm, err)
	case !found:
		return "", fmt.Errorf("form: %w: no boundary: %.100q", ErrNotForm, contentType)
	case !validBoundary(b):
		return "", fmt.Errorf("form: %w: the boundary is not 1–70 bchars: %.100q", ErrNotForm, b)
	}
	return b, nil
}

func validBoundary(b string) bool {
	if len(b) == 0 || len(b) > 70 || b[len(b)-1] == ' ' {
		return false
	}
	for i := 0; i < len(b); i++ {
		if !isBChar(b[i]) {
			return false
		}
	}
	return true
}

// isBChar: RFC 2046 bchars: DIGIT / ALPHA / "'" / "(" / ")" / "+" / "_" / "," / "-" / "." / "/" / ":" /
// "=" / "?" / " ".
func isBChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	switch c {
	case '\'', '(', ')', '+', '_', ',', '-', '.', '/', ':', '=', '?', ' ':
		return true
	}
	return false
}

// ScanAny is Scan letting every field name repeat: for a caller that checks the names it reads itself.
func ScanAny(dst []Part, contentType string, b []byte, lim Limits) ([]Part, error) {
	return Scan(dst, contentType, b, Options{Limits: lim, anyRepeats: true})
}

// maxDelimiter is the longest delimiter: CRLF "--" and 70 bchars.
const maxDelimiter = 4 + 70

// Scan reads a multipart/form-data body given its Content-Type and appends its parts, in order, to dst
// (a buffer the caller may reuse; give nil otherwise). It validates the whole body before it returns
// (see the package documentation for what it refuses beyond mime/multipart): a delimiter is
// CRLF "--" boundary (or "--" boundary at the body's start), transport padding (spaces and tabs) and a
// CRLF; the close delimiter, "--" boundary "--" and padding, is required and followed by a CRLF or the end
// of the body; the preamble and epilogue are ignored. A run of "--" boundary at a line start that is
// followed by anything but padding, a line break or "--" is content (another, longer boundary-like
// word); one followed by those must be a delimiter. Nothing is copied: values are subslices of body.
func Scan(dst []Part, contentType string, body []byte, o Options) ([]Part, error) {
	b, err := Boundary(contentType)
	if err != nil {
		return dst, err
	}
	s := scanner{body: body, lim: o.limits(), n: 4 + len(b)}
	copy(s.d[:], "\r\n--")
	copy(s.d[4:], b)
	first := len(dst)
	var names map[string]struct{} // the names so far, once there are many
	at, closed, err := s.first()
	for err == nil && !closed {
		if len(dst)-first >= s.lim.Parts {
			return dst, fmt.Errorf("form: %w: more than %d parts", ErrLimit, s.lim.Parts)
		}
		var p Part
		p, at, closed, err = s.part(at)
		if err != nil {
			break
		}
		if !o.repeatable(p.Name) {
			// a linear search over a few names, a set over many
			seen := false
			switch ps := dst[first:]; {
			case len(ps) < 32:
				for i := range ps {
					if bytes.Equal(ps[i].Name, p.Name) {
						seen = true
					}
				}
			default:
				if names == nil {
					names = make(map[string]struct{}, 2*len(ps))
					for i := range ps {
						names[string(ps[i].Name)] = struct{}{}
					}
				}
				_, seen = names[string(p.Name)]
			}
			if seen {
				return dst, fmt.Errorf("form: %w: %q", ErrDuplicate, p.Name)
			}
		}
		if names != nil {
			names[string(p.Name)] = struct{}{}
		}
		dst = append(dst, p)
	}
	return dst, err
}

type scanner struct {
	body []byte
	d    [maxDelimiter]byte // d[:n] is the delimiter: CRLF "--" boundary
	n    int
	lim  Limits
}

// delim is CRLF "--" boundary.
func (s *scanner) delim() []byte { return s.d[:s.n] }

func truncated() error {
	return fmt.Errorf("form: %w: no close delimiter: %w", wire.ErrTruncated, io.ErrUnexpectedEOF)
}

func syntax(at int, format string, a ...any) error {
	return fmt.Errorf("form: %w at byte %d: %s", ErrSyntax, at, fmt.Sprintf(format, a...))
}

// candidate classifies the bytes after a "--" boundary run that starts a line at i (end: where the run
// ends): content (not a delimiter: another word), or a delimiter or close delimiter whose line ends at
// next; a run that must be a delimiter and is not is an error.
func (s *scanner) candidate(i, end int) (content, closed bool, next int, err error) {
	body := s.body
	if end == len(body) {
		return false, false, 0, truncated()
	}
	c := body[end]
	switch {
	case c == '-' && end+1 < len(body) && body[end+1] == '-':
		closed = true
		end += 2
	case c == '-' && end+1 == len(body):
		// "--" boundary "-" at the end: mime/multipart reads it as content of a part cut short
		return false, false, 0, truncated()
	case c != ' ' && c != '\t' && c != '\r' && c != '\n':
		return true, false, 0, nil
	}
	for end < len(body) && (body[end] == ' ' || body[end] == '\t') {
		end++
	}
	switch {
	case end+1 < len(body) && body[end] == '\r' && body[end+1] == '\n':
		return false, closed, end + 2, nil
	case closed && end == len(body):
		return false, true, end, nil
	case end == len(body):
		return false, false, 0, truncated()
	}
	return false, false, 0, syntax(i, "a delimiter line that does not end in padding and CRLF")
}

// first finds the first delimiter, past the preamble: where the first part's headers start, or closed
// for a body of no parts.
func (s *scanner) first() (at int, closed bool, err error) {
	body, dash := s.body, s.delim()[2:]
	if bytes.HasPrefix(body, dash) {
		content, closed, next, err := s.candidate(0, len(dash))
		if err != nil || !content {
			return next, closed, err
		}
	}
	// the preamble: every line start is looked at, so that a delimiter after a bare LF (which
	// mime/multipart reads) is refused rather than read past
	lf := s.delim()[1:] // LF "--" boundary
	from := 0
	for {
		j := bytes.Index(body[from:], lf)
		if j < 0 {
			return 0, false, truncated()
		}
		j += from
		content, closed, next, err := s.candidate(j+1, j+len(lf))
		switch {
		case err != nil:
			return 0, false, err
		case content:
			from = j + len(lf)
			continue
		case j == 0 || body[j-1] != '\r':
			return 0, false, syntax(j+1, "a delimiter after a bare LF")
		}
		return next, closed, nil
	}
}

// part reads the part whose headers start at at: its headers, then its value up to the next delimiter.
// It returns where the next part's headers start, or closed after the close delimiter.
func (s *scanner) part(at int) (p Part, next int, closed bool, err error) {
	body := s.body
	var disp, ctype, cte []byte
	lines, start := 0, at
	for {
		if at+1 < len(body) && body[at] == '\r' && body[at+1] == '\n' {
			at += 2 // the blank line that ends the headers
			break
		}
		if lines == s.lim.HeaderLines {
			return p, 0, false, fmt.Errorf("form: %w: a part has more than %d header lines", ErrLimit, s.lim.HeaderLines)
		}
		room := min(len(body), start+s.lim.HeaderBytes)
		e := bytes.Index(body[at:room], crlf)
		if e < 0 {
			if room < len(body) {
				return p, 0, false, fmt.Errorf("form: %w: a part has more than %d header bytes", ErrLimit, s.lim.HeaderBytes)
			}
			return p, 0, false, truncated()
		}
		line := body[at : at+e]
		name, value, err := headerLine(line, at)
		if err != nil {
			return p, 0, false, err
		}
		var slot *[]byte
		switch {
		case eqFold(name, "content-disposition"):
			slot = &disp
		case eqFold(name, "content-type"):
			slot = &ctype
		case eqFold(name, "content-transfer-encoding"):
			slot = &cte
		}
		if slot != nil {
			if *slot != nil {
				return p, 0, false, syntax(at, "%s given twice", name)
			}
			*slot = value
		}
		lines++
		at += e + 2
	}
	if cte != nil && !eqFold(cte, "7bit") && !eqFold(cte, "8bit") && !eqFold(cte, "binary") {
		return p, 0, false, fmt.Errorf("form: %w: %q", ErrEncoding, cte)
	}
	if err := disposition(&p, disp); err != nil {
		return p, 0, false, err
	}
	if ctype != nil {
		p.ContentType = ctype
	}
	// the value runs to the next delimiter; the blank line's CRLF may be the delimiter's (a part with
	// no body)
	from := at - 2
	for {
		delim := s.delim()
		j := bytes.Index(body[from:], delim)
		if j < 0 {
			return p, 0, false, truncated()
		}
		j += from
		content, closed, nx, err := s.candidate(j+2, j+len(delim))
		if err != nil {
			return p, 0, false, err
		}
		if content {
			from = j + len(delim)
			continue
		}
		p.Start, p.End = at, j
		if j < at {
			p.End, p.shared = at, true
		}
		p.Value = body[p.Start:p.End]
		return p, nx, closed, nil
	}
}

var crlf = []byte("\r\n")

// headerLine splits a header line into its name and value: name is a token followed by a colon at once,
// value has its leading and trailing spaces and tabs trimmed and holds only tabs, spaces, visible ASCII
// and bytes from 0x80 (what net/textproto takes, less obsolete folding and stray CRs).
func headerLine(line []byte, at int) (name, value []byte, err error) {
	colon := bytes.IndexByte(line, ':')
	if colon <= 0 {
		return nil, nil, syntax(at, "a header line without a name and a colon")
	}
	name = line[:colon]
	for _, c := range name {
		if !isHeaderNameChar(c) {
			return nil, nil, syntax(at, "a header name with %q", c)
		}
	}
	value = line[colon+1:]
	for _, c := range value {
		if c != '\t' && (c < 0x20 || c == 0x7f) {
			return nil, nil, syntax(at, "a header value with %q", c)
		}
	}
	return name, trimOWS(value), nil
}

// isHeaderNameChar: RFC 9110 tchar.
func isHeaderNameChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

func trimOWS[T string | []byte](s T) T {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}

// disposition reads a Content-Disposition: form-data, a name, and a file name where given.
func disposition(p *Part, v []byte) error {
	if v == nil {
		return fmt.Errorf("form: %w: a part has none", ErrDisposition)
	}
	t, rest, ok := mediaType(v)
	if !ok || !eqFold(t, "form-data") {
		return fmt.Errorf("form: %w: %.100q is not form-data", ErrDisposition, v)
	}
	var filename, ext []byte
	err := params(rest, func(name, value []byte, quoted bool) error {
		switch {
		case eqFold(name, "name"):
			p.Name = unquote(value, quoted)
		case eqFold(name, "filename"):
			filename = unquote(value, quoted)
		case eqFold(name, "filename*"):
			ext = unquote(value, quoted)
		case bytes.IndexByte(name, '*') >= 0:
			return fmt.Errorf("the parameter %s (RFC 2231 continuations are not read)", name)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("form: %w: %w", ErrDisposition, err)
	}
	if len(p.Name) == 0 {
		return fmt.Errorf("form: %w: %.100q names no field", ErrDisposition, v)
	}
	if ext != nil {
		d, ok := decodeExt(ext)
		if !ok {
			return fmt.Errorf("form: %w: filename* %.100q does not decode", ErrDisposition, ext)
		}
		filename = d
	}
	p.Filename = filename
	return nil
}

// decodeExt decodes an RFC 5987 ext-value: charset ' language ' value-chars, the charset UTF-8 or
// US-ASCII (as mime.ParseMediaType reads it), the value percent-decoded.
func decodeExt(v []byte) ([]byte, bool) {
	cs, rest, ok := bytes.Cut(v, []byte("'"))
	if !ok {
		return nil, false
	}
	_, rest, ok = bytes.Cut(rest, []byte("'"))
	if !ok || !eqFold(cs, "utf-8") && !eqFold(cs, "us-ascii") {
		return nil, false
	}
	if bytes.IndexByte(rest, '%') < 0 {
		return rest, true
	}
	out := make([]byte, 0, len(rest))
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c != '%' {
			out = append(out, c)
			continue
		}
		if i+2 >= len(rest) || !isHex(rest[i+1]) || !isHex(rest[i+2]) {
			return nil, false
		}
		out = append(out, unhex(rest[i+1])<<4|unhex(rest[i+2]))
		i += 2
	}
	return out, true
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c <= 'F':
		return c - 'A' + 10
	}
	return c - 'a' + 10
}

// mediaType splits a header value into its type (a token, or token "/" token) and the rest (the
// parameters), spaces and tabs around the type trimmed.
func mediaType[T string | []byte](v T) (t, rest T, ok bool) {
	i := 0
	for i < len(v) && (v[i] == ' ' || v[i] == '\t') {
		i++
	}
	j := i
	for j < len(v) && isTokenChar(v[j]) {
		j++
	}
	if j == i {
		return t, rest, false
	}
	if j < len(v) && v[j] == '/' {
		k := j + 1
		for k < len(v) && isTokenChar(v[k]) {
			k++
		}
		if k == j+1 {
			return t, rest, false
		}
		j = k
	}
	t, rest = v[i:j], v[j:]
	return t, rest, true
}

// params reads the parameters after a media type: (OWS ";" OWS token OWS "=" OWS (token / quoted-string))*
// OWS, OWS being spaces and tabs. A parameter given twice, a trailing semicolon or anything else is an
// error. fn gets the name and the value as written (a quoted-string with its quotes).
func params[T string | []byte](v T, fn func(name, value T, quoted bool) error) error {
	var seen [8]T
	nseen := 0
	i := 0
	ows := func() {
		for i < len(v) && (v[i] == ' ' || v[i] == '\t') {
			i++
		}
	}
	for {
		ows()
		if i == len(v) {
			return nil
		}
		if v[i] != ';' {
			return errors.New("parameters do not parse")
		}
		i++
		ows()
		n0 := i
		for i < len(v) && isTokenChar(v[i]) {
			i++
		}
		name := v[n0:i]
		if len(name) == 0 {
			return errors.New("a parameter without a name")
		}
		ows()
		if i == len(v) || v[i] != '=' {
			return errors.New("a parameter without a value")
		}
		i++
		ows()
		v0 := i
		quoted := false
		if i < len(v) && v[i] == '"' {
			quoted = true
			i++
			for {
				if i == len(v) || v[i] == '\r' || v[i] == '\n' {
					return errors.New("a quoted parameter without its closing quote")
				}
				if v[i] == '\\' && i+1 < len(v) && isTSpecial(v[i+1]) {
					i += 2
					continue
				}
				if v[i] == '"' {
					i++
					break
				}
				i++
			}
		} else {
			for i < len(v) && isTokenChar(v[i]) {
				i++
			}
			if i == v0 {
				return errors.New("a parameter without a value")
			}
		}
		for k := range nseen {
			if foldEq(seen[k], name) {
				return errors.New("a parameter given twice")
			}
		}
		if nseen == len(seen) {
			return errors.New("more than 8 parameters")
		}
		seen[nseen] = name
		nseen++
		if err := fn(name, v[v0:i], quoted); err != nil {
			return err
		}
	}
}

// unquote is a parameter value: a token as it is, a quoted-string without its quotes, its escapes (a
// backslash before a tspecial, as mime.ParseMediaType reads them) undone in a copy.
func unquote[T string | []byte](v T, quoted bool) T {
	if !quoted {
		return v
	}
	v = v[1 : len(v)-1]
	esc := false
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' {
			esc = true
			break
		}
	}
	if !esc {
		return v
	}
	out := make([]byte, 0, len(v))
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) && isTSpecial(v[i+1]) {
			i++
		}
		out = append(out, v[i])
	}
	return T(out)
}

// isTokenChar: RFC 2045 token characters, as mime reads them.
func isTokenChar(c byte) bool { return c > 0x20 && c < 0x7f && !isTSpecial(c) }

// isTSpecial: RFC 2045 tspecials.
func isTSpecial(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '@', ',', ';', ':', '\\', '"', '/', '[', ']', '?', '=':
		return true
	}
	return false
}

// foldEq reports whether a and b are equal in ASCII, case aside.
func foldEq[T string | []byte](a, b T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// eqFold reports whether s is ASCII t (lower case) in any case.
func eqFold[T string | []byte](s T, t string) bool {
	if len(s) != len(t) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != t[i] {
			return false
		}
	}
	return true
}

// ReplaceValue is the body b with the value of the field name replaced by value, as segments: b's
// bytes up to the value, value, b's bytes after it (byte-identical elsewhere: the boundary, the
// part's headers and every other part kept). found is false (and segs nil) when the body has no such
// field (out is then empty). The body is validated as Scan validates it, but only name must not repeat (ErrDuplicate): the
// other fields pass through as they are, whatever the codec reading them allows. A value holding the
// body's delimiter is an error. Nothing is copied.
func ReplaceValue(contentType string, b []byte, name string, value []byte, lim Limits) (out body.Body, found bool, err error) {
	var buf [16]Part
	parts, err := Scan(buf[:0], contentType, b, Options{Limits: lim, anyRepeats: true})
	if err != nil {
		return out, false, err
	}
	at := -1
	for i := range parts {
		if parts[i].Is(name) {
			if at >= 0 {
				return out, false, fmt.Errorf("form: %w: %q", ErrDuplicate, name)
			}
			at = i
		}
	}
	if at >= 0 {
		p := &parts[at]
		bnd, _ := Boundary(contentType)
		if p.shared && len(value) == 0 {
			return body.Bytes(b), true, nil
		}
		var d [maxDelimiter]byte
		if bytes.Contains(value, append(append(d[:0], "\r\n--"...), bnd...)) {
			return out, false, fmt.Errorf("form: the new value of %s holds the body's delimiter", name)
		}
		if p.shared {
			return body.New(body.Raw(b[:p.Start]), body.Raw(value), body.Raw(crlf), body.Raw(b[p.End:])), true, nil
		}
		return body.New(body.Raw(b[:p.Start]), body.Raw(value), body.Raw(b[p.End:])), true, nil
	}
	return out, false, nil
}

// ---------------------------------------------------------------- encoding

// Field is one form field to encode: a value, or a file when Filename or ContentType is set.
type Field struct {
	Name        string
	Value       string
	Filename    string
	ContentType string
	Data        []byte
	// Base64 makes a value field of Value followed by the standard base64 of Data (a data: URL, a
	// base64 file field), written as it is read: the encoded text is never held (AddBase64).
	Base64 bool
}

// File reports whether the field is a file upload.
func (f Field) File() bool { return f.Filename != "" || f.ContentType != "" }

// Form is a multipart form's fields, in order, to encode.
type Form []Field

// Add appends a value field.
func (f *Form) Add(name, value string) { *f = append(*f, Field{Name: name, Value: value}) }

// AddBase64 appends a value field holding prefix and then the standard base64 of data (prefix
// "data:audio/wav;base64," for a data: URL, "" for a bare base64 field): the body encodes data as it is
// read, without an encoded copy, and aliases data.
func (f *Form) AddBase64(name, prefix string, data []byte) {
	*f = append(*f, Field{Name: name, Value: prefix, Data: data, Base64: true})
}

// AddFile appends a file field.
func (f *Form) AddFile(name, filename, contentType string, data []byte) {
	*f = append(*f, Field{Name: name, Filename: filename, ContentType: contentType, Data: data})
}

// boundary is the boundary a form is encoded with, so that a body encodes the same every time; a form
// whose content holds it takes the first of boundary-1, boundary-2, ... that it does not hold.
const boundary = "modelwire-form-boundary-7d3c1a9e"

// Encode is the form as a body and its Content-Type. The delimiters, headers and text values are one
// buffer; each file's bytes are a segment of their own, not copied (the body aliases them: they must
// not change while it is read). A file without a Content-Type is application/octet-stream. A name, file
// name or content type holding a line break is an error.
func (f Form) Encode() (body.Body, string, error) {
	b := chooseBoundary(f)
	var head []byte
	n := 0
	for _, x := range f {
		n += len(b) + len(x.Name) + len(x.Filename) + len(x.ContentType) + len(x.Value) + 128
	}
	head = make([]byte, 0, n+len(b)+8)
	type cut struct {
		end  int // head[:end] precedes data
		data []byte
		b64  bool // data is written as its base64
	}
	var cuts []cut
	for _, x := range f {
		for _, s := range []string{x.Name, x.Filename, x.ContentType} {
			if bytesAny(s, "\r\n") {
				return body.Body{}, "", fmt.Errorf("form: field %q: a line break in a header", x.Name)
			}
		}
		head = append(head, "--"...)
		head = append(head, b...)
		head = append(head, "\r\nContent-Disposition: form-data; name=\""...)
		head = appendEscaped(head, x.Name)
		head = append(head, '"')
		if !x.File() {
			head = append(head, "\r\n\r\n"...)
			head = append(head, x.Value...)
			if x.Base64 {
				cuts = append(cuts, cut{len(head), x.Data, true})
			}
			head = append(head, "\r\n"...)
			continue
		}
		head = append(head, "; filename=\""...)
		head = appendEscaped(head, x.Filename)
		head = append(head, "\"\r\nContent-Type: "...)
		ct := x.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		head = append(head, ct...)
		head = append(head, "\r\n\r\n"...)
		cuts = append(cuts, cut{end: len(head), data: x.Data})
		head = append(head, "\r\n"...)
	}
	head = append(head, "--"...)
	head = append(head, b...)
	head = append(head, "--\r\n"...)
	segs := make([]body.Segment, 0, 2*len(cuts)+1)
	last := 0
	for _, c := range cuts {
		data := body.Raw(c.data)
		if c.b64 {
			data = body.Base64(c.data)
		}
		segs = append(segs, body.Raw(head[last:c.end]), data)
		last = c.end
	}
	segs = append(segs, body.Raw(head[last:]))
	return body.New(segs...), "multipart/form-data; boundary=" + b, nil
}

func bytesAny(s, chars string) bool {
	for i := 0; i < len(s); i++ {
		for j := 0; j < len(chars); j++ {
			if s[i] == chars[j] {
				return true
			}
		}
	}
	return false
}

// appendEscaped appends s with backslashes and double quotes escaped, as mime/multipart writes them.
func appendEscaped(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' || s[i] == '"' {
			dst = append(dst, '\\')
		}
		dst = append(dst, s[i])
	}
	return dst
}

// chooseBoundary is the first of boundary, boundary-1, ... that no field's content holds.
func chooseBoundary(f Form) string {
	b := boundary
	for k := 1; holds(f, b); k++ {
		b = fmt.Sprintf("%s-%d", boundary, k)
	}
	return b
}

func holds(f Form, b string) bool {
	d := "--" + b
	for _, x := range f {
		if x.Base64 {
			// base64 has no '-': only the prefix can hold the boundary
			if strings.Contains(x.Value, d) || strings.Contains(x.Name, d) {
				return true
			}
			continue
		}
		if bytes.Contains(x.Data, []byte(d)) || strings.Contains(x.Value, d) || strings.Contains(x.Name, d) || strings.Contains(x.Filename, d) {
			return true
		}
	}
	return false
}
