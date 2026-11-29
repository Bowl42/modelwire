package crosstest

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/dashscope/speechsynthesizer"
	"github.com/Bowl42/modelwire/dialect/minimax/t2a"
	openaispeech "github.com/Bowl42/modelwire/dialect/openai/speech"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// P-2 (Wave 0.5): raw audio read as events and written as another dialect's server-sent events, through
// one StreamDescriptor resolved before any header; Stream.Start's read-ahead; MiniMax passthrough with
// large audio events.

func speechResponse(contentType string, body []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}},
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}
}

// mp3Bytes is a body of n bytes of "audio".
func mp3Bytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>8)
	}
	return b
}

func audioOf(t *testing.T, s *dialect.Stream[neutral.SpeechEvent]) ([]byte, []neutral.SpeechEvent) {
	t.Helper()
	var audio []byte
	var evs []neutral.SpeechEvent
	for s.Next() {
		e := s.Event()
		audio = append(audio, e.Audio...)
		e.Audio = nil
		evs = append(evs, e)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return audio, evs
}

// OpenAI raw mp3 → ReadStream(ForRequest) → Start (format from the header and the asked response_format)
// → DescribeStream for a caller who asked for events → the server-sent events of DashScope's
// SpeechSynthesizer and of MiniMax's t2a (which never writes the aggregate repeat of the audio, so its
// loss is allowed); read back, the audio is the same bytes and the end event ends each stream.
func TestSpeechRawToSSE(t *testing.T) {
	audio := mp3Bytes(200_000)
	upReq := &neutral.SpeechRequest{Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}},
		Output: neutral.AudioFormat{Codec: "mp3"}, Stream: neutral.FramingRaw}
	for _, to := range []*dialect.Speech{speechsynthesizer.SpeechSynthesizer, t2a.T2A} {
		t.Run(to.Name(), func(t *testing.T) {
			up := openaispeech.Speech.ReadStream(speechResponse("audio/mpeg", audio), dialect.ForRequest(upReq))
			defer up.Close()
			start, err := up.Start()
			if err != nil {
				t.Fatal(err)
			}
			want := neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}
			if start.Type != neutral.SpeechStart || start.Format == nil || *start.Format != want {
				t.Fatalf("start %+v", start)
			}
			in := &neutral.SpeechRequest{Text: "hi", Output: neutral.AudioFormat{Codec: "mp3"}, Stream: neutral.FramingEvents}
			d, err := to.DescribeStream(in, &start)
			if err != nil {
				t.Fatal(err)
			}
			if d.Requested != neutral.FramingEvents || d.Resolved != neutral.FramingEvents || d.ContentType != wire.ContentTypeSSE ||
				d.Basis != dialect.FormatAgreed || *d.Format != want {
				t.Fatalf("descriptor %+v", d)
			}
			h := http.Header{}
			to.ResponseHeader(h, d)
			var out bytes.Buffer
			sw := to.NewStreamWriter(&out, d, dialect.WithResponseLoss("aggregated_audio"))
			n := 0
			for up.Next() {
				if err := sw.Write(up.Event()); err != nil {
					t.Fatal(err)
				}
				n++
			}
			if err := up.Err(); err != nil {
				t.Fatal(err)
			}
			if err := sw.Close(); err != nil {
				t.Fatal(err)
			}
			if h.Get("Content-Type") != wire.ContentTypeSSE {
				t.Errorf("Content-Type %q", h.Get("Content-Type"))
			}
			back := to.ReadStream(speechResponse(wire.ContentTypeSSE, out.Bytes()), dialect.ForRequest(in))
			got, evs := audioOf(t, back)
			if !bytes.Equal(got, audio) {
				t.Errorf("%d bytes of audio read back, want %d", len(got), len(audio))
			}
			if last := evs[len(evs)-1]; last.Type != neutral.SpeechEnd {
				t.Errorf("last event %+v", last)
			}
			t.Logf("%d upstream events, %d bytes of SSE", n, out.Len())
		})
	}
}

