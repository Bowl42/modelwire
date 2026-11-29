// Package uploadpath is the end-to-end path of an upload (the design's P-1, on the registered codecs), as
// tests and benchmarks: an OpenAI
// transcription upload (multipart, 25 MB) read as a wire.Inbound, peeked, decoded (the audio a subslice
// of the upload), encoded as google.transcribe JSON with the audio a lazy base64 segment, turned into an
// *http.Request, signed (SigV4, Volcengine, bearer) and sent to an upstream that checks every byte it
// received; and the same upload forwarded in its own dialect with the model swapped in place.
package uploadpath

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/dialect/google/transcribe"
	"github.com/Bowl42/modelwire/dialect/openai/images"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/patch"
)

// the codecs of the path: OpenAI transcriptions in, google.transcribe out
var (
	fromCodec = wire.MustCodec[wire.TranscriptionCodec](transcriptions.Name)
	toCodec   = wire.MustCodec[wire.TranscriptionCodec](transcribe.Name)
)

// audio is n bytes of a fixed sequence, with the CRs, LFs and dashes binary audio has.
func audio(n int) []byte {
	b := make([]byte, n)
	x := uint32(7)
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return b
}

// upload is a caller's transcription upload of the audio: its body and Content-Type.
func upload(t testing.TB, a []byte) ([]byte, string) {
	var f form.Form
	f.AddFile("file", "meeting.mp3", "audio/mpeg", a)
	f.Add("model", "gpt-transcribe")
	f.Add("language", "en")
	f.Add("keywords[]", "modelwire")
	f.Add("keywords[]", "multipart")
	f.Add("timestamp_granularities[]", "word")
	f.Add("stream", "false")
	b, ct, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b.Flat(), ct
}

var (
	sigv4 = auth.SigV4{AccessKeyID: "AKID", SecretAccessKey: "secret", Region: "us-east-1", Service: "bedrock",
		Now: func() time.Time { return time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC) }}
	volc = auth.Volcengine{AccessKeyID: "AK", SecretAccessKey: "SK", Region: "cn-beijing", Service: "ark",
		Now: func() time.Time { return time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC) }}
	bearer = auth.Bearer("sk-upstream")
)

// verify recomputes a signature over what the upstream received: the same request (method, URL,
// headers less the signature) with the received bytes as its body, signed again; the Authorization
// headers must agree, so the payload hash the client signed is the hash of the bytes that arrived.
//
// After a redirect the request carries the signature made for the path it was first sent to (signed);
// the client's Referer is added after signing.
func verify(r *http.Request, got []byte, s auth.Signer, signed string) error {
	if _, ok := s.(auth.Bearer); ok {
		if r.Header.Get("Authorization") != "Bearer sk-upstream" {
			return errors.New("no bearer token")
		}
		return nil
	}
	u := "http://" + r.Host + signed
	again, _ := http.NewRequest(r.Method, u, bytes.NewReader(got))
	for k, vs := range r.Header {
		if k != "Authorization" && k != "Content-Length" && k != "User-Agent" && k != "Accept-Encoding" && k != "Referer" {
			again.Header[k] = vs
		}
	}
	if err := s.Sign(again); err != nil {
		return err
	}
	if a, b := again.Header.Get("Authorization"), r.Header.Get("Authorization"); a != b || a == "" {
		return fmt.Errorf("the signature over the received bytes differs:\n%s\n%s", a, b)
	}
	return nil
}

