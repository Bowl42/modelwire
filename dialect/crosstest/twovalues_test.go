package crosstest

import (
	"bytes"
	"errors"
	"os"
	"regexp"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
)

// An event that says what the stream commits to (its usage, an error, its end) whose data is two JSON
// values run together ({...}{...}) is no event of its dialect, whatever its first value says: it is
// Malformed, and nothing of it, its usage least of all, is taken. So every event of every sample, each
// with {} after it: none commits the stream to anything, and the stream has no usage.
func TestTwoValuesEvents(t *testing.T) {
	sseData := regexp.MustCompile(`(?m)^(data: ?\{.*)\}$`)
	lineData := regexp.MustCompile(`(?m)^(\{.*)\}\s*$`)
	// {} after the object, and a member whose scalar a quote follows, which a reader that stops a
	// scalar at a delimiter ends the object within ({"x":0"}{"}), and one that counts brackets does not
	for _, tail := range []string{"}{}", `,"x":0"}{"}`} {
		for _, d := range chats(t) {
			raw, err := dialect.Lookup[rawReading](d.name)
			if err != nil {
				continue
			}
			for _, s := range d.chatDialect.streams {
				var b []byte
				switch s.as {
				case sse:
					b = sseData.ReplaceAll(read(t, s.file), []byte("${1}"+tail))
				case chunks:
					b = framed(t, s, lineData.ReplaceAll(read(t, s.file), []byte("${1}"+tail)))
				default:
					continue // an AWS event stream's payloads are its framing's
				}
				rs := raw.ReadRaw(upstream(b), dialect.WithForwardMalformed())
				n, bad := 0, 0
				for rs.Next() {
					f := rs.Facts()
					if ev := rs.Event(); ev.Comment || bytes.Equal(bytes.TrimSpace(ev.Data), []byte("[DONE]")) {
						continue
					}
					n++
					if f.Malformed {
						bad++
					} else if f.Usage || f.FinalUsage || f.UsageErr != nil || f.Terminal || f.Complete || f.Stop != "" || f.Error != nil {
						t.Errorf("%s %s: event %d of two values taken: %+v", d.name, s.file, n, f)
					}
				}
				if u := rs.Usage(); bad == 0 || u.InputTokens != 0 || u.OutputTokens != 0 || u.Reported != 0 {
					t.Errorf("%s %s %s: %d of %d events malformed, usage %+v", d.name, s.file, tail, bad, n, u)
				}
			}
		}
	}
}

// A whole body of two values run together is not an answer of the dialect.
func TestTwoValuesBodies(t *testing.T) {
	for _, d := range chats(t) {
		a, err := dialect.Lookup[interface {
			ScanResponse(body []byte, opts ...dialect.ReadOption) (*dialect.RawResponse, error)
		}](d.name)
		if err != nil {
			continue
		}
		for _, f := range d.responses {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.ScanResponse(b); err != nil {
				t.Fatalf("%s %s: %v", d.name, f, err)
			}
			b = bytes.TrimSpace(b)
			for _, two := range [][]byte{append(bytes.Clone(b), `{"usage":{}}`...), append(bytes.Clone(b[:len(b)-1]), `,"x":0"}{"}`...)} {
				if _, err := a.ScanResponse(two); !errors.Is(err, wire.ErrNotDialectBody) {
					t.Errorf("%s %s: two values (%.20q): %v", d.name, f, two[len(two)-12:], err)
				}
			}
		}
	}
}