// The descriptor's rules: the observed format says what the bytes are and a contradicting caller is
// refused (output_format_mismatch); raw output needs a known media type (output_format_unknown) unless the
// caller names it; requested and resolved framing; a framing the dialect does not write is refused.
func TestDescribeStream(t *testing.T) {
	audio := mp3Bytes(100)
	start := func(ct string, req *neutral.SpeechRequest) neutral.SpeechEvent {
		var opts []dialect.ReadOption
		if req != nil {
			opts = append(opts, dialect.ForRequest(req))
		}
		s := openaispeech.Speech.ReadStream(speechResponse(ct, audio), opts...)
		e, err := s.Start()
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	code := func(err error) string {
		var ie *dialect.IssueError
		if errors.As(err, &ie) && len(ie.Issues) == 1 {
			return ie.Issues[0].Code
		}
		return fmt.Sprint(err)
	}
	mp3 := start("audio/mpeg", nil)
	// the caller fixed opus; the upstream sends mp3
	if _, err := openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "opus"}, Stream: neutral.FramingRaw}, &mp3); code(err) != "output_format_mismatch" {
		t.Errorf("a contradicted format: %v", err)
	}
	// raw out of raw in, the format observed
	d, err := openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{Stream: neutral.FramingRaw}, &mp3)
	if err != nil || d.ContentType != "audio/mpeg" || d.Basis != dialect.FormatObserved {
		t.Errorf("raw from mp3: %+v %v", d, err)
	}
	// nothing tells the format: raw output is refused, unless the caller names its Content-Type
	unknown := start("application/octet-stream", nil)
	if unknown.Format == nil || !unknown.Format.IsZero() {
		t.Fatalf("the start of an untyped body: %+v", unknown.Format)
	}
	if _, err := openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{Stream: neutral.FramingRaw}, &unknown); code(err) != "output_format_unknown" {
		t.Errorf("an unknown format: %v", err)
	}
	if d, err := openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{Stream: neutral.FramingRaw}, &unknown, dialect.WithContentType("audio/x-caller")); err != nil || d.ContentType != "audio/x-caller" {
		t.Errorf("a named Content-Type: %+v %v", d, err)
	}
	// little-endian PCM has no registered media type: raw out is refused, events are fine
	pcm := start("application/octet-stream", &neutral.SpeechRequest{Output: neutral.AudioFormat{Container: "none", Codec: "pcm"}, Stream: neutral.FramingRaw})
	if pcm.Format.PCM == nil || *pcm.Format.SampleRate != 24000 {
		t.Fatalf("pcm through the documented table: %+v", pcm.Format)
	}
	if _, err := openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{Stream: neutral.FramingRaw}, &pcm); code(err) != "output_format_unknown" {
		t.Errorf("raw s16le: %v", err)
	}
	if d, err := t2a.T2A.DescribeStream(&neutral.SpeechRequest{Stream: neutral.FramingEvents}, &pcm); err != nil || d.Basis != dialect.FormatObserved {
		t.Errorf("events of s16le: %+v %v", d, err)
	}
	// from the request alone where it fixes the format
	if d, err := openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}, Stream: neutral.FramingRaw}, nil); err != nil || d.Basis != dialect.FormatRequested || d.ContentType != "audio/mpeg" {
		t.Errorf("requested only: %+v %v", d, err)
	}
	// MiniMax writes events only, OpenAI raw only (its event shapes are not documented)
	if _, err := openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{Stream: neutral.FramingEvents}, &mp3); code(err) != "stream_unsupported" {
		t.Errorf("events from a raw-only dialect: %v", err)
	}
	if _, err := t2a.T2A.DescribeStream(&neutral.SpeechRequest{Stream: neutral.FramingRaw}, &mp3); code(err) != "stream_unsupported" {
		t.Errorf("raw from an events-only dialect: %v", err)
	}
	if _, err := openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{}, &mp3); err == nil {
		t.Error("a request that asks for no stream is described")
	}
	// a writer whose descriptor resolves nothing it writes refuses every event
	sw := t2a.T2A.NewStreamWriter(io.Discard, dialect.StreamDescriptor{})
	if err := sw.Write(neutral.SpeechEvent{Type: neutral.SpeechStart}); err == nil {
		t.Error("a writer without a descriptor wrote")
	}
	// the raw writer refuses a start that contradicts its headers
	d, _ = openaispeech.Speech.DescribeStream(&neutral.SpeechRequest{Stream: neutral.FramingRaw}, &mp3)
	if err := openaispeech.Speech.NewStreamWriter(io.Discard, d).Write(pcm); err == nil {
		t.Error("the raw writer took a start of another format")
	}
}

// minimaxChunk is one t2a stream chunk.
func minimaxChunk(status int, audio []byte, extra string) string {
	s := fmt.Sprintf(`{"data":{"audio":"%s","status":%d,"ced":""}`, hex.EncodeToString(audio), status)
	if extra != "" {
		s += `,"extra_info":` + extra
	}
	return "data: " + s + `,"trace_id":"t1","base_resp":{"status_code":0,"status_msg":"success"}}` + "\n\n"
}

