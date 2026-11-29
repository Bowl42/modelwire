package form

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

const ct = "multipart/form-data; boundary=XyZ"

// crlf turns "\n" into "\r\n", for readable bodies.
func crlfs(s string) []byte { return []byte(strings.ReplaceAll(s, "\n", "\r\n")) }

func TestScanParts(t *testing.T) {
	body := crlfs("preamble --XyZ not a delimiter\n--XyZ  \t\n" +
		"content-disposition: form-data; name=\"model\"\n\nwhisper-1\n" +
		"--XyZ\nContent-Disposition: form-data; name=file; filename=\"a\\\"b.mp3\"\nContent-Type: audio/mpeg\n\n" +
		"--XyZx\n--XyZ-y\n\r\n\nbinary\n" +
		"--XyZ\nContent-Disposition: form-data; name=\"empty\"\n\n" + // no body line at all: the blank line is the delimiter's CRLF
		"--XyZ\nContent-Disposition: form-data; name=\"t\"; filename*=UTF-8''%E2%82%AC.txt\nContent-Transfer-Encoding: binary\n\n\n" +
		"--XyZ-- \nepilogue --XyZ garbage")
	parts, err := Scan(nil, ct, body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ name, filename, ctype, value string }{
		{"model", "", "", "whisper-1"},
		{"file", `a"b.mp3`, "audio/mpeg", "--XyZx\r\n--XyZ-y\r\n\r\r\n\r\nbinary"},
		{"empty", "", "", ""},
		{"t", "€.txt", "", ""},
	}
	if len(parts) != len(want) {
		t.Fatalf("%d parts, want %d", len(parts), len(want))
	}
	for i, w := range want {
		p := parts[i]
		if string(p.Name) != w.name || string(p.Filename) != w.filename || string(p.ContentType) != w.ctype || string(p.Value) != w.value {
			t.Errorf("part %d: %q %q %q %q, want %+v", i, p.Name, p.Filename, p.ContentType, p.Value, w)
		}
		if !bytes.Equal(body[p.Start:p.End], p.Value) {
			t.Errorf("part %d: Value is not body[Start:End]", i)
		}
	}
	if !parts[1].File() || parts[0].File() {
		t.Error("File")
	}
	// values are the body's memory
	if &parts[0].Value[0] != &body[parts[0].Start] {
		t.Error("a value is a copy")
	}
	compareMime(t, "XyZ", body, parts)
}

