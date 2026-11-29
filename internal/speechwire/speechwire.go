// Package speechwire is what the speech codecs share: the loss rule of a stream encoder, the check of a
// start event against the descriptor the headers were written from, and a server-sent-event writer of
// audio deltas parameterised by a dialect's event and field names.
package speechwire

import (
	"encoding/base64"
	"fmt"
	"io"
	"slices"
	"strconv"

	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Lose reports a loss of code at path to opt.Diag, and returns a *wire.Refused (nothing of the event is
// to be written) unless the caller allowed the code (or opt.ListLoss).
func Lose(opt wire.ResponseOptions, code, path, format string, args ...any) error {
	is := wire.Issue{Code: code, Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path, Message: fmt.Sprintf(format, args...)}
	if opt.Diag != nil {
		opt.Diag.Add(is)
	}
	if _, ok := slices.BinarySearch(opt.AllowLoss, code); ok || opt.ListLoss {
		return nil
	}
	return &wire.Refused{Issues: []wire.Issue{is}}
}

// CheckStart refuses a start event whose format contradicts the descriptor the headers were written from:
// the bytes would not be what the headers say.
func CheckStart(d wire.StreamDescriptor, e *neutral.SpeechEvent) error {
	if d.Format != nil && e.Format != nil {
		if f := d.Format.Conflict(*e.Format); f != "" {
			return fmt.Errorf("output_format_mismatch: the stream's audio has another %s than its headers say", f)
		}
	}
	return nil
}

// Names are a dialect's audio event names and fields.
type Names struct {
	// Delta and Done are the event types (written as the event name and as the data's type member).
	Delta, Done string
	// Audio is the delta's member holding base64 audio.
	Audio string
	// Usage writes the done event's usage object's members (after `{`); nil: the done event has none.
	Usage func(b []byte, u *neutral.Usage) []byte
}

// SSEEncoder writes a speech stream as server-sent audio deltas and a done event, through buffers it
// reuses: start and heartbeats write nothing of their own (a heartbeat a comment), audio a delta, usage
// is kept for the done event, timings are a loss (speech_timing), errors are refused (stream_error: the
// dialects using it document no error event).
type SSEEncoder struct {
	w     *sse.Writer
	n     Names
	opt   wire.ResponseOptions
	d     wire.StreamDescriptor
	usage *neutral.Usage
	b     []byte
	done  bool
}

// NewSSEEncoder writes to w.
func NewSSEEncoder(w io.Writer, n Names, opt wire.ResponseOptions, d wire.StreamDescriptor) *SSEEncoder {
	return &SSEEncoder{w: sse.NewWriter(w), n: n, opt: opt, d: d}
}

func (e *SSEEncoder) Write(ev neutral.SpeechEvent) error {
	switch ev.Type {
	case neutral.SpeechStart:
		return CheckStart(e.d, &ev)
	case neutral.SpeechAudio:
		b := append(e.b[:0], `{"type":"`...)
		b = append(append(b, e.n.Delta...), `","`...)
		b = append(append(b, e.n.Audio...), `":"`...)
		b = base64.StdEncoding.AppendEncode(b, ev.Audio)
		b = append(b, `"}`...)
		e.b = b
		return e.w.Write(e.n.Delta, b)
	case neutral.SpeechTiming:
		return Lose(e.opt, "speech_timing", "words", "the dialect's speech stream carries no timings")
	case neutral.SpeechUsage:
		e.usage = ev.Usage
	case neutral.SpeechEnd:
		if ev.Usage != nil {
			e.usage = ev.Usage
		} else if ev.Response != nil && ev.Response.Usage != nil {
			e.usage = ev.Response.Usage
		}
		return e.writeDone()
	case neutral.SpeechHeartbeat:
		return e.w.Comment("")
	case neutral.SpeechError:
		return Lose(e.opt, "stream_error", "error", "the dialect documents no error event")
	}
	return nil
}

func (e *SSEEncoder) writeDone() error {
	if e.done {
		return nil
	}
	e.done = true
	b := append(e.b[:0], `{"type":"`...)
	b = append(append(b, e.n.Done...), '"')
	if e.usage != nil {
		if e.n.Usage == nil {
			if err := Lose(e.opt, "usage_field", "usage", "the dialect's done event carries no usage"); err != nil {
				return err
			}
		} else {
			b = append(b, `,"usage":{`...)
			b = append(e.n.Usage(b, e.usage), '}')
		}
	}
	b = append(b, '}')
	e.b = b
	return e.w.Write(e.n.Done, b)
}

// Close ends the stream with the done event, if the end event did not write it.
func (e *SSEEncoder) Close() error { return e.writeDone() }

// AppendInt appends `"name":n` with a leading comma when b does not end an opening brace.
func AppendInt(b []byte, name string, n int) []byte {
	if len(b) > 0 && b[len(b)-1] != '{' {
		b = append(b, ',')
	}
	b = append(append(append(b, '"'), name...), `":`...)
	return strconv.AppendInt(b, int64(n), 10)
}