// upstream is an httptest server that checks a google.transcribe body: the JSON shape, the audio's
// base64 against the original bytes, the signature over the received bytes. A request to /redirect is
// answered 307 to the real path first, so the client replays the body through GetBody.
func upstream(t testing.TB, a []byte, s auth.Signer, seen *int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect/"+transcribe.Path {
			http.Redirect(w, r, "/"+transcribe.Path, http.StatusTemporaryRedirect)
			return
		}
		got, err := io.ReadAll(r.Body)
		fail := func(err error) { http.Error(w, err.Error(), http.StatusBadRequest) }
		switch {
		case err != nil:
			fail(err)
			return
		case r.URL.Path != "/"+transcribe.Path || r.Header.Get("Content-Type") != "application/json":
			fail(fmt.Errorf("%s %s", r.URL.Path, r.Header.Get("Content-Type")))
			return
		case r.ContentLength != int64(len(got)):
			fail(fmt.Errorf("Content-Length %d, received %d", r.ContentLength, len(got)))
			return
		}
		signed := r.URL.RequestURI()
		if r.Header.Get("Referer") != "" {
			signed = "/redirect" + signed
		}
		if err := verify(r, got, s, signed); err != nil {
			fail(err)
			return
		}
		var x struct {
			Model string `json:"model"`
			Input []struct {
				Type     string `json:"type"`
				MIMEType string `json:"mime_type"`
				Data     string `json:"data"`
			} `json:"input"`
			Config struct {
				Transcription struct {
					Languages  []string `json:"language_codes"`
					Vocabulary []string `json:"custom_vocabulary"`
					Mode       struct {
						Type       string   `json:"type"`
						Timestamps []string `json:"timestamp_granularities"`
					} `json:"mode"`
				} `json:"transcription_config"`
			} `json:"generation_config"`
		}
		if err := json.Unmarshal(got, &x); err != nil {
			fail(err)
			return
		}
		tc := x.Config.Transcription
		if x.Model != "gemini-3.5-transcribe" || len(x.Input) != 1 || x.Input[0].Type != "audio" || x.Input[0].MIMEType != "audio/mpeg" ||
			fmt.Sprintf("%v %v %v %v", tc.Languages, tc.Vocabulary, tc.Mode.Type, tc.Mode.Timestamps) != "[en] [modelwire multipart] verbatim [word]" {
			fail(fmt.Errorf("the JSON: %+v %s ... %s", tc, got[:200], got[len(got)-200:]))
			return
		}
		if x.Input[0].Data != base64.StdEncoding.EncodeToString(a) {
			fail(errors.New("the audio's base64 differs from the original's"))
			return
		}
		*seen++
		w.Write([]byte(`{"ok":true}`))
	}))
}

// gateway serves the caller: it reads the upload whole (as dialect.Inbound reads a body: one buffer of
// Content-Length bytes), peeks, decodes, encodes for google.transcribe, signs and sends.
func gateway(t testing.TB, base string, s auth.Signer) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, r.ContentLength)
		if _, err := io.ReadFull(r.Body, b); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		in := &wire.Inbound{Method: r.Method, Path: transcriptions.Path, Headers: r.Header, Body: b}
		p, err := fromCodec.Peek(in)
		if err != nil || p.Model != "gpt-transcribe" || p.Stream {
			http.Error(w, fmt.Sprint("peek: ", p, err), 400)
			return
		}
		req, err := fromCodec.DecodeRequest(in)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if &req.Audio.Data[0] != &b[bytes.Index(b, req.Audio.Data)] {
			http.Error(w, "the audio was copied", 500)
			return
		}
		req.Model = "gemini-3.5-transcribe"
		out, err := toCodec.EncodeRequest(req, wire.EncodeOptions{})
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		ureq, err := out.HTTPRequest(r.Context(), base)
		if err == nil {
			err = s.Sign(ureq)
		}
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		resp, err := http.DefaultClient.Do(ureq)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
}