// TestScanRefusals: each refusal, the error it wraps, and whether mime/multipart reads the body (the
// stricter refusals) or refuses it too.
func TestScanRefusals(t *testing.T) {
	part := "Content-Disposition: form-data; name=\"a\"\n\nv\n"
	cases := []struct {
		name string
		ct   string
		body string
		is   error
		mime bool // mime/multipart reads it
	}{
		{"not a form", "application/json", "{}", ErrNotForm, false},
		{"no boundary", "multipart/form-data", "", ErrNotForm, false},
		{"boundary too long", "multipart/form-data; boundary=" + strings.Repeat("b", 71), "--" + strings.Repeat("b", 71) + "--", ErrNotForm, true},
		{"boundary not bchars", "multipart/form-data; boundary=\"a@b\"", "--a@b--", ErrNotForm, true},
		{"boundary ending in a space", "multipart/form-data; boundary=\"ab \"", "--ab --", ErrNotForm, true},
		{"no close delimiter", ct, "--XyZ\n" + part, wire.ErrTruncated, false},
		{"close cut short", ct, "--XyZ\n" + part + "--XyZ-", wire.ErrTruncated, false},
		{"empty body", ct, "", wire.ErrTruncated, false},
		{"delimiter at the end", ct, "--XyZ\n" + part + "--XyZ", wire.ErrTruncated, false},
		{"bare LF delimiter lines", ct, "--XyZ\n" + part + "--XyZ--\n", ErrSyntax, true}, // made bare below
		{"a delimiter after a bare LF in the preamble", ct, "pre\n--XyZ\n" + part + "--XyZ--", ErrSyntax, true},
		{"a preamble line that starts with the boundary", ct, "--XyZ x\n--XyZ\n" + part + "--XyZ--", ErrSyntax, true},
		{"delimiter with text after padding", ct, "--XyZ\n" + part + "--XyZ x\n" + part + "--XyZ--", ErrSyntax, false},
		{"close with text after it", ct, "--XyZ\n" + part + "--XyZ--x\n", ErrSyntax, false},
		{"folded header", ct, "--XyZ\nContent-Disposition: form-data;\n name=\"a\"\n\nv\n--XyZ--", ErrSyntax, true},
		{"space before a colon", ct, "--XyZ\nContent-Disposition : form-data; name=\"a\"\nContent-Disposition: form-data; name=\"a\"\n\nv\n--XyZ--", ErrSyntax, true},
		{"a header line without a colon", ct, "--XyZ\nnonsense\n\nv\n--XyZ--", ErrSyntax, false},
		{"Content-Disposition twice", ct, "--XyZ\n" + "Content-Disposition: form-data; name=\"a\"\n" + part + "--XyZ--", ErrSyntax, true},
		{"no Content-Disposition", ct, "--XyZ\nContent-Type: text/plain\n\nv\n--XyZ--", ErrDisposition, true},
		{"not form-data", ct, "--XyZ\nContent-Disposition: attachment; name=a\n\nv\n--XyZ--", ErrDisposition, true},
		{"no name", ct, "--XyZ\nContent-Disposition: form-data; filename=a\n\nv\n--XyZ--", ErrDisposition, true},
		{"empty name", ct, "--XyZ\nContent-Disposition: form-data; name=\"\"\n\nv\n--XyZ--", ErrDisposition, true},
		{"a parameter twice", ct, "--XyZ\nContent-Disposition: form-data; name=a; name=a\n\nv\n--XyZ--", ErrDisposition, true},
		{"trailing semicolon", ct, "--XyZ\nContent-Disposition: form-data; name=a;\n\nv\n--XyZ--", ErrDisposition, true},
		{"RFC 2231 continuation", ct, "--XyZ\nContent-Disposition: form-data; name=a; filename*0=x\n\nv\n--XyZ--", ErrDisposition, true},
		{"name*", ct, "--XyZ\nContent-Disposition: form-data; name=a; name*=UTF-8''b\n\nv\n--XyZ--", ErrDisposition, true},
		{"filename* in another charset", ct, "--XyZ\nContent-Disposition: form-data; name=a; filename*=latin1''x\n\nv\n--XyZ--", ErrDisposition, true},
		{"quoted-printable", ct, "--XyZ\nContent-Disposition: form-data; name=a\nContent-Transfer-Encoding: quoted-printable\n\nv=41\n--XyZ--", ErrEncoding, true},
		{"base64", ct, "--XyZ\nContent-Disposition: form-data; name=a\nContent-Transfer-Encoding: base64\n\ndg==\n--XyZ--", ErrEncoding, true},
		{"a name twice", ct, "--XyZ\n" + part + "--XyZ\n" + part + "--XyZ--", ErrDuplicate, true},
		{"header lines over the limit", ct, "--XyZ\n" + strings.Repeat("X-A: 1\n", 32) + part + "--XyZ--", ErrLimit, true},
		{"header bytes over the limit", ct, "--XyZ\nX-A: " + strings.Repeat("a", 8<<10) + "\n" + part + "--XyZ--", ErrLimit, true},
		{"parts over the limit", ct, "--XyZ\n" + strings.Repeat(part+"--XyZ\n", 1000) + "Content-Disposition: form-data; name=\"last\"\n\nv\n--XyZ--", ErrLimit, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := crlfs(c.body)
			if c.name == "bare LF delimiter lines" || c.name == "a delimiter after a bare LF in the preamble" {
				body = []byte(c.body)
			}
			repeat := []string(nil)
			if c.name == "parts over the limit" {
				repeat = []string{"a"}
			}
			_, err := Scan(nil, c.ct, body, Options{Repeatable: repeat})
			if !errors.Is(err, c.is) {
				t.Fatalf("%v, want %v", err, c.is)
			}
			if errors.Is(err, wire.ErrTruncated) && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatal("a truncation does not wrap io.ErrUnexpectedEOF")
			}
			if c.ct == "application/json" || c.ct == "multipart/form-data" {
				return
			}
			b := strings.Trim(strings.TrimPrefix(c.ct, "multipart/form-data; boundary="), `"`)
			_, merr := mimeParts(b, body)
			if (merr == nil) != c.mime {
				t.Fatalf("mime/multipart: %v; the table says it reads it: %v", merr, c.mime)
			}
		})
	}
	// repeatable names may repeat
	body := crlfs("--XyZ\nContent-Disposition: form-data; name=\"a\"\n\n1\n--XyZ\nContent-Disposition: form-data; name=\"a\"\n\n2\n--XyZ--")
	if ps, err := Scan(nil, ct, body, Options{Repeatable: []string{"a"}}); err != nil || len(ps) != 2 {
		t.Fatal(ps, err)
	}
	// limits are configurable
	if _, err := Scan(nil, ct, body, Options{Repeatable: []string{"a"}, Limits: Limits{Parts: 1}}); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

