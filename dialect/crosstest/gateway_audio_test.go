package crosstest

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"runtime"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/dashscope/speechsynthesizer"
	"github.com/Bowl42/modelwire/dialect/minimax/speechtotext"
	"github.com/Bowl42/modelwire/dialect/minimax/t2a"
	"github.com/Bowl42/modelwire/dialect/openai/embeddings"
	openaispeech "github.com/Bowl42/modelwire/dialect/openai/speech"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/dialect/openrouter"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
	"github.com/Bowl42/modelwire/pricing"
)

// Gateway tests of speech, transcription and embeddings: net/http on both sides, the library translating
// bytes and headers. The vendor answers are the codecs' fixtures, copied from the publishers' reference
// pages (each codec's testdata names its source).

// codecFixture is a fixture of a codec package's testdata (the publisher's documented example).
func codecFixture(t *testing.T, pkg, name string) []byte { return read(t, "../"+pkg+"/testdata/"+name) }

// transcriptionUpload is a caller's OpenAI transcription upload: model, a file part of size bytes,
// response_format and two timestamp granularities, with a fixed boundary.
func transcriptionUpload(t testing.TB, model string, size int) (contentType string, body []byte, audio []byte) {
	t.Helper()
	audio = mp3Bytes(size)
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.SetBoundary("gateway-audio-boundary-7MA4YWxkTrZu0gW"); err != nil {
		t.Fatal(err)
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="meeting.mp3"`)
	h.Set("Content-Type", "audio/mpeg")
	fw, _ := w.CreatePart(h)
	fw.Write(audio)
	w.WriteField("model", model)
	w.WriteField("response_format", "verbose_json")
	w.WriteField("timestamp_granularities[]", "word")
	w.WriteField("timestamp_granularities[]", "segment")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return w.FormDataContentType(), b.Bytes(), audio
}

// A same-dialect gateway forwards a 5 MB transcription upload with only the model's value changed: the
// upstream receives the caller's bytes but for that value, under the caller's boundary; the answer comes
// back as it came. The model swap costs at most 6 allocations, copies none of the audio, and the spliced
// body reads the caller's own bytes (a change to the inbound body after the swap shows through).
func TestGatewayTranscriptionMultipartModelSwap(t *testing.T) {
	api := transcriptions.Transcriptions
	answer := codecFixture(t, "openai/transcriptions", "response_verbose_words.json")
	up := newUpstream(t, 200, "application/json", answer)
	ct, upload, audio := transcriptionUpload(t, "gpt-4o-transcribe", 5<<20)

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := api.Inbound(r, dialect.WithMaxBody(64<<20))
		if err != nil {
			writeError(w, api, err)
			return
		}
		if in.Model() != "gpt-4o-transcribe" || in.Stream() {
			t.Errorf("peeked model %q, stream %v", in.Model(), in.Stream())
		}
		body, err := patch.New(patch.Model("whisper-upstream")).Request(api, in.Request().Header.Get("Content-Type"), in.Body())
		if err != nil {
			writeError(w, api, err)
			return
		}
		ureq, _ := http.NewRequestWithContext(r.Context(), r.Method, dialect.JoinURL(up.URL+"/v1", in.Path()), nil)
		body.SetBody(ureq)
		ureq.Header.Set("Content-Type", in.Request().Header.Get("Content-Type"))
		auth.Bearer("upstream-key").Sign(ureq)
		resp, err := http.DefaultClient.Do(ureq)
		if err != nil {
			writeError(w, api, err)
			return
		}
		raw, err := api.ReadRawResponse(resp)
		if err != nil {
			writeError(w, api, err)
			return
		}
		if u := raw.Usage(); u.Units["audio_in_duration"] != "1" {
			t.Errorf("usage %+v", u)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(raw.Body())
	}))
	defer gw.Close()

	hr, _ := http.NewRequest("POST", gw.URL+"/v1/audio/transcriptions", bytes.NewReader(upload))
	hr.Header.Set("Content-Type", ct)
	hr.Header.Set("Authorization", "Bearer caller-key")
	resp, err := gw.Client().Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, answer) {
		t.Fatalf("%d %s", resp.StatusCode, got)
	}
	if up.got.URL.Path != "/v1/audio/transcriptions" || up.got.Header.Get("Authorization") != "Bearer upstream-key" ||
		up.got.Header.Get("Content-Type") != ct || up.got.ContentLength != int64(len(up.gotBody)) {
		t.Fatalf("upstream got %s %v (%d bytes)", up.got.URL.Path, up.got.Header, len(up.gotBody))
	}
	field := "name=\"model\"\r\n\r\n"
	want := bytes.Replace(upload, []byte(field+"gpt-4o-transcribe\r\n"), []byte(field+"whisper-upstream\r\n"), 1)
	if bytes.Equal(want, upload) {
		t.Fatal("the fixture has no model field to swap")
	}
	if !bytes.Equal(up.gotBody, want) {
		t.Fatalf("the upstream body differs from the caller's beyond the model (%d bytes, want %d)", len(up.gotBody), len(want))
	}
	if r := multipartFile(t, ct, up.gotBody); !bytes.Equal(r, audio) {
		t.Fatalf("the upstream's file part is %d bytes, want the caller's %d", len(r), len(audio))
	}

	// The swap, measured on the inbound body: spliced, not copied.
	ir := httptest.NewRequest("POST", "/v1/audio/transcriptions", nil)
	ir.Header.Set("Content-Type", ct)
	in, err := api.Inbound(ir, dialect.WithBody(upload))
	if err != nil {
		t.Fatal(err)
	}
	p := patch.New(patch.Model("whisper-upstream"))
	sp, err := p.Request(api, ct, in.Body())
	if err != nil {
		t.Fatal(err)
	}
	if sp.Len() != int64(len(want)) {
		t.Fatalf("Len %d, want %d", sp.Len(), len(want))
	}
	// the spliced body reads the inbound body's bytes: a change to one audio byte shows through
	at := bytes.Index(upload, audio[:64]) + len(audio)/2
	upload[at] ^= 0xff
	flipped, err := sp.AppendTo(nil)
	if err != nil {
		t.Fatal(err)
	}
	upload[at] ^= 0xff
	if at2 := bytes.Index(want, audio[:64]) + len(audio)/2; flipped[at2] != want[at2]^0xff {
		t.Fatal("the spliced body does not alias the inbound body: the audio was copied")
	}
	if !raceEnabled {
		allocs := testing.AllocsPerRun(20, func() {
			if _, err := p.Request(api, ct, in.Body()); err != nil {
				t.Fatal(err)
			}
		})
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		const runs = 10
		for range runs {
			p.Request(api, ct, in.Body())
		}
		runtime.ReadMemStats(&after)
		perRun := (after.TotalAlloc - before.TotalAlloc) / runs
		t.Logf("model swap of a %d-byte upload: %.0f allocations, %d bytes allocated", len(upload), allocs, perRun)
		if allocs > 6 {
			t.Errorf("the model swap takes %.0f allocations; budget 6", allocs)
		}
		if perRun >= 64<<10 {
			t.Errorf("the model swap allocates %d bytes: the audio (%d bytes) is copied", perRun, len(audio))
		}
	}
}

// multipartFile is the file part of a multipart body, read by the standard library.
func multipartFile(t *testing.T, contentType string, body []byte) []byte {
	t.Helper()
	_, params, _ := strings.Cut(contentType, "boundary=")
	r := multipart.NewReader(bytes.NewReader(body), params)
	for {
		p, err := r.NextPart()
		if err != nil {
			t.Fatalf("the forwarded body: %v", err)
		}
		if p.FormName() == "file" {
			b, _ := io.ReadAll(p)
			return b
		}
	}
}

// transcriberFixture is a catalog model built in the test: a transcription model whose usage reports what
// reports says, priced per minute of input audio and per million text tokens.
func transcriberFixture(reports, perMinute string) *catalog.Model {
	return &catalog.Model{ID: "stt", Transcription: &catalog.Transcription{TranscriptionLimits: catalog.TranscriptionLimits{UsageReports: reports}},
		Prices: []catalog.PriceBook{{Currency: "USD", Rules: []catalog.PriceRule{
			{Meter: catalog.Meters{"audio_in_duration"}, Price: perMinute, Per: "PT1M"},
			{Meter: catalog.Meters{"text_in"}, Price: "2.5", Per: "1000000"},
			{Meter: catalog.Meters{"text_out"}, Price: "10", Per: "1000000"},
		}}}}
}

func assess(t *testing.T, m *catalog.Model, u neutral.Usage) *pricing.Assessment {
	t.Helper()
	a, err := pricing.AssessUsage(pricing.Prepare(m), u, m, catalog.Attrs{}, pricing.WithUsageStatus(neutral.UsageReported))
	if err != nil {
		t.Fatal(err)
	}
	if !a.AllPriced() {
		t.Fatalf("not all priced: %+v", a.Missing)
	}
	return a
}

// A transcription answer's usage, read for billing from the bytes as they came (ReadRawResponse: Facts
// of the whole body) and decoded (ReadResponse): the audio's length exact from the literal, the counts
// reported, Raw the usage object as it came; priced against a catalog model built here. OpenRouter's
// cost is read as the upstream's own charge, and Unstamp removes it from what the caller gets while the
// facts keep it. MiniMax's duration is the billing basis: billed as reported, no tariff applied again.
func TestGatewayTranscriptionUsage(t *testing.T) {
	t.Run("openai duration", func(t *testing.T) {
		body := codecFixture(t, "openai/transcriptions", "response_verbose_segments.json")
		api := transcriptions.Transcriptions
		raw, err := api.ReadRawResponse(upstream(body))
		if err != nil {
			t.Fatal(err)
		}
		u := raw.Usage()
		if u.Units["audio_in_duration"] != "4" || u.Reported != 0 || raw.UsageStatus() != neutral.UsageReported {
			t.Fatalf("facts: %+v, %v", u, raw.UsageStatus())
		}
		if !jsonEqual(u.Raw, `{"type":"duration","seconds":4}`) || !aliases(raw.Body(), u.Raw) {
			t.Fatalf("raw usage %q is not the body's usage object", u.Raw)
		}
		resp, err := api.ReadResponse(upstream(body))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Usage == nil || resp.Usage.Units["audio_in_duration"] != "4" || !jsonEqual(resp.Usage.Raw, string(u.Raw)) {
			t.Fatalf("decoded usage %+v", resp.Usage)
		}
		a := assess(t, transcriberFixture("audio_length", "0.006"), u)
		if pricing.Format(a.Total) != "0.0004" || len(a.Items) != 1 || a.Items[0].Meter != "audio_in_duration" {
			t.Errorf("4 s at 0.006 a minute: %s %+v", pricing.Format(a.Total), a.Items)
		}
	})
	t.Run("openrouter seconds and cost", func(t *testing.T) {
		body := codecFixture(t, "openai/transcriptions", "openrouter_response.json")
		api := transcriptions.Transcriptions
		raw, err := api.ReadRawResponse(upstream(body), dialect.WithPatch(patch.New(openrouter.Unstamp())))
		if err != nil {
			t.Fatal(err)
		}
		u := raw.Usage()
		if u.Units["audio_in_duration"] != "9.2" || u.InputTokens != 83 || u.OutputTokens != 30 ||
			u.Reported != neutral.UsageInputTokens|neutral.UsageOutputTokens ||
			u.Cost == nil || u.Cost.Amount != "0.000508" || u.Cost.Currency != "USD" || !bytes.Contains(u.Raw, []byte(`"cost": 0.000508`)) {
			t.Fatalf("facts: %+v (raw %s)", u, u.Raw)
		}
		var out struct {
			Text  string
			Usage map[string]json.RawMessage
		}
		if err := json.Unmarshal(raw.Body(), &out); err != nil {
			t.Fatal(err)
		}
		if _, ok := out.Usage["cost"]; ok || string(out.Usage["seconds"]) != "9.2" || out.Text == "" {
			t.Errorf("unstamped body: %s", raw.Body())
		}
		resp, err := api.ReadResponse(upstream(body))
		if err != nil {
			t.Fatal(err)
		}
		if du := resp.Usage; du == nil || du.Units["audio_in_duration"] != "9.2" || du.Cost == nil || du.Cost.Amount != "0.000508" ||
			du.Reported != u.Reported {
			t.Fatalf("decoded usage %+v", resp.Usage)
		}
		a := assess(t, transcriberFixture("audio_length", "0.006"), u)
		// 9.2 s at 0.006 a minute, 83 input tokens at 2.5 and 30 output tokens at 10 a million
		if pricing.Format(a.Total) != "0.0014275" || a.Reported == nil || a.Reported.Amount != "0.000508" {
			t.Errorf("priced %s (items %+v), reported %+v", pricing.Format(a.Total), a.Items, a.Reported)
		}
	})
	t.Run("minimax billed duration", func(t *testing.T) {
		body := codecFixture(t, "minimax/speechtotext", "response_json.json")
		api := speechtotext.SpeechToText
		raw, err := api.ReadRawResponse(upstream(body))
		if err != nil {
			t.Fatal(err)
		}
		u := raw.Usage()
		if u.Units["audio_in_duration"] != "26.325" || u.Raw != nil || raw.UsageStatus() != neutral.UsageReported {
			t.Fatalf("facts: %+v", u)
		}
		resp, err := api.ReadResponse(upstream(body))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Seconds == nil || *resp.Seconds != "26.325" || resp.Usage == nil || resp.Usage.Units["audio_in_duration"] != "26.325" {
			t.Fatalf("decoded %+v %+v", resp.Seconds, resp.Usage)
		}
		m := transcriberFixture("billed", "0.006")
		m.Prices[0].Rules[0].Minimum, m.Prices[0].Rules[0].Increment = "PT15S", "PT1S"
		a := assess(t, m, u)
		// billable: as reported, the minimum and increment not applied again
		if pricing.Format(a.Total) != "0.0026325" || pricing.Format(a.Items[0].Billed) != "26.325" || !a.Items[0].Parts[0].TariffSkipped {
			t.Errorf("priced %s (items %+v)", pricing.Format(a.Total), a.Items)
		}
	})
}

// jsonEqual reports whether b is the JSON value of s, whitespace aside.
func jsonEqual(b []byte, s string) bool {
	var x, y bytes.Buffer
	return json.Compact(&x, b) == nil && json.Compact(&y, []byte(s)) == nil && bytes.Equal(x.Bytes(), y.Bytes())
}

// aliases reports whether sub is a subslice of b.
func aliases(b, sub []byte) bool {
	if len(sub) == 0 {
		return false
	}
	for i := range b {
		if &b[i] == &sub[0] {
			return i+len(sub) <= len(b)
		}
	}
	return false
}

// chunkedUpstream answers every request with contentType and body, written in pieces of chunk bytes,
// each flushed: a chunked response, as a speech API streams its audio.
func chunkedUpstream(t *testing.T, contentType string, body []byte, chunk int) *fakeUpstream {
	u := &fakeUpstream{status: 200, contentType: contentType, body: body}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.got = r
		u.gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(200)
		f := w.(http.Flusher)
		for b := body; len(b) > 0; {
			n := min(chunk, len(b))
			w.Write(b[:n])
			f.Flush()
			b = b[n:]
		}
	}))
	t.Cleanup(u.Close)
	return u
}

// passthroughSeen is what a speechPassthrough gateway saw: the audio the Media spans decode to, the final
// usage, the events with FinalUsage, the encodings seen and the stream's error.
type passthroughSeen struct {
	media     []byte
	usage     neutral.Usage
	final     int
	encodings map[string]bool
	err       error
}

// speechPassthrough is a same-dialect speech gateway: the caller's request forwarded with the model
// renamed, the upstream's answer read through ReadRaw with a patch and written as it came, charge added to
// the event with the final usage (when not nil).
func speechPassthrough(t *testing.T, api *dialect.Speech, upURL string, charge []byte) (*httptest.Server, *passthroughSeen) {
	seen := &passthroughSeen{encodings: map[string]bool{}}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := api.Inbound(r)
		if err != nil {
			writeError(w, api, err)
			return
		}
		req, err := in.Decode()
		if err != nil {
			writeError(w, api, err)
			return
		}
		body, err := patch.New(patch.Model("upstream-voice-model")).Request(api, r.Header.Get("Content-Type"), in.Body())
		if err != nil {
			writeError(w, api, err)
			return
		}
		ureq, _ := http.NewRequestWithContext(r.Context(), r.Method, dialect.JoinURL(upURL, in.Path()), nil)
		body.SetBody(ureq)
		for _, h := range []string{"Content-Type", "X-Dashscope-Sse"} {
			if v := r.Header.Get(h); v != "" {
				ureq.Header.Set(h, v)
			}
		}
		resp, err := http.DefaultClient.Do(ureq)
		if err != nil {
			writeError(w, api, err)
			return
		}
		raw := api.ReadRaw(resp, dialect.ForRequest(req), dialect.WithPatch(patch.New(patch.Model(in.Model()))))
		defer raw.Close()
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		rw := api.NewRawWriter(w)
		flush := http.NewResponseController(w).Flush
		for raw.Next() {
			f := raw.Facts()
			if f.Media.End > f.Media.Start {
				seen.encodings[f.MediaEncoding] = true
				data := raw.Event().Data[f.Media.Start:f.Media.End]
				switch f.MediaEncoding {
				case "raw":
					seen.media = append(seen.media, data...)
				case "hex":
					b, err := hex.DecodeString(string(data))
					if err != nil {
						t.Error(err)
					}
					seen.media = append(seen.media, b...)
				case "base64":
					b, err := base64.StdEncoding.DecodeString(string(data))
					if err != nil {
						t.Error(err)
					}
					seen.media = append(seen.media, b...)
				}
			}
			if f.FinalUsage {
				seen.final++
				if charge != nil {
					if err := raw.AddUsage(patch.Member{Name: "charge", Value: charge}); err != nil {
						t.Error(err)
					}
				}
			}
			if err := rw.Write(raw.Event()); err != nil {
				return
			}
			if !raw.Ready() {
				flush()
			}
		}
		seen.err = raw.Err()
		seen.usage = raw.Usage()
		flush()
	}))
	t.Cleanup(gw.Close)
	return gw, seen
}

func post(t *testing.T, url string, body []byte, headers ...string) (*http.Response, []byte) {
	t.Helper()
	hr, _ := http.NewRequest("POST", url, bytes.NewReader(body))
	hr.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		hr.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, out
}

// Raw audio streamed by an OpenAI speech upstream (chunked) goes through a same-dialect gateway's ReadRaw
// with a patch as it came: every piece is content whose bytes are the media (raw), and once the stream has
// ended the reader holds at most 16 KB.
func TestGatewaySpeechRawPassthrough(t *testing.T) {
	audio := mp3Bytes(1 << 20)
	up := chunkedUpstream(t, "audio/mpeg", audio, 7000)
	gw, seen := speechPassthrough(t, openaispeech.Speech, up.URL+"/v1", nil)
	req := []byte(`{"model":"gpt-4o-mini-tts","input":"The quick brown fox jumped over the lazy dog.","voice":"alloy","response_format":"mp3","stream_format":"audio"}`)
	resp, out := post(t, gw.URL+"/v1/audio/speech", req)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "audio/mpeg" || !bytes.Equal(out, audio) {
		t.Fatalf("%d %v: %d bytes forwarded, want %d", resp.StatusCode, resp.Header, len(out), len(audio))
	}
	if seen.err != nil || !bytes.Equal(seen.media, audio) || len(seen.encodings) != 1 || !seen.encodings["raw"] {
		t.Fatalf("media %d bytes, encodings %v, err %v", len(seen.media), seen.encodings, seen.err)
	}
	var sent map[string]any
	if json.Unmarshal(up.gotBody, &sent) != nil || sent["model"] != "upstream-voice-model" || sent["stream_format"] != "audio" {
		t.Fatalf("upstream got %s", up.gotBody)
	}
	// the raw answer has no usage object: a member cannot be added to it
	raw := openaispeech.Speech.ReadRaw(speechResponse("audio/mpeg", audio[:100]))
	if !raw.Next() || raw.AddUsage(patch.Member{Name: "charge", Value: []byte(`"0.01"`)}) == nil {
		t.Error("AddUsage on raw audio")
	}
	raw.Close()

	if testing.Short() || raceEnabled {
		return
	}
	held := func() int64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&before)
		raw := openaispeech.Speech.ReadRaw(speechResponse("audio/mpeg", audio), dialect.WithPatch(patch.New(patch.Model("m"))))
		n := 0
		for raw.Next() {
			n += len(raw.Event().Data)
		}
		if raw.Err() != nil || n != len(audio) {
			t.Fatalf("%d bytes, %v", n, raw.Err())
		}
		// two collections: the buffers the stream gave back to the library's pools are the pools', not
		// the stream's, and go to the collector over two
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&after)
		runtime.KeepAlive(raw)
		return int64(after.HeapAlloc) - int64(before.HeapAlloc)
	}
	held()
	h := min(held(), held())
	t.Logf("a 1 MB raw audio stream holds %d bytes once read", h)
	if h > 16<<10 {
		t.Errorf("a raw audio stream holds %d bytes once read; budget 16 KB", h)
	}
}

// dashscopeStream is a SpeechSynthesizer stream of the documented shape (the publisher's example, its
// audio data replaced with n pieces of size bytes, the other members as documented): sentence-begin,
// n sentence-synthesis events, sentence-end, the final event with finish_reason stop and the usage.
func dashscopeStream(n, size int) ([]byte, []byte) {
	const head = `{"request_id":"8ac1cd04-06af-9a63-b031-xxxxxxxxxxxx","output":{"finish_reason":"null","type":"`
	var b strings.Builder
	var all []byte
	id := 0
	event := func(data string) {
		id++
		fmt.Fprintf(&b, "id:%d\nevent:result\n:HTTP_STATUS/200\ndata:%s\n\n", id, data)
	}
	audio := `,"audio":{"data":"%s","id":"audio_ee88b03d-0457-9286-8c67-xxxxxxxxxxxx","expires_at":1772697707}},"usage":{"characters":15}}`
	event(head + `sentence-begin","original_text":"There is a very large garden behind my house.","sentence":{"index":0,"words":[]}` + fmt.Sprintf(audio, ""))
	for i := range n {
		a := mp3Bytes(size)
		a[0] = byte(i)
		all = append(all, a...)
		event(head + `sentence-synthesis","sentence":{"index":0,"words":[]}` + fmt.Sprintf(audio, base64.StdEncoding.EncodeToString(a)))
	}
	event(head + `sentence-end","original_text":"There is a very large garden behind my house.","sentence":{"index":0,"words":[{"text":"There","begin_index":0,"end_index":5,"begin_time":0,"end_time":320}]}` + fmt.Sprintf(audio, ""))
	event(`{"request_id":"8ac1cd04-06af-9a63-b031-xxxxxxxxxxxx","output":{"finish_reason":"stop","audio":{"data":"","url":"http://dashscope-result-bj.oss-cn-beijing.aliyuncs.com/pre/cosyvoice-v3-flash/x.mp3","id":"audio_8ac1cd04-06af-9a63-b031-xxxxxxxxxxxx","expires_at":1772698611}},"usage":{"characters":15}}`)
	return []byte(b.String()), all
}

// Speech streamed as server-sent events (MiniMax t2a, DashScope SpeechSynthesizer) goes through a
// same-dialect gateway's ReadRaw: each event's encoded audio spanned as Facts.Media decodes to the audio
// (MiniMax's aggregate repeat of the whole audio is not spanned), the final usage is read, and a member
// added to it on the event with FinalUsage is the only change to what the caller gets.
func TestGatewaySpeechSSEPassthrough(t *testing.T) {
	mm, mmAudio := minimaxStream(8, 20_000, true)
	ds, dsAudio := dashscopeStream(8, 20_000)
	for _, c := range []struct {
		api                *dialect.Speech
		path               string
		req                string
		headers            []string
		stream, audio      []byte
		encoding           string
		units              string
		usageOld, usageNew string
	}{
		{t2a.T2A, "/v1/t2a_v2", `{"model":"speech-2.8-hd","text":"Computers can only help us with simple tasks.","stream":true,` +
			`"voice_setting":{"voice_id":"English_expressive_narrator"},"audio_setting":{"format":"mp3"}}`, nil,
			mm, mmAudio, "hex", "163", `"usage_characters":163}`, `"usage_characters":163,"charge":"0.01"}`},
		{speechsynthesizer.SpeechSynthesizer, "/api/v1/services/audio/tts/SpeechSynthesizer",
			`{"model":"cosyvoice-v3-flash","input":{"text":"There is a very large garden behind my house.","voice":"longanhuan_v3.6","format":"mp3"}}`,
			[]string{"X-DashScope-SSE", "enable"}, ds, dsAudio, "base64", "15",
			`"finish_reason":"stop"` + dsTail + `"usage":{"characters":15}}`, `"finish_reason":"stop"` + dsTail + `"usage":{"characters":15,"charge":"0.01"}}`},
	} {
		t.Run(c.api.Name(), func(t *testing.T) {
			up := chunkedUpstream(t, wire.ContentTypeSSE, c.stream, 4096)
			gw, seen := speechPassthrough(t, c.api, up.URL, []byte(`"0.01"`))
			resp, out := post(t, gw.URL+c.path, []byte(c.req), c.headers...)
			if resp.StatusCode != 200 || seen.err != nil {
				t.Fatalf("%d %v: %s", resp.StatusCode, seen.err, out)
			}
			if !bytes.Equal(seen.media, c.audio) || len(seen.encodings) != 1 || !seen.encodings[c.encoding] {
				t.Errorf("media spans decode to %d bytes, want %d; encodings %v", len(seen.media), len(c.audio), seen.encodings)
			}
			if seen.final != 1 || seen.usage.Units["text_in_characters"] != neutral.Decimal(c.units) {
				t.Errorf("final usage events %d, usage %+v", seen.final, seen.usage)
			}
			// the member goes into the last event's usage (MiniMax's first chunk states extra_info too)
			at := bytes.LastIndex(c.stream, []byte(c.usageOld))
			if at < 0 {
				t.Fatal("the fixture has no final usage to add to")
			}
			want := append(append(append([]byte{}, c.stream[:at]...), c.usageNew...), c.stream[at+len(c.usageOld):]...)
			if !bytes.Equal(out, want) {
				t.Errorf("the caller got other bytes than the upstream's with the charge added:\n%.600s", out)
			}
			var sent map[string]any
			if json.Unmarshal(up.gotBody, &sent) != nil || sent["model"] != "upstream-voice-model" {
				t.Errorf("upstream got %s", up.gotBody)
			}
		})
	}
}

// dsTail is the final DashScope event's members between finish_reason and usage, as dashscopeStream
// writes them.
const dsTail = `,"audio":{"data":"","url":"http://dashscope-result-bj.oss-cn-beijing.aliyuncs.com/pre/cosyvoice-v3-flash/x.mp3","id":"audio_8ac1cd04-06af-9a63-b031-xxxxxxxxxxxx","expires_at":1772698611}},`

// speechReframer is a gateway serving caller speech requests from an OpenAI speech upstream that streams
// raw audio: the caller's request decoded, sent on as a raw-stream OpenAI request, the upstream's stream
// read up to its start event, the caller's stream described from the caller's request and that start
// before any header, and the audio written in the caller's events.
func speechReframer(t *testing.T, caller *dialect.Speech, upURL string) *httptest.Server {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := caller.Inbound(r)
		if err != nil {
			writeError(w, caller, err)
			return
		}
		req, err := in.Decode()
		if err != nil {
			writeError(w, caller, err)
			return
		}
		if !in.Stream() || in.Framing() != neutral.FramingEvents {
			t.Errorf("inbound stream %v, framing %q", in.Stream(), in.Framing())
		}
		upReq := *req // the gateway's policy: the OpenAI upstream streams raw audio
		upReq.Model, upReq.Stream, upReq.Extra = "gpt-4o-mini-tts", neutral.FramingRaw, neutral.Extra{}
		upReq.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}}
		ureq, _, err := openaispeech.Speech.NewRequest(r.Context(), &upReq, dialect.WithBaseURL(upURL))
		if err != nil {
			writeError(w, caller, err)
			return
		}
		resp, err := http.DefaultClient.Do(ureq)
		if err != nil {
			writeError(w, caller, err)
			return
		}
		s := openaispeech.Speech.ReadStream(resp, dialect.ForRequest(&upReq))
		defer s.Close()
		start, err := s.Start()
		if err != nil {
			writeError(w, caller, err)
			return
		}
		d, err := caller.DescribeStream(req, &start, dialect.WithFraming(in.Framing()))
		var ie *dialect.IssueError
		if errors.As(err, &ie) { // the gateway's policy: an output the caller's request contradicts is the caller's error
			writeError(w, caller, &neutral.Error{Kind: neutral.ErrInvalidRequest, Status: http.StatusBadRequest, Message: ie.Error()})
			return
		}
		if err != nil {
			writeError(w, caller, err)
			return
		}
		caller.ResponseHeader(w.Header(), d)
		caller.WriteMeta(w.Header(), neutral.Meta{RequestID: "req_gateway_1"})
		w.WriteHeader(http.StatusOK)
		sw := caller.NewStreamWriter(w, d, dialect.WithResponseLoss("aggregated_audio"))
		flush := http.NewResponseController(w).Flush
		for s.Next() {
			if err := sw.Write(s.Event()); err != nil {
				t.Error(err)
				return
			}
			if !s.Ready() {
				flush()
			}
		}
		if err := s.Err(); err != nil {
			t.Error(err)
		}
		if err := sw.Close(); err != nil {
			t.Error(err)
		}
		flush()
	}))
	t.Cleanup(gw.Close)
	return gw
}