// TestPath sends a 25 MB upload through the whole path, signed with SigV4, Volcengine and a bearer
// token, directly and through a 307 redirect (the body replayed through GetBody).
func TestPath(t *testing.T) {
	a := audio(25 << 20)
	body, ct := upload(t, a)
	for name, s := range map[string]auth.Signer{"sigv4": sigv4, "volcengine": volc, "bearer": bearer} {
		for _, redirect := range []bool{false, true} {
			t.Run(fmt.Sprint(name, " redirect ", redirect), func(t *testing.T) {
				seen := 0
				up := upstream(t, a, s, &seen)
				defer up.Close()
				base := up.URL
				if redirect {
					base += "/redirect"
				}
				gw := gateway(t, base, s)
				defer gw.Close()
				resp, err := http.Post(gw.URL+"/v1/audio/transcriptions", ct, bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				msg, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 || seen != 1 {
					t.Fatalf("%d %s (upstream saw %d)", resp.StatusCode, msg, seen)
				}
			})
		}
	}
}

// TestModelSwap forwards the upload in its own dialect with the model swapped: the upstream receives
// the caller's bytes with only the model field's value changed, boundary included, and the body is
// spliced around the caller's buffer, not copied.
func TestModelSwap(t *testing.T) {
	a := audio(1 << 20)
	body, ct := upload(t, a)
	orig := bytes.Clone(body)
	want := bytes.Replace(body, []byte("\r\n\r\ngpt-transcribe\r\n"), []byte("\r\n\r\ngpt-transcribe-2026-11\r\n"), 1)
	var got []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		if err := verify(r, got, sigv4, r.URL.RequestURI()); err != nil || r.Header.Get("Content-Type") != ct {
			http.Error(w, fmt.Sprint(err), 400)
		}
	}))
	defer up.Close()
	sp, err := patch.New(patch.Model("gpt-transcribe-2026-11")).Request(images.Edits, ct, body)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequestWithContext(context.Background(), "POST", up.URL+"/v1/audio/transcriptions", nil)
	r.Header.Set("Content-Type", ct)
	sp.SetBody(r)
	if err := sigv4.Sign(r); err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, want) || !bytes.Equal(body, orig) {
		t.Fatalf("status %d; received the swapped body: %v; the caller's body unchanged: %v", resp.StatusCode, bytes.Equal(got, want), bytes.Equal(body, orig))
	}
	in := &wire.Inbound{Headers: http.Header{"Content-Type": {ct}}, Body: got}
	if p, err := fromCodec.Peek(in); err != nil || p.Model != "gpt-transcribe-2026-11" {
		t.Fatal(p, err)
	}
	// ownership: the spliced body reads the caller's buffer
	body[0] ^= 1
	if flat, _ := sp.AppendTo(nil); bytes.Equal(flat[:1], want[:1]) {
		t.Fatal("the swapped body does not alias the caller's buffer")
	}
	// a body naming model twice is refused; edits of kind Request are refused on a form
	twice := bytes.Replace(orig, []byte(`name="language"`), []byte(`name="model"`), 1)
	if _, err := patch.New(patch.Model("x")).Request(images.Edits, ct, twice); !errors.Is(err, form.ErrDuplicate) {
		t.Fatalf("model twice: %v", err)
	}
	if _, err := patch.New(patch.Model("x"), patch.Delete(patch.Request, "language")).Request(images.Edits, ct, orig); err == nil {
		t.Fatal("a member edit on a form")
	}
}

