package tts

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/jsonobjects"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// whole gathers a whole answer from its objects, as DecodeResponse and the audio body reader read them.
type whole struct {
	resp  neutral.SpeechResponse
	sents sentences
	ended bool
	kept  int64 // bytes kept besides the audio
	limit int64
}

// add reads one object; audio is appended to the answer's audio where keepAudio, else returned.
func (w *whole) add(d []byte, keepAudio bool) (audio []byte, err error) {
	if w.ended {
		return nil, fmt.Errorf("%s response: an object after the end object", Name)
	}
	o, err := scan(d)
	if err != nil {
		return nil, err
	}
	if o.failed("") {
		return nil, o.errorOf()
	}
	if o.other {
		if err := w.keepOthers(d); err != nil {
			return nil, err
		}
	}
	switch {
	case o.code == vsapi.Success:
		w.ended = true
		if o.usage != nil {
			if err := w.count(len(o.usage)); err != nil {
				return nil, err
			}
			if w.resp.Usage, err = readUsage(append([]byte(nil), o.usage...)); err != nil {
				return nil, err
			}
		}
		if o.message != nil && string(o.message) != `"ok"` {
			w.resp.Extra.Set(Name, "@message", append(json.RawMessage(nil), o.message...))
		}
	case o.audio != nil:
		if keepAudio {
			w.resp.Audio.Data, err = decodeAudio(w.resp.Audio.Data, o.audio)
			return nil, err
		}
		return o.audio, nil
	case o.sentence != nil:
		if err := w.count(len(o.sentence)); err != nil {
			return nil, err
		}
		e, err := w.sents.timing(o.sentence)
		if err != nil {
			return nil, err
		}
		w.resp.Sentences = append(w.resp.Sentences, e.Sentences...)
		w.resp.Words = append(w.resp.Words, e.Words...)
	}
	return nil, nil
}

// keepOthers keeps the members of an object the codec does not know in the answer's Extra (the first
// value of a name).
func (w *whole) keepOthers(d []byte) error {
	var err error
	_, serr := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		switch {
		case m.Is("code"), m.Is("message"), m.Is("data"), m.Is("sentence"), m.Is("usage"):
			return true
		}
		n := m.Name()
		if _, ok := w.resp.Extra.Of(Name)[n]; ok {
			return true
		}
		if err = w.count(m.End - m.Start); err != nil {
			return false
		}
		w.resp.Extra.Set(Name, n, append(json.RawMessage(nil), d[m.Start:m.End]...))
		return true
	})
	if serr != nil {
		return serr
	}
	return err
}

func (w *whole) count(n int) error {
	w.kept += int64(n)
	if w.limit > 0 && w.kept > w.limit {
		return fmt.Errorf("%s response: the objects besides the audio exceed %d bytes: %w", Name, w.limit, wire.ErrBodyTooLarge)
	}
	return nil
}

// DecodeResponse reads a whole answer, the unidirectional path's body read to its end: the audio joined,
// the sentences, the usage. An error object in it is returned as the error.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	g := whole{resp: neutral.SpeechResponse{Origin: Name}}
	if err := eachObject(w.Body, func(_ int, o []byte) error {
		_, err := g.add(o, true)
		return err
	}); err != nil {
		return nil, err
	}
	if !g.ended {
		return nil, wire.Truncated(Name, "the object of code 20000000")
	}
	return &g.resp, nil
}

// EncodeResponse writes a whole answer as the unidirectional path's body: the audio object, the sentence
// objects, the end object; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var b []byte
	if len(r.Audio.Data) > 0 {
		b = append(appendAudio(b, r.Audio.Data), '\n')
	}
	for i := range r.Sentences {
		s := &r.Sentences[i]
		b = appendSentence(append(b, timingHead...), s, wordsOf(s, r.Words, len(r.Sentences) == 1))
		b = append(b, "}\n"...)
	}
	b = appendEnd(b, r.Extra.Of(Name)["@message"], false, r.Usage)
	kept := r.Extra.Of(Name)
	if n := len(b); len(kept) > 0 {
		b = b[:n-1] // reopen the end object for the members kept
		for _, k := range wire.SortedKeys(kept) {
			if k[0] == '@' {
				continue
			}
			b = append(appendString(append(b, ','), k), ':')
			b = append(b, kept[k]...)
		}
		b = append(b, '}')
	}
	b = append(b, '\n')
	w := wire.JSONResponse(b)
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

// ---------------------------------------------------------------- whole answers as they arrive

// NewAudioBodyReader reads a whole answer as it arrives: each audio object's base64 is decoded when read,
// so neither the body nor the audio is held whole. The sentences, the usage and the members the codec
// does not know are kept, up to limits.Rest bytes (0: no bound), for Response.
func (codec) NewAudioBodyReader(r io.Reader, sc wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	return &audioBody{r: jsonobjects.NewReader(r, wire.Buffers{}), f: startFormat(sc),
		g: whole{resp: neutral.SpeechResponse{Origin: Name}, limit: limits.Rest}}
}

type audioBody struct {
	r       *jsonobjects.Reader
	f       neutral.AudioFormat
	g       whole
	buf     []byte
	pending []byte
	err     error
}

// step reads the next object.
func (b *audioBody) step() error {
	ev, err := b.r.Next()
	if err == io.EOF {
		return wire.Truncated(Name, "the object of code 20000000")
	}
	if err != nil {
		return err
	}
	audio, err := b.g.add(ev.Data, false)
	if err != nil {
		return err
	}
	if audio != nil {
		if b.buf, err = decodeAudio(b.buf[:0], audio); err != nil {
			return err
		}
		b.pending = b.buf
	}
	return nil
}

func (b *audioBody) fail(err error) error {
	if b.err == nil {
		b.err = err
		b.r.Close()
		b.buf, b.pending = nil, nil
	}
	return b.err
}

func (b *audioBody) Read(p []byte) (int, error) {
	for len(b.pending) == 0 {
		if b.err != nil {
			return 0, b.err
		}
		if b.g.ended {
			b.r.Close()
			b.buf = nil
			return 0, io.EOF
		}
		if err := b.step(); err != nil {
			return 0, b.fail(err)
		}
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

// Format is the asked format through the table (the answer does not state it).
func (b *audioBody) Format() (neutral.AudioFormat, error) { return b.f, nil }

// Response reads the answer to its end, passing over the audio not read yet.
func (b *audioBody) Response() (*neutral.SpeechResponse, error) {
	for !b.g.ended {
		if b.err != nil {
			break
		}
		b.pending = nil
		if err := b.step(); err != nil {
			b.fail(err)
		}
	}
	if b.err != nil && !errors.Is(b.err, io.EOF) {
		return nil, b.err
	}
	b.r.Close()
	b.buf, b.pending = nil, nil
	r := b.g.resp
	r.Format = b.f
	return &r, nil
}

// Close gives up the reader's buffers.
func (b *audioBody) Close() error {
	b.r.Close()
	b.buf, b.pending = nil, nil
	return nil
}