// Raw → SSE over HTTP (TestSpeechRawToSSE does the conversion in memory): callers of DashScope's
// SpeechSynthesizer (X-DashScope-SSE) and of MiniMax t2a (stream true) are served from a chunked raw mp3
// OpenAI upstream; the upstream gets an OpenAI raw-stream request, the caller its dialect's events with
// the same audio, under the Content-Type the descriptor resolved. A caller asking for a format the
// upstream's bytes contradict (pcm) is refused in its dialect's error shape before any audio.
func TestGatewaySpeechRawToSSE(t *testing.T) {
	audio := mp3Bytes(300_000)
	up := chunkedUpstream(t, "audio/mpeg", audio, 16<<10)
	for _, c := range []struct {
		caller  *dialect.Speech
		path    string
		req     string
		headers []string
		pcm     string
	}{
		{speechsynthesizer.SpeechSynthesizer, "/api/v1/services/audio/tts/SpeechSynthesizer",
			`{"model":"cosyvoice-v3-flash","input":{"text":"There is a very large garden behind my house.","voice":"longanhuan_v3.6","format":"mp3"}}`,
			[]string{"X-DashScope-SSE", "enable"}, `"format":"mp3"`},
		{t2a.T2A, "/v1/t2a_v2", `{"model":"speech-2.8-hd","text":"Computers can only help us with simple tasks.","stream":true,` +
			`"voice_setting":{"voice_id":"English_expressive_narrator"},"audio_setting":{"format":"mp3"}}`, nil, `"format":"mp3"`},
	} {
		t.Run(c.caller.Name(), func(t *testing.T) {
			gw := speechReframer(t, c.caller, up.URL+"/v1")
			resp, out := post(t, gw.URL+c.path, []byte(c.req), c.headers...)
			if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != wire.ContentTypeSSE {
				t.Fatalf("%d %v: %.300s", resp.StatusCode, resp.Header, out)
			}
			var sent map[string]any
			if json.Unmarshal(up.gotBody, &sent) != nil || sent["model"] != "gpt-4o-mini-tts" || sent["response_format"] != "mp3" ||
				up.got.URL.Path != "/v1/audio/speech" {
				t.Fatalf("upstream got %s %s", up.got.URL.Path, up.gotBody)
			}
			in := &neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "mp3"}, Stream: neutral.FramingEvents}
			back := c.caller.ReadStream(speechResponse(wire.ContentTypeSSE, out), dialect.ForRequest(in))
			got, evs := audioOf(t, back)
			if !bytes.Equal(got, audio) {
				t.Errorf("%d bytes of audio in the caller's events, want %d", len(got), len(audio))
			}
			if evs[0].Type != neutral.SpeechStart || evs[len(evs)-1].Type != neutral.SpeechEnd {
				t.Errorf("events from %v to %v", evs[0].Type, evs[len(evs)-1].Type)
			}

			// the caller fixed pcm; the upstream sends mp3: refused before any header or audio
			pcmReq := strings.Replace(c.req, c.pcm, `"format":"pcm"`, 1)
			resp, out = post(t, gw.URL+c.path, []byte(pcmReq), c.headers...)
			// (MiniMax answers its errors with status 200 and the error in base_resp)
			if resp.Header.Get("Content-Type") == wire.ContentTypeSSE || bytes.Contains(out, []byte("data:")) {
				t.Fatalf("a contradicted format: %d %v %.300s", resp.StatusCode, resp.Header, out)
			}
			_, err := c.caller.ReadResponse(&http.Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: io.NopCloser(bytes.NewReader(out))})
			var ne *neutral.Error
			if !errors.As(err, &ne) || ne.Kind != neutral.ErrInvalidRequest || !strings.Contains(ne.Message, "output_format_mismatch") {
				t.Errorf("the refusal does not read as %s's invalid-request error naming the mismatch: %v %s", c.caller.Name(), err, out)
			}
		})
	}
}

