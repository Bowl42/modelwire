package images

import (
	"bytes"
	"encoding/base64"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The OpenAPI document's url answer: the image's signed URL is Media.URL, expires_at stays in Extra, and
// it encodes back the same.
func TestResponseURL(t *testing.T) {
	body := read(t, "response_url.json")
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	m := r.Images[0].Media
	if !strings.HasPrefix(m.URL, "https://storage.googleapis.com/") || m.Data != nil || m.MIMEType != "image/png" || r.Extra.Of(Name)["expires_at"] == nil {
		t.Errorf("%+v %+v", m, r.Extra)
	}
	out, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	jsontest.Same(t, "response", body, out.Body)
}

// Deliver is response_format both ways; a value OpenRouter does not list stays in Extra.
func TestResponseFormat(t *testing.T) {
	for _, c := range []struct {
		body string
		want neutral.Delivery
	}{{`{"model":"m","prompt":"p","response_format":"url"}`, neutral.DeliverURL},
		{`{"model":"m","prompt":"p","response_format":"b64_json"}`, neutral.DeliverData},
		{`{"model":"m","prompt":"p","response_format":"png"}`, ""}} {
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: []byte(c.body)})
		if err != nil || r.Deliver != c.want {
			t.Fatalf("%s: %v %q", c.body, err, r.Deliver)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(err, d.Issues)
		}
		jsontest.Same(t, c.body, []byte(c.body), w.Body.Flat())
	}
}

// A body read as it arrives gives what DecodeResponse gives, the bytes by Next.
func TestImageBodyReader(t *testing.T) {
	for _, name := range []string{"response.json", "response_url.json"} {
		body := read(t, name)
		whole, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		br := codec{}.NewImageBodyReader(bytes.NewReader(body))
		var got [][]byte
		for {
			_, data, err := br.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(name, err)
			}
			b, err := io.ReadAll(data)
			if err != nil {
				t.Fatal(name, err)
			}
			got = append(got, b)
		}
		r, err := br.Response()
		if err != nil {
			t.Fatal(name, err)
		}
		for i := range whole.Images {
			if whole.Images[i].Media.Data != nil {
				if len(got) == 0 || !bytes.Equal(got[0], whole.Images[i].Media.Data) {
					t.Errorf("%s: image %d bytes %q", name, i, got)
				}
				got = got[1:]
				whole.Images[i].Media.Data = nil
			}
		}
		if !reflect.DeepEqual(r, whole) {
			t.Errorf("%s:\n%+v\nwant\n%+v", name, r, whole)
		}
	}
}

// An image with bad base64 fails at that image: the ones before it are read whole.
func TestImageBodyReaderBadImage(t *testing.T) {
	good := base64.StdEncoding.EncodeToString([]byte("first image"))
	body := `{"created":1,"data":[{"b64_json":"` + good + `","media_type":"image/png"},{"b64_json":"no*base64"},{"b64_json":"` + good + `"}]}`
	br := codec{}.NewImageBodyReader(strings.NewReader(body))
	i, data, err := br.Next()
	if err != nil || i != 0 {
		t.Fatal(i, err)
	}
	if b, err := io.ReadAll(data); err != nil || string(b) != "first image" {
		t.Fatalf("%q %v", b, err)
	}
	i, data, err = br.Next()
	if err != nil || i != 1 {
		t.Fatal(i, err)
	}
	if _, err := io.ReadAll(data); err == nil {
		t.Error("bad base64 read")
	}
}

// Keys tells of escaped and repeated member names anywhere but in the images' bytes.
func TestImageBodyKeys(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte("img"))
	bs := string(rune(92))
	for _, c := range []struct {
		body              string
		escaped, repeated bool
	}{
		{`{"created":1,"data":[{"b64_json":"` + b64 + `"}],"usage":{"total_tokens":1}}`, false, false},
		{`{"created":1,"data":[{"b64_json":"` + b64 + `","x":"a` + bs + `"b"}]}`, false, false}, // an escape in a value
		{`{"created":1,"data":[{"b64_json":"` + b64 + `"}],"` + bs + `/x":1}`, true, false},
		{`{"created":1,"data":[{"b64_json":"` + b64 + `"}],"usage":{"t` + bs + `/":1}}`, true, false},
		{`{"created":1,"created":2,"data":[{"b64_json":"` + b64 + `"}]}`, false, true},
		{`{"created":1,"data":[{"b64_json":"` + b64 + `","b64_json":"` + b64 + `"}]}`, false, true},
		{`{"created":1,"data":[{"url":"u","url":"v"}]}`, false, true},
		{`{"created":1,"data":[{"url":"u","b64_json":null}]}`, false, false},
		{`{"created":1,"data":[{"b64_json":"` + b64 + `"}],"data":[{"b64_json":"` + b64 + `"}]}`, false, true},
		{`{"created":1,"data":[{"b64_json":"` + b64 + `"}],"usage":{"cost":1,"cost":2}}`, false, true},
		{`{"created":1,"data":[{"b64_json":"` + b64 + `"},{"b64_json":"` + b64 + `"}]}`, false, false}, // two images
	} {
		br := codec{}.NewImageBodyReader(strings.NewReader(c.body))
		k, err := br.Keys()
		if err != nil {
			t.Fatal(c.body, err)
		}
		if k.Escaped != c.escaped || k.Duplicate != c.repeated {
			t.Errorf("%s: %+v", c.body, k)
		}
		r, err := br.Response()
		if err != nil || len(r.Images) == 0 || r.Images[0].Media.Data != nil {
			t.Errorf("%s: %+v %v", c.body, r, err)
		}
	}
}

// A url-only image goes through a stream event and back as an image.
func TestStreamURLImage(t *testing.T) {
	var buf bytes.Buffer
	enc := codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	img := neutral.Image{Media: neutral.Media{URL: "https://example.com/i.png", MIMEType: "image/png"}}
	if err := enc.Write(neutral.ImageEvent{Type: neutral.ImageCompleted, Image: &img, Created: 1}); err != nil {
		t.Fatal(err)
	}
	_ = enc.Close()
	e, err := codec{}.NewEventDecoder(&buf, wire.StreamContext{}).Next()
	if err != nil || e.Image == nil || !reflect.DeepEqual(*e.Image, img) {
		t.Errorf("%+v %v", e, err)
	}
}