func TestText(t *testing.T) {
	p := Part{Name: []byte("x"), Value: []byte{0xff}}
	if _, err := p.Text(); !errors.Is(err, ErrText) {
		t.Fatal(err)
	}
	p.Value = []byte("héllo")
	if s, err := p.Text(); err != nil || s != "héllo" {
		t.Fatal(s, err)
	}
}

func TestBoundaryAndIsMultipart(t *testing.T) {
	for in, want := range map[string]string{
		"multipart/form-data; boundary=abc":                      "abc",
		"Multipart/Form-Data ;\tBoundary = \"a b'()+_,-./:=?\"":  "a b'()+_,-./:=?",
		"multipart/form-data; charset=utf-8; boundary=\"x\\\"\"": "", // a quote is not a bchar
	} {
		got, err := Boundary(in)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	if !IsMultipart("multipart/form-data") || IsMultipart("application/json") || IsMultipart("") {
		t.Error("IsMultipart")
	}
}

// TestEncode: a form encodes as segments around the files (not copied), reads back with Scan and with
// mime/multipart, and picks another boundary when a file holds the default.
func TestEncode(t *testing.T) {
	file := []byte("RIFF\x00\x01\r\n--" + boundary + "\r\nbinary")
	var f Form
	f.Add("model", "whisper-1")
	f.AddFile("file", `a "q".wav`, "audio/wav", file)
	f.Add("timestamp_granularities[]", "word")
	f.Add("timestamp_granularities[]", "segment")
	b, ctype, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	bnd, err := Boundary(ctype)
	if err != nil || bnd == boundary {
		t.Fatalf("boundary %q, %v: the file holds the default", bnd, err)
	}
	raw := b.Flat()
	if b.Len() != int64(len(raw)) {
		t.Fatal("Len")
	}
	parts, err := Scan(nil, ctype, raw, Options{Repeatable: []string{"timestamp_granularities[]"}})
	if err != nil || len(parts) != 4 {
		t.Fatal(parts, err)
	}
	if !bytes.Equal(parts[1].Value, file) || string(parts[1].Filename) != `a "q".wav` || string(parts[1].ContentType) != "audio/wav" {
		t.Fatalf("%+v", parts[1])
	}
	compareMime(t, bnd, raw, parts)
	// the file is a segment of its own: changing it changes the body
	file[0] = 'X'
	if !bytes.Contains(b.Flat(), []byte("XIFF")) {
		t.Fatal("the file was copied")
	}
	var bad Form
	bad.Add("a\r\nb", "v")
	if _, _, err := bad.Encode(); err == nil {
		t.Fatal("a line break in a name")
	}
}

// TestReplaceValue: the value of one field is replaced; every other byte stays, the boundary too.
func TestReplaceValue(t *testing.T) {
	body := crlfs("--XyZ\nContent-Disposition: form-data; name=\"file\"; filename=a.mp3\n\nAUDIO\n" +
		"--XyZ\nContent-Disposition: form-data; name=\"model\"\n\nwhisper-1\n--XyZ--\n")
	out, found, err := ReplaceValue(ct, body, "model", []byte("gpt-transcribe"), Limits{})
	if err != nil || !found {
		t.Fatal(found, err)
	}
	got := out.Flat()
	if want := bytes.Replace(body, []byte("whisper-1"), []byte("gpt-transcribe"), 1); !bytes.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	body[0] = '!'
	if out.Flat()[0] != '!' {
		t.Fatal("the body was copied")
	}
	body[0] = '-'
	if _, found, err := ReplaceValue(ct, body, "nothing", []byte("x"), Limits{}); found || err != nil {
		t.Fatal(found, err)
	}
	if _, _, err := ReplaceValue(ct, body, "model", []byte("x\r\n--XyZ\r\n"), Limits{}); err == nil {
		t.Fatal("a value holding the delimiter")
	}
	// fields other than the one replaced may repeat (the codec rules on them); that one may not
	rep := crlfs("--XyZ\nContent-Disposition: form-data; name=\"k[]\"\n\n1\n--XyZ\nContent-Disposition: form-data; name=\"k[]\"\n\n2\n" +
		"--XyZ\nContent-Disposition: form-data; name=\"model\"\n\nm1\n--XyZ--")
	if _, found, err := ReplaceValue(ct, rep, "model", []byte("m2"), Limits{}); !found || err != nil {
		t.Fatal(found, err)
	}
	if _, _, err := ReplaceValue(ct, rep, "k[]", []byte("3"), Limits{}); !errors.Is(err, ErrDuplicate) {
		t.Fatal(err)
	}
	// a field without a body line: the new value brings its line break
	empty := crlfs("--XyZ\nContent-Disposition: form-data; name=\"model\"\n\n--XyZ--")
	out, _, err = ReplaceValue(ct, empty, "model", []byte("m"), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	got = out.Flat()
	ps, err := Scan(nil, ct, got, Options{})
	if err != nil || len(ps) != 1 || string(ps[0].Value) != "m" {
		t.Fatalf("%q: %v %v", got, ps, err)
	}
}

func TestScanAllocations(t *testing.T) {
	body := crlfs("--XyZ\nContent-Disposition: form-data; name=\"file\"; filename=\"a.mp3\"\nContent-Type: audio/mpeg\n\n" +
		strings.Repeat("A\r\n--XyZz", 1000) + "\n--XyZ\nContent-Disposition: form-data; name=\"model\"\n\nwhisper-1\n" +
		"--XyZ\nContent-Disposition: form-data; name=\"stream\"\n\ntrue\n--XyZ--\n")
	buf := make([]Part, 0, 8)
	if n := testing.AllocsPerRun(100, func() {
		if _, err := Scan(buf[:0], ct, body, Options{}); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Fatalf("Scan into a buffer: %v allocations; want 0", n)
	}
}

// ---------------------------------------------------------------- equivalence with mime/multipart

type mimePart struct {
	name, filename, ctype string
	data                  []byte
}

// mimeParts reads a body with mime/multipart, as a server would (NextPart, every part read whole).
func mimeParts(boundary string, body []byte) ([]mimePart, error) {
	r := multipart.NewReader(bytes.NewReader(body), boundary)
	var out []mimePart
	for {
		p, err := r.NextPart()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		data, err := io.ReadAll(p)
		if err != nil {
			return out, err
		}
		out = append(out, mimePart{p.FormName(), p.FileName(), p.Header.Get("Content-Type"), data})
	}
}

func compareMime(t testing.TB, boundary string, body []byte, parts []Part) {
	t.Helper()
	ms, err := mimeParts(boundary, body)
	if err != nil {
		t.Fatalf("Scan read a body mime/multipart refuses (%v): %q", err, body)
	}
	if len(ms) != len(parts) {
		t.Fatalf("Scan read %d parts, mime/multipart %d: %q", len(parts), len(ms), body)
	}
	for i, m := range ms {
		p := parts[i]
		fn := string(p.Filename)
		if fn != "" {
			fn = filepath.Base(fn) // what mime/multipart's FileName gives
		}
		if string(p.Name) != m.name || fn != m.filename || string(p.ContentType) != m.ctype || !bytes.Equal(p.Value, m.data) {
			t.Fatalf("part %d: Scan %q %q %q %q, mime/multipart %q %q %q %q; body %q", i, p.Name, fn, p.ContentType, p.Value,
				m.name, m.filename, m.ctype, m.data, body)
		}
	}
}

// refusalClass names the class of a refusal, for the corpus tally.
func refusalClass(err error) string {
	for _, c := range []struct {
		err  error
		name string
	}{{wire.ErrTruncated, "truncated"}, {ErrNotForm, "boundary"}, {ErrLimit, "limits"}, {ErrDisposition, "disposition"},
		{ErrEncoding, "transfer encoding"}, {ErrDuplicate, "duplicate names"}, {ErrSyntax, "syntax"}} {
		if errors.Is(err, c.err) {
			return c.name
		}
	}
	return ""
}

// check is the fuzz property for one input: Scan never reads what mime/multipart refuses, reads what it
// reads the same, and refuses only with one of its errors. It returns the refusal class when Scan is
// stricter, "" otherwise.
func check(t testing.TB, boundary string, body []byte) string {
	ctype := "multipart/form-data; boundary=\"" + boundary + "\""
	if _, err := Boundary(ctype); err != nil {
		return ""
	}
	ms, merr := mimeParts(boundary, body)
	names := make([]string, 0, len(ms))
	for _, m := range ms {
		names = append(names, m.name)
	}
	parts, err := Scan(nil, ctype, body, Options{Repeatable: names})
	if err == nil {
		compareMime(t, boundary, body, parts)
		// duplicates are refused unless declared
		if _, err := Scan(nil, ctype, body, Options{}); err != nil && !errors.Is(err, ErrDuplicate) {
			t.Fatalf("without repeatable names: %v", err)
		}
		return ""
	}
	class := refusalClass(err)
	if class == "" {
		t.Fatalf("Scan refused with an error of no class: %v", err)
	}
	if merr != nil {
		return ""
	}
	return class
}

func seeds() [][2]string {
	b := "XyZ"
	part := "Content-Disposition: form-data; name=\"a\"\r\n\r\nv\r\n"
	return [][2]string{
		{b, "--XyZ\r\n" + part + "--XyZ--\r\n"},
		{b, "--XyZ\r\n" + part + "--XyZ--"},                      // CRLF-less close
		{b, "--XyZ \t\r\n" + part + "--XyZ-- \t\r\nepilogue"},    // padding
		{b, "--XyZ\r\n" + part + "--XyZ\r\n" + part + "--XyZ--"}, // duplicate names
		{b, "pre\r\n--XyZx\r\n--XyZ\r\nContent-Disposition: form-data; name=f; filename=\"x.bin\"\r\nContent-Type: a/b\r\n\r\n\r\n--XyZx--XyZ-\r\n--XyZ--"}, // boundary-like content
		{b, "--XyZ\n" + "Content-Disposition: form-data; name=\"a\"\n\nv\n--XyZ--\n"},                                                                       // bare LF
		{b, "--XyZ\r\nContent-Disposition: form-data;\r\n name=a\r\n\r\nv\r\n--XyZ--"},                                                                      // folding
		{b, "--XyZ\r\nContent-Disposition: form-data; name=a\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n=41\r\n--XyZ--"},
		{b, "--XyZ\r\nContent-Disposition: form-data; name=a; filename*=UTF-8''%41%42\r\n\r\n\r\n--XyZ--"},
		{b, "--XyZ\r\nContent-Disposition: form-data; name=a\r\n\r\n--XyZ--"},
		{b, "\r\n--XyZ\r\n" + part + "--XyZ--"},
		{b, "--XyZ--"},
		{"a b", "--a b\r\n" + part + "--a b--"},
		{b, "--XyZ\r\n" + part + "--XyZ"},
	}
}

// FuzzScan checks Scan against mime/multipart (see check).
func FuzzScan(f *testing.F) {
	for _, s := range seeds() {
		f.Add(s[0], []byte(s[1]))
	}
	f.Fuzz(func(t *testing.T, boundary string, body []byte) {
		check(t, boundary, body)
	})
}

// TestScanCorpusClasses tallies, over a fuzz corpus (FORM_CORPUS: a directory of the fuzzer's inputs,
// such as $(go env GOCACHE)/fuzz/github.com/Bowl42/modelwire/internal/form/FuzzScan), the classes of
// the inputs Scan refuses and mime/multipart reads.
func TestScanCorpusClasses(t *testing.T) {
	dir := os.Getenv("FORM_CORPUS")
	if dir == "" {
		t.Skip("FORM_CORPUS not set")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	tally := map[string]int{}
	for _, e := range entries {
		b, body, ok := readCorpusFile(filepath.Join(dir, e.Name()))
		if !ok {
			t.Fatalf("%s does not parse", e.Name())
		}
		c := check(t, b, body)
		if c == "" {
			c = "same outcome"
		} else if tally[c] < 2 {
			t.Logf("%s: boundary %q, body %.200q", c, b, body)
		}
		tally[c]++
	}
	var keys []string
	for k := range tally {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("%-20s %d", k, tally[k])
	}
	t.Logf("%d inputs", len(entries))
}

// readCorpusFile reads a "go test fuzz v1" file of a string and a []byte.
func readCorpusFile(path string) (string, []byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<20)
	var vals []string
	for sc.Scan() {
		line := sc.Text()
		if line == "go test fuzz v1" {
			continue
		}
		open := strings.IndexByte(line, '(')
		if open < 0 || !strings.HasSuffix(line, ")") {
			return "", nil, false
		}
		v, err := strconv.Unquote(line[open+1 : len(line)-1])
		if err != nil {
			return "", nil, false
		}
		vals = append(vals, v)
	}
	if len(vals) != 2 {
		return "", nil, false
	}
	return vals[0], []byte(vals[1]), true
}

// ---------------------------------------------------------------- benchmarks

// upload is a 25 MB transcription upload: binary audio (with CRs and LFs, as audio has), then the
// fields.
func upload() ([]byte, string) {
	audio := make([]byte, 25<<20)
	x := uint32(1)
	for i := range audio {
		x = x*1664525 + 1013904223
		audio[i] = byte(x >> 24)
	}
	var f Form
	f.AddFile("file", "speech.mp3", "audio/mpeg", audio)
	f.Add("model", "gpt-transcribe")
	f.Add("response_format", "json")
	f.Add("stream", "true")
	b, ctype, _ := f.Encode()
	return b.Flat(), ctype
}

func BenchmarkScan25MB(b *testing.B) {
	body, ctype := upload()
	bnd, _ := Boundary(ctype)
	b.Run("form.Scan", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		var buf [8]Part
		for b.Loop() {
			ps, err := Scan(buf[:0], ctype, body, Options{})
			if err != nil || len(ps) != 4 {
				b.Fatal(err)
			}
		}
	})
	b.Run("mime/multipart", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for b.Loop() {
			ps, err := mimeParts(bnd, body)
			if err != nil || len(ps) != 4 {
				b.Fatal(err)
			}
		}
	})
}

// A file name's directory path is dropped, as mime/multipart drops it: a client's path is not forwarded.
func TestBaseName(t *testing.T) {
	for in, want := range map[string]string{"": "", "a.wav": "a.wav", "/example/audio/a.wav": "a.wav", "dir/sub/a.wav": "a.wav"} {
		p := Part{Filename: []byte(in)}
		if got := p.BaseName(); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