// openrouterSpeechEndpoint is a catalog endpoint built in the test (not the embedded catalog): an
// OpenAI-shaped speech endpoint whose response_format default is pcm, as OpenRouter's POST /audio/speech
// states (https://openrouter.ai/openapi.json: response_format mp3|pcm, default pcm).
func openrouterSpeechEndpoint(t *testing.T, base string) catalog.Endpoint {
	t.Helper()
	var e catalog.Endpoint
	js := `{"key": "api", "base_url": "` + base + `", "dialects": ["openai.audio_speech"], "dialect_behavior": [
		{"dialect": "openai.audio_speech", "field_defaults": [{"field": "response_format", "value": "pcm"}]}]}`
	if err := json.Unmarshal([]byte(js), &e); err != nil {
		t.Fatal(err)
	}
	return e
}

// A caller writes an OpenAI speech request without response_format (mp3, by the OpenAI dialect's
// default); the gateway sends it on to an endpoint whose default is pcm. Checked with the caller's
// dialect as the source of defaults, the omission is default_differs; applying its action renders
// response_format mp3, which the upstream receives, and the caller gets the mp3 it meant.
func TestGatewaySpeechDefaultDiffers(t *testing.T) {
	audio := mp3Bytes(4000)
	up := newUpstream(t, 200, "audio/mpeg", audio)
	base := up.URL + "/api/v1"
	reseller := &catalog.Provider{Key: "openrouter", Sites: []catalog.Site{{Key: "main",
		Endpoints: []catalog.Endpoint{openrouterSpeechEndpoint(t, base)}}}}
	m := &catalog.Model{ID: "openai/gpt-4o-mini-tts", Dialect: openaispeech.Name, Provider: reseller}
	api := openaispeech.Speech

	var issues []dialect.Issue
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := api.Inbound(r)
		if err != nil {
			writeError(w, api, err)
			return
		}
		req, err := in.Decode()
		if err != nil {
			writeError(w, api, err)
			return
		}
		req.Model = m.ID
		c, err := api.Check(dialect.NewSnapshot(req), dialect.WithModel(m), dialect.WithSourceDefaults(dialect.DefaultContext{Dialect: api.Name()}))
		if err != nil {
			writeError(w, api, err)
			return
		}
		issues = c.Compatibility
		var acts []dialect.Action
		for _, is := range c.Compatibility {
			if is.Code == "default_differs" && len(is.Actions) > 0 {
				acts = append(acts, is.Actions[0])
			}
		}
		fixed, err := c.Apply(acts...)
		if err != nil {
			writeError(w, api, err)
			return
		}
		ureq, _, err := api.NewRequest(r.Context(), fixed, dialect.WithModel(m), dialect.WithBaseURL(base))
		if err != nil {
			writeError(w, api, err)
			return
		}
		resp, err := http.DefaultClient.Do(ureq)
		if err != nil {
			writeError(w, api, err)
			return
		}
		raw, err := api.ReadRawResponse(resp)
		if err != nil {
			writeError(w, api, err)
			return
		}
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.Write(raw.Body())
	}))
	defer gw.Close()

	req := codecFixture(t, "openai/speech", "request_openai.json")
	if bytes.Contains(req, []byte("response_format")) {
		t.Fatal("the fixture names a response_format")
	}
	resp, out := post(t, gw.URL+"/v1/audio/speech", req)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "audio/mpeg" || !bytes.Equal(out, audio) {
		t.Fatalf("%d %v: %d bytes", resp.StatusCode, resp.Header, len(out))
	}
	var differs *dialect.Issue
	for i := range issues {
		if issues[i].Code == "default_differs" {
			differs = &issues[i]
		}
	}
	if differs == nil || differs.Path != "output" || differs.Kind != dialect.Differs || differs.Scope != dialect.ScopeEndpoint {
		t.Fatalf("default_differs: %+v", issues)
	}
	var sent map[string]any
	if json.Unmarshal(up.gotBody, &sent) != nil || sent["response_format"] != "mp3" || sent["model"] != m.ID ||
		up.got.URL.Path != "/api/v1/audio/speech" {
		t.Fatalf("upstream got %s %s", up.got.URL.Path, up.gotBody)
	}
}

