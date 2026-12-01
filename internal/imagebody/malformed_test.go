package imagebody

import (
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// decode reads the rest of a body as a codec would, failing where it is not JSON.
func decode(body []byte, _ []bool) (*neutral.ImageResponse, error) {
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	return &neutral.ImageResponse{}, nil
}

// readAll reads every image and then the rest, giving the first error.
func readAll(r io.Reader) error {
	br := New(r, "test", decode)
	for {
		_, data, err := br.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if _, err := io.ReadAll(data); err != nil {
			return err
		}
	}
	_, err := br.Response()
	return err
}

// What the answer gets wrong is ErrMalformedBody, in an image's string as anywhere else; a body cut short
// and a failing reader are not.
func TestMalformedBody(t *testing.T) {
	for _, body := range []string{
		`{"data":[{"b64_json":"aGVs` + `\q` + `bG8="}]}`,
		`{"data":[{"b64_json":"aGVs` + `\uZZZZ` + `"}]}`,
		`{"data":[{"b64_json":"aGVs` + "\n" + `bG8="}]}`,
		`{"data":[{"b64_json":"aGVs` + "\t" + `\n` + `bG8="}]}`,
		`{"data":[{"b64_json":"no*base64"}]}`,
		`{"data":[{"url":"https://example.com/` + "\n" + `i.png"}]}`,
		`{"data":[{"b64_json":"aGVsbG8="}],"usage":{"a":}}`,
		`{"data":[{"b64_json":"aGVsbG8"}]}`,
		`{"data":[{"b64_json":"aGVsbG8="}],"created":]}`,
		`{"data":[{"b64_json":"aGVsbG8="}]}x`,
		`{"data":[{"b64_json":"aGVsbG8="} {"b64_json":"aGVsbG8="}]}`,
	} {
		if err := readAll(strings.NewReader(body)); !errors.Is(err, wire.ErrMalformedBody) {
			t.Errorf("%q: %v", body, err)
		}
	}
	for _, body := range []string{`{"data":[{"b64_json":"aGVs`, `{"data":[{"b64_json":"aGVsbG8="}],"created":1`} {
		if err := readAll(strings.NewReader(body)); errors.Is(err, wire.ErrMalformedBody) || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%q: %v", body, err)
		}
	}
	failing := io.MultiReader(strings.NewReader(`{"data":[{"b64_json":"aGVs`), errReader{})
	if err := readAll(failing); errors.Is(err, wire.ErrMalformedBody) || !errors.Is(err, errStorage) {
		t.Errorf("a failing reader: %v", err)
	}
	if err := readAll(strings.NewReader(`{"data":[{"b64_json":"aGVs` + `\n` + `bG8=","url":"u` + `\/` + `"}]}`)); err != nil {
		t.Errorf("escapes JSON allows: %v", err)
	}
}

var errStorage = errors.New("storage failed")

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errStorage }

// stop finds what a byte-at-a-time search finds.
func TestStop(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	alphabet := []byte{'a', 'Z', 0xc3, 0xa9, 0x7f, 0x20, 0x1f, 0x00, '"', '\\', 0x80, 0xff}
	for n := 0; n < 2000; n++ {
		b := make([]byte, r.Intn(40))
		for i := range b {
			b[i] = 'a'
			if r.Intn(8) == 0 {
				b[i] = alphabet[r.Intn(len(alphabet))]
			}
		}
		want := -1
		for i, c := range b {
			if c == '"' || c == '\\' || c < 0x20 {
				want = i
				break
			}
		}
		if got := stop(b); got != want {
			t.Fatalf("%q: %d, want %d", b, got, want)
		}
	}
}

// An error within an image's string stays: a caller going on to the next image or the rest gets it again,
// and an image left unread is still decoded, its bad base64 an error.
func TestMalformedBodySticks(t *testing.T) {
	for _, body := range []string{"{\"data\":[{\"b64_json\":\"aGVs\x01bG8=\"}]}", `{"data":[{"b64_json":"no*base64"}]}`} {
		br := New(strings.NewReader(body), "test", decode)
		_, data, err := br.Next()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(data); !errors.Is(err, wire.ErrMalformedBody) {
			t.Errorf("%q: %v", body, err)
		}
		if _, err := br.Response(); !errors.Is(err, wire.ErrMalformedBody) {
			t.Errorf("%q, the rest: %v", body, err)
		}
		br = New(strings.NewReader(body), "test", decode)
		if _, _, err := br.Next(); err != nil {
			t.Fatal(err)
		}
		if _, err := br.Keys(); !errors.Is(err, wire.ErrMalformedBody) {
			t.Errorf("%q, unread: %v", body, err)
		}
	}
	// a failing reader after a backslash is its error, not a cut body
	failing := io.MultiReader(strings.NewReader(`{"data":[{"b64_json":"aGVs`+`\`), errReader{})
	if err := readAll(failing); !errors.Is(err, errStorage) || errors.Is(err, wire.ErrMalformedBody) {
		t.Errorf("a failing reader after an escape: %v", err)
	}
}