const minimaxExtra = `{"audio_length":12910,"audio_sample_rate":32000,"audio_size":2000,"bitrate":128000,"audio_format":"mp3","audio_channel":1,"usage_characters":163}`

// minimaxStream is a t2a stream of n audio chunks of size bytes, the first carrying extra_info where
// extraFirst, ending with the status-2 chunk that repeats the whole audio.
func minimaxStream(n, size int, extraFirst bool) ([]byte, []byte) {
	var b strings.Builder
	var all []byte
	for i := range n {
		a := mp3Bytes(size)
		a[0] = byte(i)
		all = append(all, a...)
		extra := ""
		if i == 0 && extraFirst {
			extra = minimaxExtra
		}
		b.WriteString(minimaxChunk(1, a, extra))
	}
	b.WriteString(minimaxChunk(2, all, minimaxExtra))
	return []byte(b.String()), all
}

// Stream.Start (reviewer exit criterion 2): it reads ahead to the first usable start metadata, keeps what
// it read for Next (Start consumes nothing: Next yields every event, the start event included), and
// respects errors and limits: a heartbeat first, an error first, EOF before any format, a flood of
// heartbeats, and a first chunk split into the start event and its audio.
func TestStreamStart(t *testing.T) {
	asked := &neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "mp3", SampleRate: ptrTo(24000)}, Stream: neutral.FramingEvents}
	read := func(body string) *dialect.Stream[neutral.SpeechEvent] {
		return t2a.T2A.ReadStream(speechResponse(wire.ContentTypeSSE, []byte(body)), dialect.ForRequest(asked))
	}
	stream, audio := minimaxStream(3, 1000, true)

	t.Run("heartbeat first", func(t *testing.T) {
		s := read(": ping\n\n" + string(stream))
		start, err := s.Start()
		if err != nil || start.Type != neutral.SpeechStart {
			t.Fatal(start, err)
		}
		// the first chunk's extra_info states the format; the request fills nothing it states
		if f := start.Format; f.Container != "mpeg_audio" || *f.SampleRate != 32000 || *f.Channels != 1 {
			t.Errorf("format %+v", f)
		}
		again, err2 := s.Start()
		if err2 != nil || again.Format != start.Format {
			t.Error("Start again gave another event")
		}
		var types []neutral.SpeechEventType
		var got []byte
		for s.Next() {
			types = append(types, s.Event().Type)
			got = append(got, s.Event().Audio...)
			if s.Event().Type == neutral.SpeechHeartbeat && string(s.Raw().Data) != "ping" {
				t.Errorf("the heartbeat's wire event %q", s.Raw().Data)
			}
		}
		want := []neutral.SpeechEventType{"heartbeat", "start", "audio", "audio", "audio", "end"}
		if fmt.Sprint(types) != fmt.Sprint(want) || s.Err() != nil {
			t.Errorf("events %v, err %v; want %v", types, s.Err(), want)
		}
		if !bytes.Equal(got, audio) {
			t.Errorf("audio %d bytes, want %d (the aggregate is not read as audio)", len(got), len(audio))
		}
	})
	t.Run("format from the request", func(t *testing.T) {
		plain, _ := minimaxStream(2, 10, false)
		s := read(string(plain))
		start, err := s.Start()
		if err != nil || start.Format.Container != "mpeg_audio" || *start.Format.SampleRate != 24000 {
			t.Fatal(start.Format, err)
		}
	})
	t.Run("error first", func(t *testing.T) {
		s := read(`data: {"base_resp":{"status_code":1002,"status_msg":"rate limited"}}` + "\n\n")
		_, err := s.Start()
		var ne *neutral.Error
		if !errors.As(err, &ne) || ne.Message != "rate limited" {
			t.Fatalf("%v", err)
		}
		if !s.Next() || s.Event().Type != neutral.SpeechError {
			t.Fatal("Next does not yield the error event")
		}
		if s.Next() || !errors.As(s.Err(), &ne) {
			t.Errorf("after the error event: %v", s.Err())
		}
	})
	t.Run("EOF before any format", func(t *testing.T) {
		s := read(": ping\n\n")
		_, err := s.Start()
		if !errors.Is(err, wire.ErrTruncated) {
			t.Fatalf("%v", err)
		}
		if !s.Next() || s.Event().Type != neutral.SpeechHeartbeat {
			t.Fatal("the heartbeat read ahead is not yielded")
		}
		if s.Next() || !errors.Is(s.Err(), wire.ErrTruncated) {
			t.Errorf("the end: %v", s.Err())
		}
	})
	t.Run("heartbeat flood", func(t *testing.T) {
		s := read(strings.Repeat(": ping\n\n", 100) + string(stream))
		if _, err := s.Start(); !errors.Is(err, dialect.ErrNoStartEvent) {
			t.Fatalf("%v", err)
		}
		n := 0
		for s.Next() {
			n++
		}
		if n != 64 || !errors.Is(s.Err(), dialect.ErrNoStartEvent) {
			t.Errorf("%d events yielded, %v", n, s.Err())
		}
	})
	t.Run("one upstream event", func(t *testing.T) {
		// Start of a stream whose first chunk carries audio reads that chunk only
		s := read(string(stream))
		if _, err := s.Start(); err != nil {
			t.Fatal(err)
		}
		if !s.Ready() {
			t.Error("the first chunk's audio is not kept at hand")
		}
	})
	t.Run("Start after Next", func(t *testing.T) {
		// Next yields the start event (nothing is pending, nothing has ended): Start is still refused, and
		// reads nothing (the next event is the first chunk's audio, kept at hand)
		s := read(string(stream))
		if !s.Next() || s.Event().Type != neutral.SpeechStart {
			t.Fatal("the first event is not the start")
		}
		if _, err := s.Start(); err == nil {
			t.Error("Start after Next")
		}
		if !s.Next() || s.Event().Type != neutral.SpeechAudio {
			t.Errorf("Start read on: %v", s.Event().Type)
		}
	})
	t.Run("images have no start", func(t *testing.T) {
		img := chatAPIImages(t)
		s := img.ReadStream(speechResponse(wire.ContentTypeSSE, nil))
		if _, err := s.Start(); !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%v", err)
		}
	})
}