// An OpenAI embeddings answer (float, as the upstream sent it) is read record by record (ReadEmbeddings)
// and written to a caller who asked for base64 packing: the caller's packing, the same vectors (as
// float32, the base64 form's precision), the model and usage.
func TestGatewayEmbeddingsPacking(t *testing.T) {
	answer := codecFixture(t, "openai/embeddings", "response_openai.json")
	up := newUpstream(t, 200, "application/json", answer)
	api := embeddings.Embeddings
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := api.Inbound(r)
		if err != nil {
			writeError(w, api, err)
			return
		}
		req, err := in.Decode()
		if err != nil {
			writeError(w, api, err)
			return
		}
		upReq := *req
		upReq.Packing = neutral.PackJSON // the gateway's policy: the upstream is asked for floats
		ureq, _, err := api.NewRequest(r.Context(), &upReq, dialect.WithBaseURL(up.URL+"/v1"))
		if err != nil {
			writeError(w, api, err)
			return
		}
		resp, err := http.DefaultClient.Do(ureq)
		if err != nil {
			writeError(w, api, err)
			return
		}
		b, err := api.ReadEmbeddings(resp)
		if err != nil {
			writeError(w, api, err)
			return
		}
		defer b.Close()
		var vs []neutral.Vector
		for b.Next() {
			vs = append(vs, b.Vector().Clone())
		}
		if err := b.Err(); err != nil {
			writeError(w, api, err)
			return
		}
		out, err := b.Response()
		if err != nil {
			writeError(w, api, err)
			return
		}
		out.Vectors, out.Packing = vs, req.Packing
		body, _, err := api.EncodeResponse(w.Header(), out)
		if err != nil {
			writeError(w, api, err)
			return
		}
		w.Write(body)
	}))
	defer gw.Close()

	resp, out := post(t, gw.URL+"/v1/embeddings",
		[]byte(`{"input":"The food was delicious and the waiter...","model":"text-embedding-3-small","encoding_format":"base64"}`))
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, out)
	}
	var sent map[string]any
	if json.Unmarshal(up.gotBody, &sent) != nil || sent["encoding_format"] != "float" {
		t.Fatalf("upstream got %s", up.gotBody)
	}
	var got struct {
		Data []struct {
			Index     int
			Embedding json.RawMessage
		}
		Model string
		Usage struct{ PromptTokens, TotalTokens int } `json:"usage"`
	}
	if err := json.Unmarshal(out, &got); err != nil || len(got.Data) != 1 || got.Model != "text-embedding-3-small" {
		t.Fatalf("%s %v", out, err)
	}
	var b64 string
	if err := json.Unmarshal(got.Data[0].Embedding, &b64); err != nil {
		t.Fatalf("the embedding is not base64: %s", got.Data[0].Embedding)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) != 12 {
		t.Fatalf("%q %v", b64, err)
	}
	for i, want := range []float64{0.26726124, 0.53452248, 0.80178373} {
		if f := math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:])); f != float32(want) {
			t.Errorf("dimension %d: %v, want %v", i, f, float32(want))
		}
	}
	if !bytes.Contains(out, []byte(`"prompt_tokens":2`)) {
		t.Errorf("usage: %s", out)
	}
	// read back by the caller's dialect: packed as asked
	back, err := api.ReadResponse(upstream(out))
	if err != nil || back.Packing != neutral.PackBase64 || len(back.Vectors) != 1 || back.Vectors[0].Float[1] != float32(0.53452248) {
		t.Errorf("%+v %v", back, err)
	}
}