// TestDecodeAliases: the decoded audio is the upload's memory; changing the upload changes it (the
// documented aliasing of wire.Inbound), and the encoded body follows.
func TestDecodeAliases(t *testing.T) {
	a := audio(3000)
	body, ct := upload(t, a)
	in := &wire.Inbound{Headers: http.Header{"Content-Type": {ct}}, Body: body}
	req, err := fromCodec.DecodeRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(req.Audio.Data, a) || req.Audio.Filename != "meeting.mp3" || len(req.Keywords) != 2 || req.Languages[0] != "en" {
		t.Fatalf("%+v", req)
	}
	req.Model = "gemini-3.5-transcribe"
	out, err := toCodec.EncodeRequest(req, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := out.Body.AppendTo(nil)
	at := bytes.Index(body, a)
	body[at] ^= 0xff
	if req.Audio.Data[0] != body[at] || bytes.Equal(before, out.Body.Flat()) {
		t.Fatal("the decoded audio or the encoded body does not alias the upload")
	}
	if int64(len(before)) != out.Body.Len() {
		t.Fatal("Len differs from the bytes")
	}
}

// ---------------------------------------------------------------- benchmarks

// BenchmarkPath measures the path's allocations and bytes beyond the 25 MB inbound buffer: Peek,
// DecodeRequest, EncodeRequest (multipart → base64 JSON), the *http.Request; and the same-dialect model
// swap. The body is not sent: what sending costs is the transport's.
func BenchmarkPath(b *testing.B) {
	a := audio(25 << 20)
	body, ct := upload(b, a)
	in := &wire.Inbound{Method: "POST", Path: transcriptions.Path, Headers: http.Header{"Content-Type": {ct}}, Body: body}
	ctx := context.Background()
	b.Run("peek", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for b.Loop() {
			if _, err := fromCodec.Peek(in); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("multipart→base64 JSON", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for b.Loop() {
			req, err := fromCodec.DecodeRequest(in)
			if err != nil {
				b.Fatal(err)
			}
			req.Model = "gemini-3.5-transcribe"
			out, err := toCodec.EncodeRequest(req, wire.EncodeOptions{})
			if err != nil {
				b.Fatal(err)
			}
			if _, err := out.HTTPRequest(ctx, "https://generativelanguage.googleapis.com"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("multipart→base64 JSON, read", func(b *testing.B) {
		// the encoded body read once, as the transport reads it: the base64 is made here
		buf := make([]byte, 32<<10)
		b.ReportAllocs()
		for b.Loop() {
			req, _ := fromCodec.DecodeRequest(in)
			req.Model = "gemini-3.5-transcribe"
			out, _ := toCodec.EncodeRequest(req, wire.EncodeOptions{})
			r := out.Body.Reader()
			for {
				if _, err := r.Read(buf); err != nil {
					break
				}
			}
		}
	})
	p := patch.New(patch.Model("gpt-transcribe-2026-11"))
	b.Run("model swap", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for b.Loop() {
			if _, err := p.Request(images.Edits, ct, body); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// TestBudgets: the model swap allocates at most 6 times and copies none of the audio; the multipart →
// base64 path adds no encoded copy (well under the audio's size in bytes).
func TestBudgets(t *testing.T) {
	if testing.Short() {
		t.Skip("budgets")
	}
	a := audio(25 << 20)
	body, ct := upload(t, a)
	p := patch.New(patch.Model("gpt-transcribe-2026-11"))
	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = p.Request(images.Edits, ct, body)
		}
	})
	if n, bytes := res.AllocsPerOp(), res.AllocedBytesPerOp(); n > 6 || bytes > 4096 {
		t.Errorf("the model swap of a 25 MB upload: %d allocations, %d bytes; budget 6 allocations, no audio copied", n, bytes)
	}
	in := &wire.Inbound{Method: "POST", Headers: http.Header{"Content-Type": {ct}}, Body: body}
	res = testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			req, _ := fromCodec.DecodeRequest(in)
			req.Model = "gemini-3.5-transcribe"
			out, _ := toCodec.EncodeRequest(req, wire.EncodeOptions{})
			_, _ = out.HTTPRequest(context.Background(), "https://generativelanguage.googleapis.com")
		}
	})
	if bytes := res.AllocedBytesPerOp(); bytes > 64<<10 {
		t.Errorf("multipart → base64 JSON of a 25 MB upload: %d bytes allocated; budget 64 KB (no copy of the audio)", bytes)
	}
	if n := testing.AllocsPerRun(5, func() { _, _ = fromCodec.Peek(in) }); n != 0 {
		t.Errorf("Peek of a 25 MB upload: %v allocations; budget 0", n)
	}
}