func chatAPIImages(t *testing.T) *dialect.Images {
	a, err := dialect.Lookup[*dialect.Images]("openai.images_generations")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func ptrTo[T any](v T) *T { return &v }

// MiniMax passthrough of large audio events: each chunk's hex spanned as Facts.Media, the aggregate not;
// the final usage read and added to; the bytes forwarded as they came.
func TestSpeechPassthrough(t *testing.T) {
	stream, audio := minimaxStream(10, 50_000, false) // 100 KB of hex per chunk
	raw := t2a.T2A.ReadRaw(speechResponse(wire.ContentTypeSSE, stream), dialect.WithPatch(patch.New()))
	defer raw.Close()
	var out bytes.Buffer
	w := t2a.T2A.NewRawWriter(&out)
	var media []byte
	for raw.Next() {
		f := raw.Facts()
		if f.MediaEncoding == "hex" {
			b, err := hex.DecodeString(string(raw.Event().Data[f.Media.Start:f.Media.End]))
			if err != nil {
				t.Fatal(err)
			}
			media = append(media, b...)
		}
		if f.FinalUsage {
			if err := raw.AddUsage(patch.Member{Name: "charge", Value: []byte(`"0.01"`)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Write(raw.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(media, audio) {
		t.Errorf("media spans %d bytes, want %d", len(media), len(audio))
	}
	if u := raw.Usage(); u.Units["text_in_characters"] != "163" || raw.UsageStatus() != neutral.UsageReported {
		t.Errorf("usage %+v", u)
	}
	want := bytes.Replace(stream, []byte(`"usage_characters":163}`), []byte(`"usage_characters":163,"charge":"0.01"}`), 1)
	if !bytes.Equal(out.Bytes(), want) {
		t.Errorf("forwarded bytes differ")
	}
}

// Start on every chat dialect's sample stream: it finds the start event and consumes nothing (Next yields
// the same events as without it).
func TestStartChat(t *testing.T) {
	for _, d := range chats(t) {
		if len(d.chatDialect.streams) == 0 {
			continue
		}
		a := chatAPI(t, d.name)
		stream := streamBytes(t, d.chatDialect.streams[0])
		plain := a.ReadStream(upstream(stream))
		var want []string
		for plain.Next() {
			want = append(want, string(plain.Event().Type))
		}
		s := a.ReadStream(upstream(stream))
		if _, err := s.Start(); err != nil {
			t.Errorf("%s: %v", d.name, err)
			continue
		}
		var got []string
		for s.Next() {
			got = append(got, string(s.Event().Type))
		}
		if fmt.Sprint(got) != fmt.Sprint(want) || fmt.Sprint(s.Err()) != fmt.Sprint(plain.Err()) {
			t.Errorf("%s: with Start %v (%v), without %v (%v)", d.name, got, s.Err(), want, plain.Err())
		}
	}
}
